package bridge

import (
	"context"
	"encoding/json"
	"strings"
	"unicode"
	"unicode/utf8"

	"omp-telegram/internal/omp"
	"omp-telegram/internal/store"
)

type panelSessionEntry struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Current    bool   `json:"current"`
	Alias      string `json:"alias,omitempty"`
	Title      string `json:"title,omitempty"`
	Favorite   bool   `json:"favorite"`
	LastActive int64  `json:"lastActive,omitempty"`
	Preview    string `json:"preview,omitempty"`
}

func panelSessionName(id string) string {
	if !validSessionID(id) {
		return ""
	}
	return "会话 " + id[max(0, len(id)-8):]
}

func (w *worker) panelSessionLabel() string {
	if w.binding.SessionID != "" {
		if alias := w.b.db.PanelSessionAlias(w.ctx, w.binding); alias != "" {
			return alias
		}
	}
	return panelSessionName(w.binding.SessionID)
}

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
			labels, err := db.PanelSessionLabels(p.ctx, bot, chat, thread)
			if err != nil {
				p.fail("无法读取会话标记。")
				return
			}
			p.ok(panelSessionEntries(p.ctx, current, history, labels))
		}()
	case "sessionRename", "sessionFavorite":
		w.panelSessionUpdate(p)
	case "context":
		w.panelContextView(p)
	case "recoverOld":
		w.panelRecoverOld(p)
	case "compact", "handoff", "inherit":
		w.panelContextChange(p)
	case "resume", "new":
		w.panelChangeSession(p)
	case "followup":
		w.panelFollowup(p)
	case "queue":
		w.panelQueueView(p)
	case "queueCancel", "queueMove", "queueEdit":
		w.panelQueueChange(p)
	case "stop":
		if w.panelOnceRunning() {
			w.panelOnce.view.State = "stopping"
			w.panelOnce.cancel()
			w.clearQueue()
			p.ok(map[string]string{"message": "已请求停止临时任务并清空队列。"})
			return
		}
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

func panelSessionEntries(ctx context.Context, current store.Binding, history []store.Binding, labels map[string]store.PanelSessionLabel) []panelSessionEntry {
	entries := make([]panelSessionEntry, 0, len(history)+1)
	seen := make(map[string]bool)
	add := func(b store.Binding, active bool) {
		key := strings.ToLower(b.SessionID)
		if seen[key] || !validSessionID(b.SessionID) {
			return
		}
		label := labels[key]
		e := panelSessionEntry{ID: b.SessionID, Current: active, Alias: label.Alias, Favorite: label.Favorite, LastActive: b.LastUsedAt}
		if source := panelSavedSession(ctx, b); source != nil {
			defer source.File.Close()
			e.LastActive = max(e.LastActive, source.Info.ModTime().Unix())
			panelReadJournal(ctx, source, &e, nil)
		} else if !active {
			return
		}
		e.Name = e.Alias
		if e.Name == "" {
			e.Name = e.Title
		}
		if e.Name == "" {
			e.Name = panelSessionName(b.SessionID)
		}
		seen[key] = true
		entries = append(entries, e)
	}
	add(current, true)
	for _, b := range history {
		if ctx.Err() != nil {
			break
		}
		add(b, false)
	}
	return entries
}

func panelSavedSession(ctx context.Context, b store.Binding) *omp.SessionSource {
	if !validSessionID(b.SessionID) {
		return nil
	}
	cwd, err := exportWorkspace(b.Workspace)
	if err != nil {
		return nil
	}
	source, err := omp.OpenSessionSource(ctx, b.Session)
	if err != nil {
		return nil
	}
	if omp.VerifySessionHeader(ctx, source.File, b.SessionID, cwd, true) != nil {
		source.File.Close()
		return nil
	}
	return source
}

func panelSessionAvailable(ctx context.Context, b store.Binding) bool {
	source := panelSavedSession(ctx, b)
	if source == nil {
		return false
	}
	source.File.Close()
	return true
}

func (w *worker) panelSessionUpdate(p *panelCall) {
	var edit struct {
		ID       string
		Alias    *string
		Favorite *bool
	}
	if json.Unmarshal([]byte(p.Value), &edit) != nil || !validSessionID(edit.ID) {
		p.fail("会话无效，请刷新列表。")
		return
	}
	if p.Action == "sessionRename" {
		if edit.Alias == nil || edit.Favorite != nil || utf8.RuneCountInString(*edit.Alias) > 60 || strings.IndexFunc(*edit.Alias, panelUnsafeRune) >= 0 {
			p.fail("名称最多 60 字，不能含换行或控制字符。")
			return
		}
		*edit.Alias = strings.TrimSpace(*edit.Alias)
	} else if edit.Favorite == nil || edit.Alias != nil {
		p.fail("收藏设置无效。")
		return
	}
	if _, ok := w.panelSessionTarget(p.ctx, edit.ID); !ok {
		p.fail("会话已失效，请刷新列表。")
		return
	}
	if err := w.b.db.SetPanelSessionLabel(p.ctx, w.binding, edit.ID, edit.Alias, edit.Favorite); err != nil {
		p.fail("未能保存，请刷新后重试。")
		return
	}
	p.ok(map[string]string{"message": "已保存。"})
}

func panelUnsafeRune(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }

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
		selected, ok := w.panelSessionTarget(p.ctx, p.Value)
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

func (w *worker) panelSessionTarget(ctx context.Context, id string) (store.Binding, bool) {
	if !validSessionID(id) {
		return store.Binding{}, false
	}
	if strings.EqualFold(id, w.binding.SessionID) {
		return w.binding, w.binding.Running || panelSessionAvailable(ctx, w.binding)
	}
	history, err := w.b.db.PanelHistory(ctx, w.b.bot.ID, w.key.chat, w.key.thread)
	if err == nil {
		for _, b := range history {
			if strings.EqualFold(id, b.SessionID) && panelSessionAvailable(ctx, b) {
				return b, true
			}
		}
	}
	return store.Binding{}, false
}

func panelPlainText(text string) bool {
	first := strings.TrimLeftFunc(text, func(r rune) bool { return unicode.IsSpace(r) || panelUnsafeRune(r) })
	return first != "" && !strings.HasPrefix(first, "/") && !strings.HasPrefix(first, "!") && !strings.ContainsRune(text, 0) && utf8.RuneCountInString(text) <= 4096
}

func (w *worker) panelFollowup(p *panelCall) {
	text := strings.TrimSpace(p.Value)
	if !panelPlainText(text) {
		p.fail("请输入不超过 4096 字的普通文本，不能以 / 或 ! 开头。")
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
