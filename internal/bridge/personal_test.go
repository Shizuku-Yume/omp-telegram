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
	if !w.casual() || !w.progressHidden() || b.personalChat(-22, 0) || b.personalChat(22, 8) || b.personalChat(23, 0) {
		t.Fatal("casual mode leaked or was disabled")
	}
	if err := b.setWorkMode(true); err != nil {
		t.Fatal(err)
	}
	if w.casual() || w.progressHidden() || !w.personal() {
		t.Fatal("work mode did not switch presentation")
	}
	if err := b.setWorkMode(false); err != nil {
		t.Fatal(err)
	}
	if !w.casual() || !w.progressHidden() {
		t.Fatal("daily mode did not restore")
	}
	b.cfg.PanelURL = "https://example.org/panel/"
	msg := &telegram.Message{Chat: telegram.Chat{ID: 22, Type: "private"}, From: &telegram.User{ID: 22}, WebAppData: &telegram.WebAppData{Data: "work\n/stop"}}
	if !w.handlePanelData(incoming{msg: msg}) || !w.casual() {
		t.Fatal("untrusted WebApp command escaped whitelist")
	}
	msg.WebAppData.Data = "work"
	msg.From.ID = 23
	if !w.handlePanelData(incoming{msg: msg}) || !w.casual() {
		t.Fatal("accepted non-owner WebApp action")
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
