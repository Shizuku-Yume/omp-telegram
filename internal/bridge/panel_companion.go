package bridge

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"
)

// The HTTP dispatcher allowlists actions. Never put a reminder or a memory in
// argv, logs or the Telegram inbox. The adapter has no bot token in its env.
func (b *Bridge) panelCompanion(p *panelCall) {
	if b.cfg.ActivityCommand == "" {
		p.fail("未接入这个功能。")
		return
	}
	if p.Value != "" && (!strings.HasPrefix(strings.TrimSpace(p.Value), "{") || !json.Valid([]byte(p.Value))) {
		p.fail("请求格式有误。")
		return
	}
	timeout := 8 * time.Second
	if p.mutation() {
		timeout = 25 * time.Second
	}
	parent := p.ctx
	// A disconnect must not interrupt the adapter between retain and supersede.
	if p.mutation() {
		parent = b.ctx
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, b.cfg.ActivityCommand, "panel", p.Action)
	cmd.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=" + os.Getenv("HOME"), "PYTHONDONTWRITEBYTECODE=1", "TZ=Asia/Shanghai", "LANG=C.UTF-8"}
	cmd.Stdin = strings.NewReader(p.Value)
	out, err := cmd.StdoutPipe()
	failed := "暂时无法读取，请稍后刷新。"
	if p.mutation() {
		failed = "结果尚未确认，请刷新核对后再操作。"
	}
	if err != nil || cmd.Start() != nil {
		p.fail(failed)
		return
	}
	const limit = 128 << 10
	data, readErr := io.ReadAll(io.LimitReader(out, limit+1))
	out.Close()
	var response struct {
		Data  json.RawMessage `json:"data"`
		Error string          `json:"error"`
		Code  string          `json:"code"`
	}
	if err = cmd.Wait(); err != nil || readErr != nil || len(data) > limit || json.Unmarshal(data, &response) != nil {
		p.fail(failed)
		return
	}
	if response.Error != "" {
		if response.Code == "work_unavailable" {
			p.respond(panelReply{Error: "该作品没有展示或已撤回。", Code: response.Code})
			return
		}
		p.fail(clipUTF16(response.Error, 200))
		return
	}
	if len(response.Data) == 0 {
		p.fail(failed)
		return
	}
	p.ok(response.Data)
}

type panelStatusSnapshot struct {
	generation int64
	sessionID  string
	Model      string   `json:"model"`
	Thinking   string   `json:"thinking"`
	Context    string   `json:"context"`
	Percent    *float64 `json:"percent,omitempty"`
}

func (w *worker) cachePanelStatus(view panelModelView) {
	w.panelSnapshot = panelStatusSnapshot{w.binding.Generation, w.binding.SessionID, view.Model, view.Thinking, view.Context, view.Percent}
}

// Reuse the actor's progress sampler. Reading the dashboard itself never starts
// an OMP runtime, occupies a control lane, or prevents idle release.
func (w *worker) panelHomeStatus() *panelStatusSnapshot {
	if !w.binding.Running {
		return nil
	}
	if w.progressNativeMatches(w.replyStatus.liveScope) {
		state := w.replyStatus.liveState
		snap := panelStatusSnapshot{Model: panelModelID(state.Model), Thinking: state.ThinkingSelector().Or(w.configuredThinking), Context: state.contextText(w.b.language())}
		if usage := state.ContextUsage; usage != nil && usage.Tokens != nil && usage.ContextWindow != nil && *usage.Tokens >= 0 && *usage.ContextWindow > 0 {
			percent := min(100.0, 100*float64(*usage.Tokens)/float64(*usage.ContextWindow))
			snap.Percent = &percent
		}
		return &snap
	}
	snap := w.panelSnapshot
	if snap.generation != w.binding.Generation || snap.sessionID != w.binding.SessionID || snap.Model == "" {
		return nil
	}
	return &snap
}
