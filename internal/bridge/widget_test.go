package bridge

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"omp-telegram/internal/telegram"
)

type widgetTransport struct {
	edit       map[string]any
	rejectEdit bool
	rejectSend bool
}

func (f *widgetTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	var fields map[string]any
	if err := json.NewDecoder(r.Body).Decode(&fields); err != nil {
		return nil, err
	}
	status, body := 200, `{"ok":true,"result":true}`
	switch filepath.Base(r.URL.Path) {
	case "sendWidget":
		body = `{"ok":true,"result":{"message_id":23,"chat":{"id":7,"type":"private"}}}`
		if f.rejectSend {
			status, body = 400, `{"ok":false,"error_code":400,"description":"Bad Request: INPUT_MEDIA_WIDGET_NOT_ALLOWED"}`
		}
	case "editMessageWidgetData":
		f.edit = fields
		if f.rejectEdit {
			status, body = 400, `{"ok":false,"error_code":400,"description":"unavailable"}`
		}
	}
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

func TestWidgetOwnerTestAndReminderReceipt(t *testing.T) {
	w, _, _ := setupWorkspaceWorker(t)
	w.key = target{chat: 7}
	b := w.b
	b.cfg.PersonalChat = true
	b.cfg.AllowedUsers, b.cfg.AllowedChats = []int64{7}, []int64{7}
	b.cfg.PanelURL = "https://example.org/panel/"
	b.cfg.ActivityCommand = filepath.Join(b.cfg.DataDir, "activity")
	requireStoreOK(t, os.WriteFile(b.cfg.ActivityCommand, []byte(`#!/bin/sh
case "$1:$2" in
widget:later:0123456789abcdef:48) echo '{"applied":true,"text":"deferred"}' ;;
*) echo '{"text":"stale"}' ;;
esac
`), 0700))
	f := &widgetTransport{}
	http.DefaultTransport = f
	b.tg = newTestTelegram(t)
	panel := func(value string) {
		t.Helper()
		p := &panelCall{Action: "widget", Value: value, ctx: t.Context(), reply: make(chan panelReply, 1)}
		w.panelWidget(p)
		if reply := <-p.reply; reply.Error != "" {
			t.Fatal(reply.Error)
		}
	}
	state := func(enabled bool) widgetState {
		t.Helper()
		s, err := b.widgetState()
		requireStoreOK(t, err)
		if s.Enabled != enabled {
			t.Fatalf("enabled = %v, want %v", s.Enabled, enabled)
		}
		return s
	}
	var id int64
	tap := func(mid int64, data string) {
		t.Helper()
		id++
		q := &telegram.WidgetQuery{ID: "q", Chat: telegram.Chat{ID: 7, Type: "private"}, From: telegram.User{ID: 7}, MessageID: mid, Data: data}
		q.Type.Type = "data"
		u := telegram.Update{UpdateID: id, WidgetQuery: q}
		raw, err := json.Marshal(u)
		requireStoreOK(t, err)
		requireStoreOK(t, b.db.Accept(id, raw))
		msg := b.authorizedTarget(u)
		if msg == nil {
			t.Fatal("private query rejected")
		}
		w.handle(incoming{id: id, msg: msg, widget: q})
	}
	f.rejectSend = true
	blocked := &panelCall{Action: "widget", Value: "test", ctx: t.Context(), reply: make(chan panelReply, 1)}
	w.panelWidget(blocked)
	if msg := (<-blocked.reply).Error; !strings.Contains(msg, "拒绝了这次") || !strings.Contains(msg, "普通提醒") || state(false).Test != 0 {
		t.Fatalf("expected a rejected test with ordinary reminders and no pending widget, got %q", msg)
	}
	f.rejectSend = false
	panel("test")
	state(false)
	tap(22, "enable")
	state(false)
	f.rejectEdit = true
	tap(23, "enable")
	s := state(false)
	f.rejectEdit = false
	s.Expires = time.Now().Add(-time.Second).Unix()
	requireStoreOK(t, b.saveWidget(s))
	tap(23, "enable")
	state(false)
	b.expireWidgetTest(t.Context())
	if state(false).Test != 0 {
		t.Fatal("expired diagnostic still pending")
	}
	panel("test")
	tap(23, "enable")
	state(true)
	b.expireWidgetTest(t.Context())
	state(true)
	f.edit = nil
	tap(47, "pa:later:0123456789abcdef")
	if f.edit != nil {
		t.Fatal("stale action changed the card")
	}
	tap(48, "pa:later:0123456789abcdef")
	if f.edit["chat_data"] != "deferred" || f.edit["message_id"] != float64(48) {
		t.Fatal("missing in-place snooze receipt")
	}
	panel("off")
	tap(23, "enable")
	state(false)
}

func TestWidgetRejectsNonOwnerOrNonStaticQueries(t *testing.T) {
	for _, change := range []func(*telegram.WidgetQuery){
		func(q *telegram.WidgetQuery) { q.From.ID++ }, func(q *telegram.WidgetQuery) { q.Chat.Type = "group" },
		func(q *telegram.WidgetQuery) { q.WidgetID = "shared" }, func(q *telegram.WidgetQuery) { q.InlineMessageID = "inline" },
		func(q *telegram.WidgetQuery) { q.Type.Type = "sign_data" }, func(q *telegram.WidgetQuery) { q.MessageID = 0 },
	} {
		q := &telegram.WidgetQuery{ID: "q", Chat: telegram.Chat{ID: 7, Type: "private"}, From: telegram.User{ID: 7}, MessageID: 23, Data: "enable"}
		q.Type.Type = "data"
		change(q)
		if m, _ := updateSender(telegram.Update{WidgetQuery: q}); m != nil {
			t.Fatal("accepted out-of-scope widget query")
		}
	}
}
