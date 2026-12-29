package bridge

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"omp-telegram/internal/config"
	"omp-telegram/internal/store"
)

func panelTestAuth(user int64, when time.Time) string {
	raw := fmt.Sprintf(`{"id":%d,"first_name":"小 + A&B"}`, user)
	fields := url.Values{"user": {raw}, "query_id": {"test+query"}, "auth_date": {fmt.Sprint(when.Unix())}, "signature": {"extra-field"}}
	key := hmac.New(sha256.New, []byte("WebAppData"))
	key.Write([]byte("fixture-token"))
	mac := hmac.New(sha256.New, key.Sum(nil))
	fmt.Fprintf(mac, "auth_date=%d\nquery_id=test+query\nsignature=extra-field\nuser=%s", when.Unix(), raw)
	fields.Set("hash", hex.EncodeToString(mac.Sum(nil)))
	return "tma " + fields.Encode()
}

func TestPanelHTTPAuthorizesOwnerAndRejectsReplay(t *testing.T) {
	cfg := config.Config{Token: "fixture-token", PersonalChat: true, AllowedChats: []int64{7}, AllowedUsers: []int64{7}, PanelURL: "https://example.org/panel/", DataDir: t.TempDir()}
	cfg.ActivityCommand = filepath.Join(cfg.DataDir, "adapter")
	requireStoreOK(t, os.WriteFile(cfg.ActivityCommand, []byte(`#!/bin/sh
case "$1:$2" in
reminders:) echo '{"text":"One","rows":[[{"text":"Later","callback_data":"pa:later:0123456789abcdef"}]]}' ;;
later:0123456789abcdef) echo recorded >> "$0.calls"; echo '{"text":"Delayed"}' ;;
*) exit 1 ;;
esac
`), 0700))
	b := &Bridge{cfg: cfg, ctx: t.Context()}
	s := &panelAPI{b: b, origin: "https://example.org", seen: make(map[string]time.Time), slots: make(chan struct{}, 1)}
	request := func(auth, origin, body string, want int) string {
		t.Helper()
		r := httptest.NewRequest("POST", "/api", strings.NewReader(body))
		r.Header.Set("Origin", origin)
		r.Header.Set("Authorization", auth)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != want || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("panel HTTP %d want %d: %s", w.Code, want, w.Body)
		}
		return w.Body.String()
	}
	now := time.Now()
	auth := panelTestAuth(7, now)
	body := `{"action":"reminders","value":"pa:later:0123456789abcdef","requestId":"reminder-1"}`
	for _, bad := range []string{"", panelTestAuth(8, now), panelTestAuth(7, now.Add(-31*time.Minute)), panelTestAuth(7, now.Add(time.Hour)), auth + "&user=7", strings.Replace(auth, "test%2Bquery", "other", 1)} {
		request(bad, s.origin, body, 401)
	}
	request(auth, "https://other.example.org", body, 401)
	for _, bad := range []string{`{"action":"/stop"}`, `{"action":"reminders","value":"pa:later:../.."}`, `{"action":"activity","value":"pa:later:0123456789abcdef"}`, `{"action":"stop","chat":8}`, `{"action":"reminders"}{}`} {
		request(auth, s.origin, bad, 400)
	}
	if page := request(auth, s.origin, `{"action":"reminders"}`, 200); !strings.Contains(page, "pa:later:") {
		t.Fatal("missing reminder controls")
	}
	if result := request(auth, s.origin, body, 200); !strings.Contains(result, "Delayed") {
		t.Fatal("missing in-panel receipt")
	}
	request(auth, s.origin, body, 409)
	data, err := os.ReadFile(cfg.ActivityCommand + ".calls")
	requireStoreOK(t, err)
	if string(data) != "recorded\n" {
		t.Fatal("untrusted or duplicate mutation reached adapter")
	}
}

func TestPanelRouteFencesTopicAndGeneration(t *testing.T) {
	w, f, _ := setupWorkspaceWorker(t)
	b := w.b
	b.ctx = w.ctx
	b.cfg.PersonalChat = true
	b.cfg.PanelURL = "https://example.org/panel/"
	b.cfg.AllowedUsers = []int64{7}
	b.cfg.AllowedChats = []int64{7}
	w.key = target{chat: 7, thread: 11}
	w.input = make(chan incoming, 1)
	w.binding = store.Binding{Bot: b.bot.ID, Chat: 7, Thread: 11, Generation: 4}
	for _, chat := range []int64{7, 8} {
		_, err := b.db.DB.Exec(`INSERT INTO bindings(bot,chat,thread,workspace,session,running,generation) VALUES(?,?,11,'/private','',0,4)`, b.bot.ID, chat)
		requireStoreOK(t, err)
		requireStoreOK(t, b.db.ObserveTopicName(b.bot.ID, chat, 11, fmt.Sprintf("Topic-%d", chat)))
	}
	workers := map[target]*worker{w.key: w}
	invoke := func(thread int64, action string) panelReply {
		p := &panelCall{ctx: w.ctx, Thread: thread, Action: action, Generation: 3, reply: make(chan panelReply, 1)}
		b.routePanel(workers, p)
		select {
		case in := <-w.input:
			w.handle(in)
		case reply := <-p.reply:
			return reply
		case <-w.ctx.Done():
			t.Fatal("lost panel request")
		}
		select {
		case reply := <-p.reply:
			return reply
		case <-w.ctx.Done():
			t.Fatal("lost panel response")
			return panelReply{}
		}
	}
	body, err := json.Marshal(invoke(11, "home"))
	requireStoreOK(t, err)
	if !strings.Contains(string(body), "Topic-7") || strings.Contains(string(body), "Topic-8") || strings.Contains(string(body), "/private") {
		t.Fatalf("topic leak: %s", body)
	}
	if invoke(99, "home").Error == "" || len(workers) != 1 {
		t.Fatal("created an unknown private topic")
	}
	w.queue = []queued{{id: 123, text: "keep"}}
	if invoke(11, "stop").Error == "" || len(w.queue) != 1 {
		t.Fatal("stale stop crossed binding generation")
	}
	var count int
	requireStoreOK(t, b.db.DB.QueryRow("SELECT count(*) FROM outbox").Scan(&count))
	if count != 0 || len(f.messages) != 0 {
		t.Fatal("panel generated chat traffic")
	}
}
