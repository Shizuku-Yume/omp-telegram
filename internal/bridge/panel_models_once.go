package bridge

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"log/slog"
	"strings"
	"time"

	"omp-telegram/internal/omp"
)

type panelOnceView struct {
	ID    string `json:"id"`
	Model string `json:"model"`
	State string `json:"state"`
	Text  string `json:"text,omitempty"`
}

type panelOnceTask struct {
	generation int64
	cancel     context.CancelFunc
	done       <-chan panelOnceOutcome
	view       panelOnceView
}

type panelOnceOutcome struct {
	state, text, failure string
	used                 bool
}

func (w *worker) clearPanelOnce() {
	if t := w.panelOnce; t != nil {
		t.cancel()
		w.panelOnce = nil
	}
}

// Only the actor touches the task. Return a copy for HTTP encoding, which can
// overlap a cancellation or the next poll. Keep the result across idle release.
func (w *worker) panelOnceState() *panelOnceTask {
	t := w.panelOnce
	if t == nil {
		return nil
	}
	if t.generation != w.binding.Generation {
		w.clearPanelOnce()
		return nil
	}
	select {
	case result := <-t.done:
		t.done = nil
		t.view.State, t.view.Text = result.state, result.text
		if result.used {
			w.panelModelHistory.record(t.view.Model, result.failure, time.Now())
		}
	default:
	}
	return t
}

func (w *worker) panelOnceSnapshot() *panelOnceView {
	t := w.panelOnceState()
	if t == nil {
		return nil
	}
	view := t.view
	return &view
}

func (w *worker) panelOnceRunning() bool {
	t := w.panelOnceState()
	return t != nil && t.done != nil
}

func (w *worker) panelOnceResult(p *panelCall) {
	view := w.panelOnceSnapshot()
	if p.Action == "model_cancel" {
		if view == nil || view.ID != p.Value || w.panelOnce.done == nil {
			p.fail("任务已结束或已切换, 请刷新查看.")
			return
		}
		w.panelOnce.view.State = "stopping"
		w.panelOnce.cancel()
		view = w.panelOnceSnapshot()
	}
	p.ok(view)
}

func (w *worker) startPanelOnce(op *panelModelOperation) {
	p := op.call
	if p.ctx.Err() != nil {
		return
	}
	if w.panelOnceRunning() || w.taskActive() || w.sessionControlBusy() || len(w.queue) != 0 || w.plan.reset {
		p.fail(panelModelBusy)
		return
	}
	slots := w.b.slots
	select {
	case slots <- struct{}{}:
	default:
		p.fail("没有空闲的运行位置, 请关闭其他空闲会话后重试.")
		return
	}
	cfg := omp.Config{Binary: w.b.cfg.OMP, CWD: w.binding.Workspace, Args: cloneArgv(w.launchArgs), Environment: w.b.cfg.OMPEnvironment}
	log := w.b.rpcLog
	model, prompt := op.selection, op.prompt
	ctx, cancel := context.WithTimeout(w.ctx, 30*time.Minute)
	done := make(chan panelOnceOutcome, 1)
	view := panelOnceView{ID: rand.Text(), Model: model, State: "running"}
	w.panelOnce = &panelOnceTask{generation: w.binding.Generation, cancel: cancel, done: done, view: view}
	w.background.Add(1)
	go func() {
		defer w.background.Done()
		defer cancel()
		outcome := runPanelOnce(ctx, cfg, model, prompt, log)
		<-slots
		if outcome.state != "done" && ctx.Err() != nil {
			outcome.state, outcome.text = "stopped", "任务已停止. 已完成的操作不会撤销."
			if ctx.Err() == context.DeadlineExceeded {
				outcome.text = "任务超过 30 分钟, 已停止. 已完成的操作不会撤销."
			}
		}
		done <- outcome
	}()
	p.ok(view)
}

// RPC prompt has no per-turn model override. Never call set_model on the live
// session: a crash between switching and restoration would persist the override.
func runPanelOnce(ctx context.Context, cfg omp.Config, model, prompt string, log *slog.Logger) panelOnceOutcome {
	out := panelOnceOutcome{state: "failed", text: "无法启动独立任务, 请检查当前启动设置."}
	client, err := omp.StartModelTask(ctx, cfg, model, log)
	if err != nil {
		return out
	}
	defer client.Close()
	raw, err := client.Call(ctx, "get_state", nil)
	var state statusState
	if err != nil || json.Unmarshal(raw, &state) != nil || panelModelID(state.Model) != model {
		out.text = "无法确认所选模型, 未发送任务."
		return out
	}
	out.text = "无法确认任务结果, 请检查工作目录后再决定是否重试."
	id := client.ReserveRequestID()
	// Some native prompts require UI before acknowledgment. Consume events
	// immediately, and fail closed rather than answering a dialog on the user's behalf.
	ack := make(chan error, 1)
	go func() {
		_, err := client.CallWithID(ctx, id, "prompt", map[string]any{"message": prompt})
		ack <- err
	}()
	var answer string
	var completed bool
	for ack != nil || !completed {
		select {
		case <-ctx.Done():
			return out
		case err := <-ack:
			if err != nil {
				return out
			}
			ack = nil
		case raw, ok := <-client.Events():
			if !ok {
				return out
			}
			var e rpcEvent
			if json.Unmarshal(raw, &e) != nil {
				continue
			}
			switch e.Type {
			case "extension_ui_request":
				switch e.Method {
				case "ask", "form", "editor", "input", "confirm", "select":
					out.text = "任务需要交互或授权, 已停止. 请检查工作目录后在主会话处理."
					return out
				}
			case "message_end":
				var m message
				if json.Unmarshal(e.Message, &m) != nil || m.Role != "assistant" {
					continue
				}
				if actual := panelModelID(omp.Model{Provider: m.Provider, ID: m.ModelID}); actual != "" && actual != model {
					out.text = "实际回复模型与选择不符, 已停止. 请检查工作目录."
					return out
				}
				out.used = true
				if failure := modelFailureKind(m); failure != "" {
					out.failure = failure
				}
				answer = assistantText(m)
			case "prompt_result":
				if e.ID != id {
					continue
				}
				if e.Status != "completed" || e.AgentInvoked == nil || !*e.AgentInvoked {
					out.text = "任务未完成, 请检查工作目录后再决定是否重试."
					return out
				}
				completed = true
			}
		}
	}
	out.state, out.text = "done", strings.TrimSpace(answer)
	if out.text == "" {
		out.text = "任务已完成, 没有文字回复."
	}
	return out
}
