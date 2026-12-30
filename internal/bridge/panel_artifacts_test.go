package bridge

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"omp-telegram/internal/store"
	"omp-telegram/internal/telegram"
)

func TestPanelAttachmentOnlyHistoryFollowsReceipts(t *testing.T) {
	for _, result := range []store.OutboxState{store.OutboxDone, store.OutboxFailed, store.OutboxUncertain} {
		t.Run(string(result), func(t *testing.T) {
			w := timelineWorker(t)
			db, b, id, task := w.b.db, w.binding, w.active, w.artifactTask()
			requireStoreOK(t, db.Accept(id, []byte(`{"update_id":11}`)))
			requireStoreOK(t, db.Mark(id, store.InboxSubmitted))
			requireStoreOK(t, db.EnqueueArtifact(b.Chat, b.Thread, task, "document", "", "a.pdf", ""))
			o, err := db.ClaimNextOutput(w.ctx, math.MaxInt64)
			requireStoreOK(t, err)
			state, err := db.FinishAttachmentTurn(w.ctx, id, b.Chat, b.Thread, task, 1)
			requireStoreOK(t, err)
			w.logTaskComplete(id, string(state))
			w.active = 0
			check := func(status string, count int) {
				t.Helper()
				history := readTimeline(t, w, "").History
				if len(history) != 1 || history[0].Status != status || history[0].ArtifactCount != count {
					t.Fatalf("expected %s with %d files, got %+v", status, count, history)
				}
			}
			check("delivering", 0)
			count := 0
			if result == store.OutboxDone {
				requireStoreOK(t, db.MarkAttachmentDelivered(o.ID, b.Bot, 123))
				count = 1
			} else {
				requireStoreOK(t, db.MarkOutput(o.ID, result))
			}
			check(string(result), count)
			_, err = db.DB.Exec("DELETE FROM inbox WHERE id=?", id)
			requireStoreOK(t, err)
			check("receipt_expired", count)
		})
	}
}

func TestPanelArtifactsLateTaskReceipts(t *testing.T) {
	w := timelineWorker(t)
	b, db, ctx := w.binding, w.b.db, w.ctx
	task := w.artifactTask()
	w.logTaskComplete(w.active, "done")
	w.active++
	other := w.artifactTask()
	w.logTaskComplete(w.active, "done")
	w.active = 0
	check := func(want int) {
		t.Helper()
		page := readTimeline(t, w, "")
		if len(page.History) != 2 || page.History[0].ArtifactCount != 0 || page.History[1].ArtifactCount != want {
			t.Fatalf("incorrect per-task receipt counts: %+v", page.History)
		}
		items, err := db.PanelArtifacts(ctx, b.Bot, b.Chat, b.Thread, math.MaxInt64, task, "", "", 20)
		if err != nil || len(items) != want {
			t.Fatalf("task filter: %+v, %v", items, err)
		}
		for _, item := range items {
			if !item.CanResend || item.Task != task || item.Name != "网站" && item.Name != "build.apk" {
				t.Fatalf("unexpected receipt: %+v", item)
			}
		}
	}
	claim := func(thread int64, key, kind, name string) store.Output {
		t.Helper()
		if err := db.EnqueueArtifact(b.Chat, thread, key, kind, "", name, "https://example.org/release"); err != nil {
			t.Fatal(err)
		}
		o, err := db.ClaimNextOutput(ctx, math.MaxInt64)
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	o := claim(b.Thread, task, "link", "网站")
	check(0)
	if err := db.MarkAttachmentDelivered(o.ID, b.Bot, 200); err != nil {
		t.Fatal(err)
	}
	check(1)
	for _, state := range []store.OutboxState{store.OutboxFailed, store.OutboxUncertain} {
		failed := claim(b.Thread, task, "photo", "failure.png")
		if err := db.MarkOutput(failed.ID, state); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ArtifactMessage(ctx, b.Bot, b.Chat, b.Thread, failed.ID); !errors.Is(err, sql.ErrNoRows) {
			t.Fatal("unconfirmed upload became copyable")
		}
	}
	for _, scope := range []struct{ bot, thread int64 }{{b.Bot + 1, b.Thread}, {b.Bot, b.Thread + 1}} {
		foreign := claim(scope.thread, task, "document", "foreign.txt")
		if err := db.MarkAttachmentDelivered(foreign.ID, scope.bot, 201); err != nil {
			t.Fatal(err)
		}
	}
	missing := claim(b.Thread, other, "document", "no-receipt.zip")
	if err := db.MarkAttachmentDelivered(missing.ID, b.Bot, 0); err != nil {
		t.Fatal(err)
	}
	check(1)
	build := claim(b.Thread, task, "document", "build.apk")
	if err := db.MarkAttachmentDelivered(build.ID, b.Bot, 202); err != nil {
		t.Fatal(err)
	}
	check(2)
	if _, err := db.DB.Exec("DELETE FROM outbox WHERE id=?", o.ID); err != nil {
		t.Fatal(err)
	}
	check(1)
}

func TestPanelArtifactHostToolProducts(t *testing.T) {
	w := fenceWorker(t)
	w.progress.StartedAt = time.Unix(1000, 0)
	for _, raw := range []string{"https://localhost/path", "https://example.org/?signature=private"} {
		fenceEvent(t, w, map[string]any{"type": "host_tool_call", "id": "invalid", "toolName": "telegram_send", "arguments": map[string]string{"kind": "link", "url": raw}})
	}
	if fenceCount(t, w) != 0 {
		t.Fatal("unsafe URL queued")
	}
	if err := os.WriteFile(filepath.Join(w.binding.Workspace, "build.apk"), []byte("test"), 0600); err != nil {
		t.Fatal(err)
	}
	fenceBatch(t, w, "build", "telegram_send", "site", "telegram_send")
	fenceEvent(t, w, map[string]any{"type": "host_tool_call", "id": "site-request", "toolCallId": "site", "toolName": "telegram_send", "arguments": map[string]string{"kind": "link", "name": "演示", "url": "https://example.org/release"}})
	fenceSend(t, w, "build-request", "build", "build.apk")
	w.preparedSend(fencePrepare(t, w))
	fenceEnd(t, w, "build", "telegram_send", false)
	rows, err := w.b.db.DB.Query(`SELECT name,artifact_task,kind,path,text FROM outbox WHERE kind!='text' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for _, want := range []string{"build.apk", "演示"} {
		var name, task, kind, path, text string
		if !rows.Next() || rows.Scan(&name, &task, &kind, &path, &text) != nil || name != want || task != w.artifactTask() {
			t.Fatalf("missing ordered task product: %s", want)
		}
		if want == "演示" && (kind != "link" || path != "" || text != "https://example.org/release") {
			t.Fatal("link was not queued as a standalone message")
		}
	}
	if rows.Next() || rows.Err() != nil {
		t.Fatal("unexpected additional deliveries or read failure")
	}
}

func TestPanelArtifactLinkDelivery(t *testing.T) {
	for _, raw := range []string{
		"http://example.org/", "https://example.org/?token=private", "https://example.org/#private", "https://example.org/%3Ftoken",
		"https://user:pass@example.org/", "https://example.org:9999/", "https://127.0.0.1/", "https://[::1]/", "https://192.168.0.1/",
		"https://10.0.0.1.nip.io/", "https://169.254.169.254/", "https://localhost/", "https://host.internal/", "https://printer.local/",
		"https://example.org/\nhttps://other.org", "https://example.org\\@localhost/", "https://example.org/private?X-Amz-Signature=test",
	} {
		if telegram.ValidArtifactLink(raw) {
			t.Errorf("unsafe product accepted: %q", raw)
		}
		for _, kind := range []string{"link", "document"} {
			if name := artifactDisplayName(store.PanelArtifact{Name: raw, Kind: kind}); name != "HTTPS" && name != "附件" {
				t.Errorf("unsafe preview: %q", name)
			}
		}
	}
	const link = "https://example.org/releases/v1.0/app-arm64.apk"
	previous := http.DefaultTransport
	defer func() { http.DefaultTransport = previous }()
	receiptThread := 13
	http.DefaultTransport = logTestTransport(func(req *http.Request) (*http.Response, error) {
		var payload struct {
			Chat    int64  `json:"chat_id"`
			Thread  int64  `json:"message_thread_id"`
			Text    string `json:"text"`
			Preview struct {
				Disabled bool `json:"is_disabled"`
			} `json:"link_preview_options"`
		}
		if !strings.HasSuffix(req.URL.Path, "/sendMessage") || json.NewDecoder(req.Body).Decode(&payload) != nil || payload.Chat != 7 || payload.Thread != 13 || payload.Text != link || !payload.Preview.Disabled {
			t.Fatal("product link fetched, modified, unfurled, or routed outside the topic")
		}
		body := `{"ok":true,"result":{"message_id":123,"chat":{"id":7},"message_thread_id":` + strconv.Itoa(receiptThread) + `}}`
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	message, err := newTestTelegram(t).SendArtifactLink(t.Context(), 7, 13, link)
	if err != nil || message.MessageID != 123 {
		t.Fatalf("missing link receipt: %v", err)
	}
	receiptThread++
	if _, err := newTestTelegram(t).SendArtifactLink(t.Context(), 7, 13, link); err == nil || !telegram.DeliveryUncertain(err) {
		t.Fatal("mismatched topic receipt accepted or safe to replay")
	}
}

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
		var err error
		if export {
			err = db.EnqueueAttachment(chat, thread, "document", "/private/path", "sample.txt", "private caption")
		} else {
			err = db.EnqueueArtifact(chat, thread, "", "document", "/private/path", "sample.txt", "private caption")
		}
		if err != nil {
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
