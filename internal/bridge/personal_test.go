package bridge

import (
	"omp-telegram/internal/config"
	"omp-telegram/internal/telegram"
	"os"
	"path/filepath"
	"testing"
)

func TestPersonalModeScopeAndUI(t *testing.T) {
	b := &Bridge{cfg: config.Config{PersonalChat: true, DataDir: t.TempDir(), AllowedChats: []int64{22}, AllowedUsers: []int64{22}, ProgressMode: "typing-only"}}
	w := testWorker(t, &worker{b: b, key: target{chat: 22}, ctx: t.Context()})
	if !w.personal() || !w.progressHidden() || b.personalChat(-22, 8) || !b.personalChat(22, 8) || b.personalChat(23, 0) {
		t.Fatal("casual mode leaked or was disabled")
	}
}

func TestPersonalProgressFollowsConfiguration(t *testing.T) {
	w := personalTask(t)
	w.key.thread = 11
	for mode, hidden := range map[string]bool{"off": true, "typing-only": true, "summary": false, "verbose": false} {
		w.b.cfg.ProgressMode = mode
		if w.progressHidden() != hidden || !w.personal() {
			t.Errorf("unexpected progress or chat behavior in %q", mode)
		}
	}
}

func TestPersonalPanelRejectsStaleAndForeignActions(t *testing.T) {
	w, _, _ := setupWorkspaceWorker(t)
	w.key = target{chat: 7}
	w.b.cfg.PersonalChat = true
	w.b.cfg.AllowedUsers, w.b.cfg.AllowedChats = []int64{7}, []int64{7}
	w.b.cfg.PanelURL = "https://example.org/panel/"
	for i, data := range []string{"work\n/stop", "work", "chat", "sticker", "voice", "react", "queue"} {
		id := int64(i + 1)
		requireStoreOK(t, w.b.db.Accept(id, []byte(`{}`)))
		msg := &telegram.Message{Chat: telegram.Chat{ID: 7, Type: "private"}, From: &telegram.User{ID: 7}, WebAppData: &telegram.WebAppData{Data: data}}
		if data == "queue" {
			msg.From.ID = 8
		}
		w.handlePanelData(incoming{id: id, msg: msg})
		if queueState(t, w, id) != "ignored" {
			t.Fatalf("accepted stale or foreign panel action %q", data)
		}
	}
}
func TestPersonalActivityLimits(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "list")
	b := &Bridge{cfg: config.Config{ActivityCommand: path}}
	w := testWorker(t, &worker{b: b, ctx: t.Context()})
	for _, tc := range []struct {
		data string
		ok   bool
	}{{`{"text":"Tomorrow","rows":[[{"text":"Done","callback_data":"pa:done:fedcba9876543210"}]]}`, true}, {`{"text":"Tomorrow","rows":[[{"text":"bad","callback_data":"/stop"}]]}`, false}, {`{"text":"Tomorrow","rows":[[{"text":"bad","callback_data":"pa:done:../.."}]]}`, false}} {
		if err := os.WriteFile(path, []byte("#!/bin/sh\n[ -z \"$TELEGRAM_BOT_TOKEN\" ] || exit 1\necho '"+tc.data+"'\n"), 0700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("TELEGRAM_BOT_TOKEN", "must-not-leak")
		if _, err := w.activity("reminders", ""); (err == nil) != tc.ok {
			t.Errorf("invalid acceptance %t: %v", tc.ok, err)
		}
	}
}
