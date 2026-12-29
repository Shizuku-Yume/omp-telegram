package bridge

import (
	"context"
	"strings"
	"unicode"
	"unicode/utf8"

	"omp-telegram/internal/omp"
	"omp-telegram/internal/store"
)

type panelSessionEntry struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Current bool   `json:"current"`
}

func panelSessionName(id string) string {
	if !validSessionID(id) {
		return ""
	}
	return "会话 " + id[max(0, len(id)-8):]
}

func (w *worker) panelSessionLabel() string { return panelSessionName(w.binding.SessionID) }

func (w *worker) panelSession(p *panelCall) {
	switch p.Action {
	case "sessions":
		// The list is a snapshot. File checks must not hold up Stop or RPC events.
		db, current := w.b.db, w.binding
		bot, chat, thread := w.b.bot.ID, w.key.chat, w.key.thread
		w.background.Add(1)
		go func() {
			defer w.background.Done()
			history, err := db.PanelHistory(p.ctx, bot, chat, thread)
			if err != nil {
				p.fail("无法读取会话记录。")
				return
			}
			p.ok(panelSessionEntries(p.ctx, current, history))
		}()
	case "resume", "new":
		w.panelChangeSession(p)
	case "followup":
		w.panelFollowup(p)
	case "queue":
		items := make([]string, len(w.queue))
		for i, q := range w.queue {
			items[i] = panelQueuePreview(q)
		}
		active := ""
		if w.taskActive() {
			active = w.panelPreview
			if active == "" {
				active = "正在执行任务"
			}
		}
		p.ok(map[string]any{"active": active, "items": items})
	case "stop":
		w.panelStop = true
		defer w.finishPanelStop()
		w.stop()
		// The migration branch of stop only cancels the operation itself.
		w.clearQueue()
		if w.taskActive() && w.controlOp != controlAbort && w.research.control == nil {
			p.fail("已清空队列，当前任务尚未停止，请稍后再试。")
			return
		}
		p.ok(map[string]string{"message": "已请求停止并清空队列。"})
	}
}

// An asynchronous research mode probe may hand Stop off to abort or off.
// Do not leave the mute flag on an unrelated task when neither was started.
func (w *worker) finishPanelStop() {
	if c := w.research.control; c != nil && (c.intent == "stop" || c.intent == "off") {
		c.panelStop = true
	}
	if w.controlOp != controlAbort {
		w.panelStop = false
	}
}

func panelQueuePreview(q queued) string {
	// Never fall back to the prepared prompt: it can include local paths,
	// quoted context or bridge instructions absent from the user's input.
	if text := queuePreview(q.displayText); text != "" {
		return text
	}
	if q.preparing || q.album || q.directory != "" {
		return "附件"
	}
	return "任务"
}

func panelSessionEntries(ctx context.Context, current store.Binding, history []store.Binding) []panelSessionEntry {
	entries := make([]panelSessionEntry, 0, len(history)+1)
	seen := make(map[string]bool)
	if name := panelSessionName(current.SessionID); name != "" {
		entries = append(entries, panelSessionEntry{current.SessionID, name, true})
		seen[strings.ToLower(current.SessionID)] = true
	}
	for _, b := range history {
		if ctx.Err() != nil {
			break
		}
		key := strings.ToLower(b.SessionID)
		if seen[key] {
			continue
		}
		if date, ok := panelSavedSession(ctx, b); ok {
			entries = append(entries, panelSessionEntry{b.SessionID, date + " · " + panelSessionName(b.SessionID), false})
			seen[key] = true
		}
	}
	return entries
}

func panelSavedSession(ctx context.Context, b store.Binding) (string, bool) {
	if !validSessionID(b.SessionID) {
		return "", false
	}
	cwd, err := exportWorkspace(b.Workspace)
	if err != nil {
		return "", false
	}
	source, err := omp.OpenSessionSource(ctx, b.Session)
	if err != nil {
		return "", false
	}
	defer source.File.Close()
	if omp.VerifySessionHeader(ctx, source.File, b.SessionID, cwd, true) != nil {
		return "", false
	}
	return source.Info.ModTime().Format("2006-01-02 15:04"), true
}

func (w *worker) panelResumeMatches(file, id string) bool {
	p := w.panelCall
	if sameSessionFile(file, p.resumeFile) {
		return strings.EqualFold(id, p.Value)
	}
	return sessionFileHeaderMatches(file, id) && sessionFileContinuesFrom(file, p.resumeFile, p.Value)
}

func (w *worker) panelChangeSession(p *panelCall) {
	if w.resumeBusy() || w.sessionControlBusy() || w.taskActive() || w.steerFence.active ||
		w.btw.active != nil || w.autoSessionName != nil || w.hasRuntimeConfirmation() ||
		len(w.hostRequests) != 0 || len(w.steers) != 0 || w.startIntent != nil ||
		w.client != nil && w.client.BufferedOutput() {
		p.fail("请等当前任务和队列处理完毕后再切换会话。")
		return
	}
	epoch := w.b.bindingsEpoch.Load()
	resume := p.Action == "resume"
	target, cwd := w.binding.Workspace, ""
	message := "已新建会话。"
	if resume {
		selected, ok := w.panelResumeTarget(p)
		if !ok {
			p.fail("会话已失效，请刷新列表。")
			return
		}
		if selected.Session == w.binding.Session && w.binding.Running {
			p.ok(map[string]string{"message": "已是当前会话。"})
			return
		}
		shared, err := w.b.db.HasOtherSessionBinding(w.b.bot.ID, w.key.chat, w.key.thread, selected.SessionID)
		if err != nil || shared {
			p.fail("该会话暂时无法切换。")
			return
		}
		p.resumeFile = selected.Session
		target, cwd = selected.SessionID, selected.Workspace
		message = "已切换会话。"
	} else if w.binding.Generation == 0 {
		target = w.b.cfg.WorkspaceRoot
	}
	if p.ctx.Err() != nil || w.startInternal(resume, target, cwd, true, p.Generation, true, epoch) != "" {
		p.fail("未能启动会话，请刷新后检查会话状态。")
		return
	}
	p.ok(map[string]string{"message": message})
}

func (w *worker) panelResumeTarget(p *panelCall) (store.Binding, bool) {
	if !validSessionID(p.Value) {
		return store.Binding{}, false
	}
	if strings.EqualFold(p.Value, w.binding.SessionID) {
		if w.binding.Running {
			return w.binding, true
		}
		_, ok := panelSavedSession(p.ctx, w.binding)
		return w.binding, ok
	}
	history, err := w.b.db.PanelHistory(p.ctx, w.b.bot.ID, w.key.chat, w.key.thread)
	if err == nil {
		for _, b := range history {
			if strings.EqualFold(p.Value, b.SessionID) {
				if _, ok := panelSavedSession(p.ctx, b); ok {
					return b, true
				}
			}
		}
	}
	return store.Binding{}, false
}

func (w *worker) panelFollowup(p *panelCall) {
	text := strings.TrimSpace(p.Value)
	first := strings.TrimLeftFunc(text, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
	})
	if first == "" || strings.HasPrefix(first, "/") || strings.ContainsRune(text, 0) || utf8.RuneCountInString(text) > 4096 {
		p.fail("请输入不超过 4096 字的普通文本，不能使用斜杠命令。")
		return
	}
	if w.pendingInputFull() {
		p.fail("队列已满，请稍后再试。")
		return
	}
	if w.plan.reset || w.researchRestorePending() || w.workspaceMove != nil || w.controlOp == controlAbort {
		p.fail("会话暂时无法接收任务。")
		return
	}
	before := w.binding
	client, err := w.ensureRuntime()
	if err != nil || w.plan.reset || w.binding.Session != before.Session || w.binding.Generation != before.Generation {
		p.fail("会话不可用或已变更，请刷新后重试。")
		return
	}
	if _, fits := promptInlineCount(text, nil, client.FrameLimit()); !fits {
		p.fail("文本过长，请缩短后重试。")
		return
	}
	id, err := w.b.db.ReservePanelPrompt(p.ctx, w.binding)
	if err != nil {
		p.fail("未能加入队列，请刷新后重试。")
		return
	}
	// Append directly instead of routing as a Telegram message: a busy
	// conversation must never reinterpret this separate task as steering.
	w.queue = append(w.queue, queued{id: id, user: w.key.chat, text: text, displayText: text})
	p.ok(map[string]string{"message": "已加入队列。"})
}
