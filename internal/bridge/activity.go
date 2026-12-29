package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"omp-telegram/internal/store"
	"omp-telegram/internal/telegram"
)

// The adapter only receives a predefined verb and opaque ID. It owns reminder
// state, expiration and deduplication; no reminder text is used as a command.
var activityAction = regexp.MustCompile(`^pa:(done|later|cancel|list):([a-f0-9]{16}|[0-9]{1,5})$`)

type activityPage struct {
	Applied bool                `json:"applied,omitempty"`
	Text    string              `json:"text"`
	Rows    [][]telegram.Button `json:"rows"`
}

func (b *Bridge) readActivity(parent context.Context, action, id string) (activityPage, error) {
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, b.cfg.ActivityCommand, action, id)
	cmd.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=" + os.Getenv("HOME"), "PYTHONDONTWRITEBYTECODE=1"}
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return activityPage{}, err
	}
	if err = cmd.Start(); err != nil {
		return activityPage{}, err
	}
	data, err := io.ReadAll(io.LimitReader(pipe, 32769))
	pipe.Close()
	waitErr := cmd.Wait()
	var page activityPage
	if err != nil || waitErr != nil || len(data) > 32768 || json.Unmarshal(data, &page) != nil || page.Text == "" || utf16Length(page.Text) > 4000 || len(page.Rows) > 12 {
		return activityPage{}, errors.New("invalid activity response")
	}
	for _, row := range page.Rows {
		if len(row) == 0 || len(row) > 4 {
			return activityPage{}, errors.New("invalid action row")
		}
		for _, button := range row {
			if button.Text == "" || !activityAction.MatchString(button.CallbackData) {
				return activityPage{}, errors.New("invalid reminder action")
			}
		}
	}
	return page, nil
}
func (w *worker) showActivity(action, id string) {
	b := w.b
	p, err := b.readActivity(w.ctx, action, id)
	if err != nil {
		w.say(b.local("Activity is busy. Try again later.", "巡检处理中或未连接。请稍后重试。"))
		return
	}
	if len(p.Rows) == 0 {
		w.say(p.Text)
		return
	}
	ctx, cancel := context.WithTimeout(w.ctx, 5*time.Second)
	defer cancel()
	if _, err = b.tg.Send(ctx, w.key.chat, w.key.thread, p.Text, telegram.SendOptions{Keyboard: w.activityKeyboard(p)}); err != nil {
		w.say(b.local("Cannot show reminder buttons. Ask me about your reminders instead.", "按钮没能显示，可以直接问我有哪些提醒。"))
	}
}
func (w *worker) activityKeyboard(page activityPage) *telegram.Keyboard {
	if w.key.thread != 0 {
		suffix := ":t" + strconv.FormatInt(w.key.thread, 10)
		for _, row := range page.Rows {
			for i := range row {
				row[i].CallbackData += suffix
			}
		}
	}
	return &telegram.Keyboard{InlineKeyboard: page.Rows}
}

func (w *worker) handleActivityCallback(in incoming) bool {
	q := in.callback
	if !strings.HasPrefix(q.Data, "pa:") {
		return false
	}
	m := q.Message
	// Unscoped buttons from earlier versions belong to the default chat only.
	data, thread, scoped := strings.Cut(q.Data, ":t")
	parts := activityAction.FindStringSubmatch(data)
	if !w.personal() || w.b.cfg.ActivityCommand == "" || parts == nil || q.From.ID != w.key.chat ||
		m == nil || m.From == nil || m.From.ID != w.b.bot.ID || m.Chat.ID != q.From.ID || m.Chat.Type != "private" ||
		m.MessageThreadID != w.key.thread || scoped != (w.key.thread != 0) || scoped && thread != strconv.FormatInt(w.key.thread, 10) {
		w.mark(in.id, "ignored")
		return true
	}
	if !w.mark(in.id, store.InboxSubmitted) {
		return true
	}
	page, err := w.b.readActivity(w.ctx, parts[1], parts[2])
	ctx, cancel := context.WithTimeout(w.ctx, 5*time.Second)
	defer cancel()
	notice := ""
	if err != nil {
		notice = "后台暂不可用，请刷新日程核对。"
	} else if parts[1] != "list" {
		notice = clipUTF16(page.Text, 180)
	}
	_ = w.b.tg.AnswerCallback(ctx, q.ID, notice)
	if err == nil && parts[1] == "list" {
		_ = w.b.tg.Edit(ctx, w.key.chat, m.MessageID, page.Text, w.activityKeyboard(page))
	} else if err == nil && page.Applied {
		// A due reminder is plain text. Preserve the owner's exact words, not
		// a Markdown interpretation. A list still needs its other controls.
		if strings.HasPrefix(m.Text, "我的提醒 · ") {
			if updated, e := w.b.readActivity(w.ctx, "reminders", ""); e == nil {
				_ = w.b.tg.Edit(ctx, w.key.chat, m.MessageID, updated.Text, w.activityKeyboard(updated))
			}
		} else if m.Text != "" {
			_ = w.b.tg.EditReminder(ctx, w.key.chat, m.MessageID, clipUTF16(m.Text, 3800)+"\n\n"+notice)
		} else {
			w.queueKeyboardCleanup(m.MessageID)
		}
	}
	w.mark(in.id, store.InboxDone)
	return true
}
