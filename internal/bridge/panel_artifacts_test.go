package bridge

import (
	"encoding/json"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"omp-telegram/internal/store"
	"omp-telegram/internal/telegram"
)

func TestPanelArtifactResendUsesConfirmedTopicMessage(t *testing.T) {
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	b := &Bridge{db: db, tg: newTestTelegram(t), bot: telegram.User{ID: 5}}
	b.cfg.PersonalChat, b.cfg.PanelURL = true, "https://example.org/panel/"
	b.cfg.AllowedUsers, b.cfg.AllowedChats = []int64{7}, []int64{7}
	w := &worker{b: b, key: target{chat: 7, thread: 13}, ctx: t.Context(), binding: store.Binding{Generation: 3}}
	calls := 0
	previous := http.DefaultTransport
	defer func() { http.DefaultTransport = previous }()
	defer w.background.Wait()
	http.DefaultTransport = logTestTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		var fields map[string]int64
		if !strings.HasSuffix(req.URL.Path, "/copyMessage") || json.NewDecoder(req.Body).Decode(&fields) != nil ||
			fields["chat_id"] != 7 || fields["from_chat_id"] != 7 || fields["message_thread_id"] != 13 || fields["message_id"] != 921 {
			t.Error("copy not confined to confirmed original message and topic")
		}
		body := `{"ok":true,"result":{"message_id":922}}`
		if calls > 1 {
			body = `{"ok":false,"error_code":400,"description":"private failure details"}`
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	call := func(action, value string) panelReply {
		t.Helper()
		p := &panelCall{Action: action, Value: value, Thread: 13, Generation: 3, ctx: w.ctx, reply: make(chan panelReply, 1)}
		w.handlePanel(p)
		select {
		case result := <-p.reply:
			return result
		case <-time.After(3 * time.Second):
			t.Fatal("panel response timed out")
			return panelReply{}
		}
	}
	deliver := func(bot, chat, thread int64, export bool) string {
		t.Helper()
		enqueue := db.EnqueueArtifact
		if export {
			enqueue = db.EnqueueAttachment
		}
		if err := enqueue(chat, thread, "document", "/private/path", "sample.txt", "private caption"); err != nil {
			t.Fatal(err)
		}
		o, err := db.ClaimNextOutput(w.ctx, math.MaxInt64)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.MarkAttachmentDelivered(o.ID, bot, 921); err != nil {
			t.Fatal(err)
		}
		return strconv.FormatInt(o.ID, 10)
	}
	valid := deliver(5, 7, 13, false)
	for _, value := range []string{deliver(6, 7, 13, false), deliver(5, 8, 13, false), deliver(5, 7, 14, false), deliver(5, 7, 13, true), "921", "../sample.txt"} {
		if call("artifactResend", value).Error == "" || calls != 0 {
			t.Fatal("unauthorized copy reached Telegram")
		}
	}
	result := call("artifacts", "")
	page, ok := result.Data.(artifactPage)
	if !ok || len(page.Items) != 1 || !page.Items[0].CanResend || strconv.FormatInt(page.Items[0].ID, 10) != valid {
		t.Fatalf("unexpected artifact list: %+v", result)
	}
	data, err := json.Marshal(result.Data)
	if err != nil || strings.Contains(string(data), "private") || strings.Contains(string(data), `:921,`) || strings.Contains(string(data), `:921}`) || strings.Contains(string(data), `"921"`) {
		t.Fatal("list exposed Telegram message ID, snapshot path or caption")
	}
	if result := call("artifactResend", valid); result.Error != "" || calls != 1 {
		t.Fatalf("copy failed: %+v", result)
	}
	if result := call("artifactResend", valid); result.Error == "" || strings.Contains(result.Error, "private") || calls != 2 {
		t.Fatal("rejected copy retried or leaked Telegram error details")
	}
}
