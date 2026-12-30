package bridge

import (
	"fmt"
	"strings"
)

// Only the main loop accesses workers. A menu launch has no signed Telegram
// thread ID, so accept only the main conversation or an existing owner binding.
func (b *Bridge) routePanel(workers map[target]*worker, p *panelCall) {
	if p.ctx.Err() != nil {
		return
	}
	key := target{chat: b.cfg.AllowedUsers[0], thread: p.Thread}
	w := workers[key]
	if w == nil {
		binding, err := b.bindingForWorker(key)
		if err != nil || key.thread != 0 && binding.Generation == 0 {
			p.respond(panelReply{Error: "找不到该话题，请刷新面板。", Code: "topic_missing"})
			return
		}
		w = b.launchWorker(b.ctx, key, binding, false, nil)
		workers[key] = w
	}
	if !w.tryInput(incoming{panel: p}) {
		p.fail("会话正忙，请稍后再试。")
	}
}

func (w *worker) handlePanel(p *panelCall) {
	if p.ctx.Err() != nil {
		return
	}
	if !w.b.panelEnabled() || !w.personal() || w.key.thread != p.Thread || w.key.thread != 0 && w.binding.Generation == 0 {
		p.respond(panelReply{Error: "找不到该话题，请刷新面板。", Code: "topic_missing"})
		return
	}
	if p.mutation() && p.Generation != w.binding.Generation {
		p.fail("会话已切换，请先刷新面板。")
		return
	}
	w.touchLogicalActivity()
	if p.Action == "home" || p.Action == "dashboard" {
		w.panelHome(p)
		return
	}
	if p.Action != "context" && (w.migrationLocked() && p.Action != "recoverOld" || w.workspaceMove != nil || w.startIntent != nil) {
		p.fail("当前会话正在迁移或等待恢复。")
		return
	}
	// Synchronous helpers normally announce their results in Telegram. Only
	// suppress those notices for this actor call, never for later task events.
	w.panelCall = p
	defer func() { w.panelCall = nil }()
	switch p.Action {
	case "model", "models", "thinking", "status", "model_favorite", "model_once", "model_cancel", "model_result":
		w.panelModels(p)
	case "sessions", "resume", "new", "stop", "queue", "followup", "context", "compact", "handoff", "inherit", "recoverOld", "sessionRename", "sessionFavorite", "queueEdit", "queueCancel", "queueMove":
		w.panelSession(p)
	case "ask", "askSubmit", "askCancel":
		w.panelAsk(p)
	case "timeline":
		w.panelTimeline(p)
	case "artifacts", "artifactResend":
		w.panelArtifacts(p)
	case "widget":
		w.panelWidget(p)
	default:
		p.fail("不支持此操作。")
	}
}

func (w *worker) panelHome(p *panelCall) {
	type topic struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
		URL  string `json:"url,omitempty"`
	}
	topics := []topic{{Name: "主会话"}}
	names, err := w.b.db.PanelTopics(p.ctx, w.b.bot.ID, w.key.chat)
	if err != nil {
		p.fail("暂时无法读取话题。")
		return
	}
	for _, t := range names {
		name := strings.TrimSpace(t.Name)
		if name == "" {
			name = fmt.Sprintf("话题 %d", t.Thread)
		}
		entry := topic{ID: t.Thread, Name: name}
		if w.b.bot.Username != "" {
			entry.URL = fmt.Sprintf("https://t.me/%s/%d", w.b.bot.Username, t.Thread)
		}
		topics = append(topics, entry)
	}
	once := w.panelOnceRunning()
	p.ok(map[string]any{
		"thread": w.key.thread, "generation": w.binding.Generation, "topics": topics, "session": w.panelSessionLabel(),
		"busy": w.taskActive() || w.taskOrSessionBusy() || once || w.migrationLocked(), "running": w.binding.Running, "queued": len(w.queue), "display": w.b.panelDisplay(),
		"active": w.panelPreview, "live": w.panelLive(), "ask": w.panelAskPending(), "runtime": w.panelHomeStatus(), "migrating": w.migrationLocked(), "oneShot": once,
		"hasActivity": w.b.cfg.ActivityCommand != "", "connected": w.runtime == runtimeConnected,
		"statusReady": !w.controlInProgress() && w.panelModel == nil && !w.sessionOperationActive() && w.workspaceMove == nil && w.startIntent == nil,
	})
}

func (b *Bridge) panelActivity(p *panelCall) {
	if b.cfg.ActivityCommand == "" {
		p.fail("暂未接入提醒和后台活动。")
		return
	}
	action, id := p.Action, ""
	if p.Value != "" {
		parts := activityAction.FindStringSubmatch(p.Value)
		if parts == nil || p.Action != "reminders" || (parts[1] == "list") == (len(parts[2]) == 16) {
			p.fail("提醒操作无效。")
			return
		}
		action, id = parts[1], parts[2]
	}
	page, err := b.readActivity(p.ctx, action, id)
	if err != nil {
		p.fail("后台暂不可用，请刷新查看结果。")
		return
	}
	p.ok(page)
}
