package bridge

import (
	"context"
	"encoding/json"
	"omp-telegram/internal/store"
	"omp-telegram/internal/telegram"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPersonalContactClocksAndHealth(t *testing.T) {
	w, _, _ := setupWorkspaceWorker(t)
	b := w.b
	b.cfg.PersonalChat = true
	b.cfg.AllowedUsers = []int64{7}
	b.cfg.AllowedChats = []int64{7}
	w.key = target{chat: 7}
	m := telegram.Message{From: &telegram.User{ID: 7}, Chat: telegram.Chat{ID: 7, Type: "private"}, MessageID: 10, MessageThreadID: 9}
	if b.ownerContact(&m) || b.ownerContact(nil) {
		t.Fatal("service update counted as conversation")
	}
	m.Text = "ordinary"
	if !b.ownerContact(&m) {
		t.Fatal("topic activity was missed")
	}
	m.From.ID = 33
	if b.ownerContact(&m) {
		t.Fatal("foreign activity")
	}
	value := func(key string) int64 {
		var n int64
		requireStoreOK(t, b.db.DB.QueryRow(`SELECT coalesce((SELECT value FROM meta WHERE key=?),0)`, key).Scan(&n))
		return n
	}
	requireStoreOK(t, b.db.AcceptContact(11, []byte("{}"), 9))
	requireStoreOK(t, b.db.AcceptContact(11, []byte("{}"), 9))
	requireStoreOK(t, b.db.Accept(12, []byte("{}")))
	if value("contact_revision") != 1 || value("contact_owner_ms") <= 0 || value("contact_main_ms") != 0 {
		t.Fatal("replay/control advanced activity or marked principal topic answered")
	}
	requireStoreOK(t, b.db.AcceptContact(13, []byte("{}"), 0))
	if value("contact_main_ms") == 0 {
		t.Fatal("main contact not recorded")
	}
	b.recordPersonalDelivery(store.Output{Chat: 7, Kind: "text", Thread: 9}, m)
	if value("contact_revision") != 2 {
		t.Fatal("receipt counted as ordinary reply")
	}
	b.recordPersonalDelivery(store.Output{Chat: 7, Kind: "text", Thread: 9, AssistantBody: true}, m)
	if value("contact_revision") != 3 || value("contact_reply_ms") == 0 {
		t.Fatal("reply not recorded")
	}
	w.busy = true
	w.active = 13
	observe := func(reason string, status int) {
		raw, err := json.Marshal(message{Provider: "fixture", ModelID: "test", Role: "assistant", StopReason: reason, ErrorStatus: status})
		requireStoreOK(t, err)
		w.observePanelModel(rpcEvent{Type: "message_end", Message: raw})
	}
	observe("error", 503)
	observe("aborted", 0)
	observe("error", 429)
	if value("model_failures") != 2 || value("model_failure_at") == 0 {
		t.Fatal("missing provider degradation evidence")
	}
	w.key.thread = 9
	observe("stop", 0)
	w.key.thread = 0
	if value("model_failures") != 2 {
		t.Fatal("a different topic reset failure streak")
	}
	observe("stop", 0)
	if value("model_success_at") == 0 || value("model_failures") != 0 {
		t.Fatal("fresh generation did not clear degradation")
	}
	for _, signal := range []store.Signal{store.WorkerFailure, store.PollFailure, store.WorkerFailure} {
		requireStoreOK(t, b.db.RecordSignal(signal, time.Unix(1400, 0)))
	}
	if value("worker_errors") != 2 || value("worker_error_at") != 1400 || value("last_poll_error") != 1400 {
		t.Fatal("observation counters lost")
	}
}

func TestPersonalContactSeedUsesOnlySameOwnerAndNeverRewinds(t *testing.T) {
	w, _, _ := setupWorkspaceWorker(t)
	db := w.b.db
	for i, r := range []struct {
		bot, chat, thread int64
		kind              string
	}{{1, 7, 0, "owner_text"}, {1, 7, 2, "owner_image"}, {1, 7, 2, "assistant_text"}, {2, 7, 0, "owner_text"}, {1, 8, 0, "owner_text"}} {
		requireStoreOK(t, db.RecordReference(r.bot, r.chat, r.thread, store.PersonalReference{Kind: r.kind, MessageID: int64(1 + i), CreatedAt: int64(80 + i)}, 0, 0, false))
	}
	requireStoreOK(t, db.SeedContact(1, 7))
	for key, want := range map[string]int64{"contact_owner_ms": 81000, "contact_main_ms": 80000, "contact_reply_ms": 82000} {
		var n int64
		requireStoreOK(t, db.DB.QueryRow("SELECT value FROM meta WHERE key=?", key).Scan(&n))
		if n != want {
			t.Fatalf("%s: got %d want %d", key, n, want)
		}
	}
	requireStoreOK(t, db.AcceptContact(14, []byte("{}"), 0))
	requireStoreOK(t, db.SeedContact(1, 7))
	var now int64
	requireStoreOK(t, db.DB.QueryRow(`SELECT value FROM meta WHERE key='contact_main_ms'`).Scan(&now))
	if now <= 80000 {
		t.Fatal("restart restored stale activity")
	}
}
func TestPanelDashboardPartialAvailability(t *testing.T) {
	w, _, _ := setupWorkspaceWorker(t)
	b := w.b
	b.cfg.DataDir = t.TempDir()
	b.cfg.ActivityCommand = filepath.Join(b.cfg.DataDir, "sample")
	requireStoreOK(t, os.WriteFile(filepath.Join(b.cfg.DataDir, "panel-assets.json"), []byte(`{"calendar":"f123456789abcde0"}`), 0600))
	requireStoreOK(t, os.WriteFile(b.cfg.ActivityCommand, []byte(`#!/bin/sh
[ "$1:$2" = 'panel:calendar_summary' ] || exit 2
echo '{"data":{"count":3,"activity":"active"}}'
`), 0700))
	page := map[string]any{"thread": int64(9)}
	b.dashboardExtras(t.Context(), page)
	if page["assets"].(map[string]string)["calendar"] != "f123456789abcde0" || string(page["calendar"].(json.RawMessage)) != `{"count":3,"activity":"active"}` {
		t.Fatal("first paint missed version or calendar")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	delete(page, "calendar")
	b.dashboardExtras(ctx, page)
	if page["calendar"] != nil || page["thread"] != int64(9) {
		t.Fatal("unavailable optional adapter broke the page")
	}
}
