package bridge

import (
	"context"
	"encoding/json"
	"time"

	"omp-telegram/internal/store"
)

// Only the worker accesses the latest receipt. A pointer carried by the RPC
// lane identifies its originating action independently of Telegram commands.
type panelContextState struct {
	generation int64
	action     string
	message    string
	pending    bool
}

func (w *worker) finishPanelContext(result operationResult, success bool) bool {
	if _, ok := result.meta.(*panelContextState); !ok {
		return false
	}
	state := &w.panelContext
	if state.generation == result.generation && state.action == result.kind {
		state.pending = false
		label := "压缩"
		if result.kind == "handoff" {
			label = "交接"
		}
		state.message = label + "未能确认完成，请核对下方记录。"
		if success {
			state.message = label + "已完成。"
		}
	}
	return true
}

func (w *worker) panelContextView(p *panelCall) {
	b, state := w.binding, w.panelContext
	busy := w.sessionControlBusy() || w.taskActive() || len(w.queue) != 0
	var message string
	if state.generation == b.Generation {
		message = state.message
		if state.pending && !w.sessionOperationActive() && !w.migrationLocked() {
			message = "操作已中断，请核对下方记录。"
		}
	}
	recovery := ""
	working := w.sessionOperationActive() || w.migrationRun != nil || w.migrationStartup != nil
	if w.migrationRun != nil {
		message = "正在交接并新建会话。"
		if w.migrationRun.recovery {
			message = "正在核对并恢复会话。"
		}
	} else if w.migration != nil {
		message = "交接结果未确认，可核对并恢复原会话。"
		if state.generation == b.Generation && state.action == "recoverOld" {
			message = state.message
		}
		if w.migrationStartup == nil {
			recovery = w.migration.ID
		}
	}
	w.background.Add(1)
	go func() {
		defer w.background.Done()
		var journal panelContextJournal
		if source := panelSavedSession(p.ctx, b); source != nil {
			defer source.File.Close()
			panelReadJournal(p.ctx, source, nil, &journal)
		}
		p.ok(map[string]any{"busy": busy, "working": working, "recoverOld": recovery, "message": message, "history": journal})
	}()
}

func (w *worker) panelRecoverOld(p *panelCall) {
	m := w.migration
	if m == nil || p.Value != m.ID || w.migrationRun != nil || w.migrationStartup != nil || m.Source.Generation != w.binding.Generation || m.Source.Session != w.binding.Session || m.Source.SessionID != w.binding.SessionID || m.Source.Workspace != w.binding.Workspace {
		p.fail("交接状态已变化，请刷新后再试。")
		return
	}
	if !panelSessionAvailable(p.ctx, m.Source) || p.ctx.Err() != nil {
		p.fail("无法核对原会话，已保留交接记录。")
		return
	}
	// The durable migration owns the original inbox. A panel recovery has
	// no second Telegram update to acknowledge or replay after a restart.
	w.recoverMigration(0, "old")
	if w.migrationRun == nil {
		p.fail("未能恢复原会话，请刷新后再试。")
		return
	}
	p.ok(map[string]string{"message": "正在核对原会话。"})
}

func (w *worker) panelContextChange(p *panelCall) {
	if w.resumeBusy() || w.sessionControlBusy() || w.taskActive() || w.steerFence.active || w.btw.active != nil || w.autoSessionName != nil || w.hasRuntimeConfirmation() ||
		len(w.hostRequests) != 0 || len(w.steers) != 0 || w.startIntent != nil || w.ask != nil || w.askSending != 0 || len(w.albums) != 0 || w.previewBusy || w.resumeCancel != nil || w.rpcOperationActive || len(w.rpcOperations) != 0 {
		p.fail("请等当前任务和队列处理完毕后再操作。")
		return
	}
	before := w.binding
	client, err := w.ensureRuntime()
	if err != nil || before.Generation != w.binding.Generation || before.Session != w.binding.Session || client.BufferedOutput() || p.ctx.Err() != nil {
		p.fail("当前会话不可用或状态已变化，请刷新后重试。")
		return
	}
	state := panelContextState{generation: w.binding.Generation, action: p.Action, pending: true}
	switch p.Action {
	case "inherit":
		id, err := w.b.db.ReservePanelPrompt(p.ctx, w.binding)
		if err != nil || !w.mark(id, store.InboxSubmitted) {
			p.fail("未能开始交接，请刷新后重试。")
			return
		}
		w.beginMigration(id)
		if w.migrationRun == nil {
			p.fail("未能开始交接，请确认会话空闲。")
			return
		}
		state.message = "已开始交接，完成后将切换到新会话。"
	case "handoff":
		state.message = "正在生成交接摘要，请稍后刷新。"
		w.beginSessionOperation(sessionOperationHandoff)
		w.startOperation("handoff", client, func(ctx context.Context) (json.RawMessage, error) { return client.Call(ctx, "handoff", nil) }, 0, "", &state)
	case "compact":
		state.message = "正在压缩上下文，请稍后刷新。"
		w.beginSessionOperation(sessionOperationCompact)
		w.beginTimelineCompact()
		w.startOperation("compact", client, func(ctx context.Context) (json.RawMessage, error) {
			if _, err := client.Call(ctx, "compact", nil); err != nil {
				return nil, err
			}
			query, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			raw, _ := client.Call(query, "get_state", nil)
			return raw, nil
		}, 0, "", &state)
	}
	w.panelContext = state
	p.ok(map[string]string{"message": state.message})
}
