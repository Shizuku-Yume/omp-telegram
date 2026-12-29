package bridge

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"omp-telegram/internal/i18n"
	"omp-telegram/internal/store"
	"omp-telegram/internal/telegram"
)

func (w *worker) personal() bool {
	return w.b != nil && w.b.cfg.PersonalChat && w.key.chat > 0 && w.key.thread == 0 && w.b.cfg.Authorized(w.key.chat, w.key.chat)
}
func (w *worker) casual() bool { return w.b != nil && w.b.personalChat(w.key.chat, w.key.thread) }
func (b *Bridge) personalChat(chat, thread int64) bool {
	return b.cfg.PersonalChat && thread == 0 && chat > 0 && b.cfg.Authorized(chat, chat) && !b.workMode.Load()
}
func (w *worker) progressHidden() bool {
	if w.personal() {
		return w.casual() || w.b.cfg.ProgressMode == "off"
	}
	return w.b.cfg.ProgressMessagesDisabled()
}
func (b *Bridge) workFlag() string { return filepath.Join(b.cfg.DataDir, "work-mode") }
func (b *Bridge) setWorkMode(work bool) error {
	if work {
		if err := os.WriteFile(b.workFlag(), []byte("on\n"), 0600); err != nil {
			return err
		}
	} else if err := os.Remove(b.workFlag()); err != nil && !os.IsNotExist(err) {
		return err
	}
	b.workMode.Store(work)
	return nil
}
func (b *Bridge) local(en, zh string) string {
	if b.language() == i18n.Chinese {
		return zh
	}
	return en
}

func (b *Bridge) personalMenu(commands []telegram.BotCommand) []telegram.BotCommand {
	var menu []telegram.BotCommand
	add := func(name, en, zh string) {
		menu = append(menu, telegram.BotCommand{Command: name, Description: b.local(en, zh)})
	}
	if b.cfg.PanelURL != "" {
		add("panel", "Open shortcuts", "打开快捷面板")
	}
	if b.cfg.ActivityCommand != "" {
		add("reminders", "Review and manage reminders", "查看与管理提醒")
		add("activity", "Recent background activity", "查看巡检和做梦状态")
	}
	add("chat", "Quiet conversation with typing only", "日常聊天 · 仅显示正在输入")
	add("work", "Show task progress", "工作模式 · 显示任务进度")
	if b.cfg.SpeechCommand != "" {
		add("voice", "Speak a message", "发送语音")
	}
	if b.cfg.StickerDir != "" {
		add("sticker", "List or send stickers", "查看或发送贴纸")
	}
	add("react", "React to the quoted message", "回应引用的消息")
	for _, name := range []string{"model", "thinking", "status", "queue", "stop", "resume", "new", "lang", "help"} {
		for _, item := range commands {
			if item.Command == name {
				menu = append(menu, item)
				break
			}
		}
	}
	return menu
}
func (w *worker) handlePersonal(in incoming, cmd, arg string) bool {
	b := w.b
	switch cmd {
	case "/chat", "/work":
		if w.taskOrSessionBusy() || len(w.queue) > 0 {
			w.say(b.local("Wait for the current task before changing modes.", "当前任务结束后再切换模式。"))
		} else if err := b.setWorkMode(cmd == "/work"); err != nil {
			w.say(b.local("Could not save mode.", "模式未能保存。"))
		} else if cmd == "/work" {
			w.say(b.local("Work mode: show task progress.", "工作模式：显示任务进度。"))
		} else {
			w.say(b.local("Chat mode: no progress messages.", "日常模式：收起任务进度。"))
		}
	case "/panel":
		if b.cfg.PanelURL == "" {
			return false
		}
		if !w.mark(in.id, store.InboxSubmitted) {
			return true
		}
		ctx, cancel := context.WithTimeout(w.ctx, 6*time.Second)
		defer cancel()
		if err := b.tg.SendPanel(ctx, w.key.chat, b.cfg.PanelURL, b.local("Choose an action with the keyboard below.", "点下方键盘打开快捷面板。"), b.local("Shortcuts", "快捷面板")); err != nil {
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
		if !w.handleSocial(in, cmd, arg) {
			return false
		}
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
	if w.personal() && w.b.cfg.PanelURL != "" && m.From != nil && m.Chat.Type == "private" && m.From.ID == w.key.chat && !m.HasAttachment() && m.Text == "" && m.Caption == "" {
		switch action := m.WebAppData.Data; action {
		case "activity", "reminders", "chat", "work", "model", "thinking", "status", "queue", "sticker":
			w.handleSlash(in, "/"+action)
			return true
		}
	}
	w.mark(in.id, "ignored")
	return true
}
