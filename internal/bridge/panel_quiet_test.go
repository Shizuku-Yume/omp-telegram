package bridge

import (
	"encoding/json"
	"omp-telegram/internal/telegram"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPanelReminderCallbackPreservesLiteralTextWithoutNewMessage(t *testing.T) {
	w, f, _ := setupWorkspaceWorker(t)
	w.key = target{chat: 7}
	b := w.b
	b.cfg.PersonalChat = true
	b.cfg.AllowedUsers = []int64{7}
	b.cfg.AllowedChats = []int64{7}
	b.cfg.ActivityCommand = filepath.Join(b.cfg.DataDir, "decide")
	requireStoreOK(t, os.WriteFile(b.cfg.ActivityCommand, []byte(`#!/bin/sh
case "$1:$2" in
done:fedcba9876543210) echo '{"applied":true,"text":"已完成"}' ;;
*) echo '{"text":"未修改"}' ;;
esac
`), 0700))
	const body = "提醒 · 明天\n<重要> [点击](https://example.org) **不加粗**"
	for i, token := range []string{"pa:later:0123456789abcdef", "pa:done:fedcba9876543210"} {
		id := int64(i + 1)
		q := &telegram.CallbackQuery{ID: "button", From: telegram.User{ID: 7}, Data: token, Message: &telegram.Message{MessageID: 51, From: &b.bot, Chat: telegram.Chat{ID: 7, Type: "private"}, Text: body}}
		u := telegram.Update{UpdateID: id, CallbackQuery: q}
		b.sanitizeInboxUpdate(&u)
		raw, err := json.Marshal(u)
		requireStoreOK(t, err)
		requireStoreOK(t, b.db.Accept(id, raw))
		w.handle(incoming{id: id, msg: q.Message, callback: q})
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.messages) != 1 || f.messages[0]["message_id"] != float64(51) || f.messages[0]["text"] != body+"\n\n已完成" || f.messages[0]["parse_mode"] != nil {
		t.Fatal("stale decision edited a reminder, or action posted a new/formatted message")
	}
}

func TestPanelRefreshKeepsBurstAndDoesNotLaunch(t *testing.T) {
	w, _, _ := setupWorkspaceWorker(t)
	w.key = target{chat: 7}
	b := w.b
	b.cfg.PersonalChat = true
	b.cfg.AllowedUsers = []int64{7}
	b.cfg.AllowedChats = []int64{7}
	b.cfg.PanelURL = "https://example.org/"
	var burst textBurst
	if !burst.add(burstInput(1, "hello"), time.Now()) {
		t.Fatal("fixture did not start a burst")
	}
	defer burst.timer.Stop()
	p := &panelCall{ctx: w.ctx, Action: "home", reply: make(chan panelReply, 1)}
	w.receiveInput(&burst, incoming{panel: p})
	if r := <-p.reply; r.Error != "" || !burst.add(burstInput(2, "world"), time.Now()) || len(burst.parts) != 2 || w.client != nil {
		t.Fatal("refresh changed an unfinished owner message or started OMP")
	}
}
