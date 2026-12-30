package bridge

import (
	"encoding/json"
	"io"
	"net/http"
	"omp-telegram/internal/store"
	"omp-telegram/internal/telegram"
	"path/filepath"
	"strings"
	"testing"
)

func TestPersonalPinScopeAndReceipt(t *testing.T) {
	w := personalTask(t)
	db := w.b.db
	bot := w.b.bot.ID
	key := target{7, 12}
	for i, kind := range []string{"owner_text", "assistant_text"} {
		requireStoreOK(t, db.RecordReference(bot, 7, 12, store.PersonalReference{MessageID: int64(i + 31), Kind: kind}, 0, 0, false))
	}
	refs, err := db.FindReferences(t.Context(), bot, 7, 12, "text", "")
	requireStoreOK(t, err)
	if len(refs) != 2 {
		t.Fatal(refs)
	}
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	var calls []string
	http.DefaultTransport = logTestTransport(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		var got map[string]any
		requireStoreOK(t, json.NewDecoder(r.Body).Decode(&got))
		method := filepath.Base(r.URL.Path)
		calls = append(calls, method)
		if got["chat_id"] != float64(7) || got["message_id"] != float64(32) || method == "pinChatMessage" && got["disable_notification"] != true {
			t.Errorf("pin target: %v", got)
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"ok":true,"result":true}`))}, nil
	})
	for _, op := range []struct {
		action string
		ref    int
		thread int64
		ok     bool
	}{{"pin", 1, 12, false}, {"pin", 0, 13, false}, {"unpin", 0, 12, false}, {"pin", 0, 12, true}, {"pin", 0, 12, false}, {"unpin", 0, 12, true}, {"unpin", 0, 12, false}} {
		_, err := w.b.changePin(t.Context(), target{key.chat, op.thread}, socialRequest{Action: op.action, Ref: refs[op.ref].Ref})
		if (err == nil) != op.ok {
			t.Fatalf("pin operation %+v: %v", op, err)
		}
	}
	if strings.Join(calls, ",") != "pinChatMessage,unpinChatMessage" {
		t.Fatal(calls)
	}
}

func TestPersonalSequenceStopsWithPartialReceipts(t *testing.T) {
	w := personalTask(t)
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	var calls []string
	http.DefaultTransport = logTestTransport(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		var got map[string]any
		requireStoreOK(t, json.NewDecoder(r.Body).Decode(&got))
		calls = append(calls, got["text"].(string))
		if got["reply_parameters"] != nil {
			t.Error("unrequested quote")
		}
		if len(calls) == 2 {
			return nil, io.ErrUnexpectedEOF
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"ok":true,"result":{"message_id":123,"chat":{"type":"private","id":7}}}`))}, nil
	})
	parts := []personalItem{{Kind: "text", Value: "first"}, {Kind: "text", Value: "second"}, {Kind: "text", Value: "third"}}
	if p := w.b.socialProblem(socialRequest{Action: "sequence", Items: parts}, 9); p != "" {
		t.Fatal(p)
	}
	_, err := w.b.sendSequence(t.Context(), w.key, w.binding.Workspace, parts)
	if err == nil || strings.Join(calls, ",") != "first,second" {
		t.Fatalf("unexpected replay/tail: %v %v", calls, err)
	}
	rows, e := w.b.db.Receipts(t.Context(), w.b.bot.ID, 7, 0)
	requireStoreOK(t, e)
	if len(rows) != 2 || rows[1].Status != "confirmed" || rows[0].Status != "uncertain" {
		t.Fatalf("receipts: %+v", rows)
	}
}

func TestPersonalReceiptRealEvidenceOnly(t *testing.T) {
	w := personalTask(t)
	req := socialRequest{Action: "compose", Effect: "heart"}
	ids := []string{"112", "113"}
	m := telegram.Message{MessageID: 34, EffectID: telegram.EffectID("heart"), RichMessage: json.RawMessage(`{"blocks":[{"type":"paragraph","text":[{"type":"custom_emoji","custom_emoji_id":"112"},{"type":"text","text":"sensitive 113"}]}]}`)}
	w.b.recordLetterReceipt(w.key, req, ids, m, nil)
	m.EffectID = ""
	m.RichMessage = nil
	w.b.recordLetterReceipt(w.key, req, ids, m, nil)
	rows, e := w.b.db.Receipts(t.Context(), w.b.bot.ID, 7, 0)
	requireStoreOK(t, e)
	if len(rows) != 2 || !rows[1].EffectReturned || rows[0].EffectReturned || len(rows[0].EmojiReturned) > 0 || strings.Join(rows[1].EmojiReturned, ",") != "112" {
		t.Fatal(rows)
	}
	raw, _ := json.Marshal(rows)
	if strings.Contains(string(raw), "sensitive") {
		t.Fatal("body leaked in receipt")
	}
	other, e := w.b.db.Receipts(t.Context(), w.b.bot.ID, 7, 8)
	requireStoreOK(t, e)
	if len(other) > 0 {
		t.Fatal("cross-topic receipt")
	}
}

func TestPersonalLetterSearchRetention(t *testing.T) {
	w := personalTask(t)
	bot := w.b.bot.ID
	db := w.b.db
	body := letterBody([]telegram.LetterBlock{{Kind: "plain", Text: "前文"}, {Kind: "spoiler", Text: "谜底"}, {Kind: "details", Title: "附言", Text: "月亮"}})
	requireStoreOK(t, db.RecordReference(bot, 7, 0, store.PersonalReference{MessageID: 5, Kind: "assistant_text", CreatedAt: 1}, 0, 0, false))
	requireStoreOK(t, db.SaveLetter(bot, 7, 0, 5, body))
	check := func(q string, want int) {
		r, e := db.FindReferences(t.Context(), bot, 7, 0, "text", q)
		requireStoreOK(t, e)
		if len(r) != want {
			t.Errorf("search %s: %v", q, r)
		}
	}
	check("月亮", 1)
	check("谜底", 0)
	if !db.IsAuthoredLetter(t.Context(), bot, 7, 0, 5) || db.LetterContext(t.Context(), bot, 7, 2, 5) != "" {
		t.Fatal("letter ownership")
	}
	_, err := db.DB.Exec("delete from personal_references where message_id=5")
	requireStoreOK(t, err)
	check("月亮", 0)
	var n int
	requireStoreOK(t, db.DB.QueryRow("select count(*) from letter_bodies").Scan(&n))
	if n != 0 {
		t.Fatal("orphaned body")
	}
}
