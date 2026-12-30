package bridge

import (
	"encoding/json"
	"strings"
	"testing"

	"omp-telegram/internal/store"
	"omp-telegram/internal/telegram"
)

func TestOwnerCaptionRemovalDoesNotResubmitMedia(t *testing.T) {
	w := ownerEditWorker(t)
	db := w.b.db
	m := telegram.Message{MessageID: 81, MessageThreadID: 11, Chat: telegram.Chat{ID: 7, Type: "private"}, From: &telegram.User{ID: 7},
		Caption: "old caption", Photo: []telegram.PhotoSize{{FileID: "secret-image"}}}
	raw, err := json.Marshal(telegram.Update{UpdateID: 1, Message: &m})
	requireStoreOK(t, err)
	requireStoreOK(t, db.Accept(1, raw))
	requireStoreOK(t, db.Submit(1, 0))
	q := queued{id: 1, user: 7, replyTo: 81, text: "prepared media"}
	m.Caption, m.EditDate = "", 101
	m.ReplyToMessage = &telegram.Message{Text: "private quote"}
	requireStoreOK(t, w.b.acceptOwnerEdit(telegram.Update{UpdateID: 2, EditedMessage: &m}))
	if got := w.withOwnerEdits(q, 4096).text; got != q.text {
		t.Fatal("edit replaced a prepared media prompt")
	}
	w.admitReferences(q)
	requireStoreOK(t, db.FinishSubmitted(1, store.InboxDone))
	refs, err := db.FindReferences(t.Context(), 21, 7, 11, "image", "old caption")
	requireStoreOK(t, err)
	if len(refs) != 0 {
		t.Fatal("removed caption still searchable")
	}
	_, next := ownerEditInput(t, w, 3, "next")
	requireStoreOK(t, db.Submit(3, 0))
	got := w.withOwnerEdits(next, 4096).text
	if !strings.Contains(got, `"text_or_caption":""`) || !strings.Contains(got, `"message_id":81`) || strings.Contains(got, "secret-image") || strings.Contains(got, "private quote") {
		t.Fatalf("unsafe caption context: %q", got)
	}
}
