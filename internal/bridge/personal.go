package bridge

import (
	"context"
	"strconv"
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
	return !w.displaySettings().Progress
}
func (b *Bridge) local(en, zh string) string {
	if b.language() == i18n.Chinese {
		return zh
	}
	return en
}

func (b *Bridge) personalMenu(commands []telegram.BotCommand) []telegram.BotCommand {
	var menu []telegram.BotCommand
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
		url := b.cfg.PanelURL + "?thread=" + strconv.FormatInt(w.key.thread, 10)
		if err := b.tg.SendPanel(ctx, w.key.chat, w.key.thread, url, b.local("You can also open this from the chat menu.", "也可以直接点左下角的面板。"), b.local("Open panel", "打开面板")); err != nil {
			w.say(b.local("Panel unavailable.", "面板暂不可用。"))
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
