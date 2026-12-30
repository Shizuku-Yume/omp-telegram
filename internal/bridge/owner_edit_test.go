package bridge

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"omp-telegram/internal/store"
	"omp-telegram/internal/telegram"
)

func ownerEditWorker(t *testing.T) *worker {
	t.Helper()
	w := referenceWorker(t)
	w.binding = store.Binding{Bot: 21, Chat: 7, Thread: 11, Session: "/sessions/first.jsonl", Generation: 1}
	requireStoreOK(t, w.b.db.Save(w.binding))
	return w
}

func ownerEditInput(t *testing.T, w *worker, id int64, text string) (telegram.Message, queued) {
	t.Helper()
	m := telegram.Message{MessageID: 80 + id, MessageThreadID: 11, Chat: telegram.Chat{ID: 7, Type: "private"}, From: &telegram.User{ID: 7}, Date: 100, Text: text}
	raw, err := json.Marshal(telegram.Update{UpdateID: id, Message: &m})
	requireStoreOK(t, err)
	requireStoreOK(t, w.b.db.AcceptContact(id, raw, 11))
	return m, queued{id: id, user: 7, replyTo: m.MessageID, text: text}
}

func TestOwnerEditPendingReopenAndRetention(t *testing.T) {
	w := ownerEditWorker(t)
	db := w.b.db
	m, q := ownerEditInput(t, w, 1, "first draft")
	m.Text, m.EditDate = "new draft", 101
	requireStoreOK(t, w.b.acceptOwnerEdit(telegram.Update{UpdateID: 2, EditedMessage: &m}))
	pending, err := db.Pending(5)
	requireStoreOK(t, err)
	if len(pending) != 1 || pending[0].ID != 1 {
		t.Fatal("edit created a new prompt or settled the pending original")
	}
	requireStoreOK(t, db.Submit(1, 0))
	if got := w.withOwnerEdits(q, 4096).text; got != "new draft" {
		t.Fatalf("pending input: %q", got)
	}
	requireStoreOK(t, db.ReopenSubmission(1))
	requireStoreOK(t, db.Submit(1, 0))
	if got := w.withOwnerEdits(q, 4096).text; got != "new draft" {
		t.Fatalf("busy retry lost the edit: %q", got)
	}
	w.admitReferences(q)
	requireStoreOK(t, db.FinishSubmitted(1, store.InboxDone))
	find := func(query string) int {
		refs, err := db.FindReferences(t.Context(), 21, 7, 11, "text", query)
		requireStoreOK(t, err)
		return len(refs)
	}
	if find("first draft") != 0 || find("new draft") != 1 {
		t.Fatal("reference search did not switch to the new body")
	}
	_, next := ownerEditInput(t, w, 3, "later")
	requireStoreOK(t, db.Submit(3, 0))
	if got := w.withOwnerEdits(next, 4096).text; got != next.text {
		t.Fatalf("applied edit was repeated as context: %q", got)
	}
	_, err = db.CleanupMessages(t.Context(), time.Now().Unix()+10)
	requireStoreOK(t, err)
	var count int
	requireStoreOK(t, db.DB.QueryRow(`SELECT count(*) FROM owner_revisions WHERE inbox_id=1`).Scan(&count))
	if count != 0 || find("new draft") != 0 {
		t.Fatal("cleanup retained replacement text")
	}
}

func TestOwnerEditCorrectionFencedAndConsumedOnce(t *testing.T) {
	w := ownerEditWorker(t)
	db := w.b.db
	m, q := ownerEditInput(t, w, 1, "draft")
	requireStoreOK(t, db.Submit(1, 0))
	w.admitReferences(q)
	requireStoreOK(t, db.FinishSubmitted(1, store.InboxDone))
	edit := func(id, at int64, text string) {
		t.Helper()
		m.Text, m.EditDate = text, at
		requireStoreOK(t, w.b.acceptOwnerEdit(telegram.Update{UpdateID: id, EditedMessage: &m}))
	}
	edit(2, 101, "obsolete")
	edit(3, 101, "corrected")
	edit(2, 101, "obsolete")
	edit(4, 100, "stale")
	edit(5, 103, " /stop")
	_, next := ownerEditInput(t, w, 6, "what now?")
	requireStoreOK(t, db.Submit(6, 0))
	w.binding.Session = "/sessions/another.jsonl"
	if got := w.withOwnerEdits(next, 4096).text; got != next.text {
		t.Fatal("edit leaked to a different session")
	}
	w.binding.Session = "/sessions/first.jsonl"
	if got := w.withOwnerEdits(next, 64).text; got != next.text {
		t.Fatal("context exceeded the prompt frame budget")
	}
	got := w.withOwnerEdits(next, 4096).text
	if !strings.Contains(got, `"message_id":81`) || !strings.Contains(got, "corrected") || !strings.HasSuffix(got, next.text) || strings.Contains(got, "obsolete") || strings.Contains(got, "/stop") {
		t.Fatalf("wrong correction: %q", got)
	}
	requireStoreOK(t, db.FinishSubmitted(6, store.InboxUncertain))
	edit(7, 104, "corrected")
	_, later := ownerEditInput(t, w, 8, "later")
	requireStoreOK(t, db.Submit(8, 0))
	if got := w.withOwnerEdits(later, 4096).text; got != later.text {
		t.Fatalf("replayed after uncertainty or metadata-only edit: %q", got)
	}
}

func TestOwnerEditRejectsUntrustedAndCommandSources(t *testing.T) {
	w := ownerEditWorker(t)
	db := w.b.db
	m, _ := ownerEditInput(t, w, 1, "draft")
	cmd, _ := ownerEditInput(t, w, 2, "/new")
	id := int64(3)
	for _, mutate := range []func(*telegram.Message){
		func(m *telegram.Message) { m.From = &telegram.User{ID: 8} },
		func(m *telegram.Message) { m.Chat.Type = "supergroup" },
		func(m *telegram.Message) { m.MessageThreadID = 12 },
		func(m *telegram.Message) { m.HasProtectedContent = true },
		func(m *telegram.Message) { m.MessageID = cmd.MessageID },
		func(m *telegram.Message) { m.Text = " /stop" },
		func(m *telegram.Message) { m.MessageID = 999 },
		func(m *telegram.Message) { w.b.cfg.PersonalChat = false },
	} {
		edited := m
		edited.Text, edited.EditDate = "untrusted", 101
		mutate(&edited)
		requireStoreOK(t, w.b.acceptOwnerEdit(telegram.Update{UpdateID: id, EditedMessage: &edited}))
		id++
	}
	var saved int
	requireStoreOK(t, db.DB.QueryRow(`SELECT count(*) FROM owner_revisions WHERE body IS NOT NULL`).Scan(&saved))
	pending, err := db.Pending(20)
	requireStoreOK(t, err)
	offset, err := db.Offset()
	requireStoreOK(t, err)
	if saved != 0 || len(pending) != 2 || offset != id {
		t.Fatalf("untrusted edits: saved=%d pending=%d offset=%d", saved, len(pending), offset)
	}
}
