package bridge

import (
	"context"
	"time"

	"omp-telegram/internal/i18n"
	"omp-telegram/internal/store"
	"omp-telegram/internal/telegram"
)

func (w *worker) personal() bool { return w.b != nil && w.b.personalChat(w.key.chat, w.key.thread) }
func (b *Bridge) personalChat(chat, thread int64) bool {
	return b.cfg.PersonalChat && chat > 0 && thread >= 0 && b.cfg.Authorized(chat, chat)
}
func (w *worker) personalInput(m *telegram.Message) bool {
	return w.personal() && m != nil && m.From != nil && m.From.ID == w.key.chat &&
		m.Chat.Type == "private" && m.Chat.ID == w.key.chat && m.MessageThreadID == w.key.thread
}
func (w *worker) progressHidden() bool {
	return w.b.cfg.ProgressMessagesDisabled()
}
func (b *Bridge) local(en, zh string) string {
	if b.language() == i18n.Chinese {
		return zh
	}
	return en
}

func (b *Bridge) personalMenu(commands []telegram.BotCommand) []telegram.BotCommand {
	var menu []telegram.BotCommand
	if b.cfg.PanelURL != "" {
		menu = append(menu, telegram.BotCommand{Command: "panel", Description: b.local("Open shortcuts", "打开快捷面板")})
	}
	for _, name := range []string{"model", "thinking", "stop", "followup", "new", "resume", "status"} {
		for _, item := range commands {
			if item.Command == name {
				menu = append(menu, item)
				break
			}
		}
	}
	return menu
}
func (w *worker) handlePersonal(in incoming, cmd string) bool {
	b := w.b
	switch cmd {
	case "/panel":
		if b.cfg.PanelURL == "" {
			return false
		}
		if !w.mark(in.id, store.InboxSubmitted) {
			return true
		}
		ctx, cancel := context.WithTimeout(w.ctx, 6*time.Second)
		defer cancel()
		if err := b.tg.SendPanel(ctx, w.key.chat, w.key.thread, b.cfg.PanelURL, b.local("Choose an action with the keyboard below.", "点下方键盘打开快捷面板。"), b.local("Shortcuts", "快捷面板")); err != nil {
			w.say(b.local("Cannot open shortcuts. Use the bot command menu.", "面板暂不可用，请使用命令菜单。"))
		}
	case "/activity", "/reminders":
		if b.cfg.ActivityCommand == "" {
			return false
		}
		if !w.mark(in.id, store.InboxSubmitted) {
			return true
		}
		w.showActivity(cmd[1:], "")
	default:
		return false
	}
	w.mark(in.id, store.InboxDone)
	return true
}

// WebAppData is untrusted. Never turn it into a prompt, argv, or an arbitrary command.
func (w *worker) handlePanelData(in incoming) bool {
	m := in.msg
	if m.WebAppData == nil {
		return false
	}
	if w.personalInput(m) && w.b.cfg.PanelURL != "" && !m.HasAttachment() && m.Text == "" && m.Caption == "" {
		switch action := m.WebAppData.Data; action {
		case "activity", "reminders", "model", "thinking", "status", "queue":
			w.handleSlash(in, "/"+action)
			return true
		}
	}
	w.mark(in.id, "ignored")
	return true
}
