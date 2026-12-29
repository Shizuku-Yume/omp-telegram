package bridge

import (
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"omp-telegram/internal/config"
	"omp-telegram/internal/store"
	"omp-telegram/internal/telegram"
)

func referenceWorker(t *testing.T) *worker {
	t.Helper()
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	b := &Bridge{cfg: config.Config{PersonalChat: true, AllowedUsers: []int64{7}, AllowedChats: []int64{7}}, bot: telegram.User{ID: 21}, db: db, storeLog: slog.Default()}
	return &worker{b: b, key: target{7, 11}, ctx: t.Context()}
}

func TestReferenceScopeAndRetention(t *testing.T) {
	w := referenceWorker(t)
	db := w.b.db
	owner := telegram.Message{MessageID: 80, MessageThreadID: 11, Chat: telegram.Chat{ID: 7, Type: "private"}, From: &telegram.User{ID: 7},
		Caption: "晚霞", Photo: []telegram.PhotoSize{{FileID: "private-file"}}, ReplyToMessage: &telegram.Message{Text: "private-quote"}}
	for id := int64(1); id <= 5; id++ {
		m := owner
		m.MessageID += id
		switch id {
		case 2:
			m.MessageThreadID = 0
		case 3:
			m.From = &telegram.User{ID: 8}
		case 4:
			m.HasProtectedContent = true
		}
		raw, err := json.Marshal(telegram.Update{UpdateID: id, Message: &m})
		requireStoreOK(t, err)
		requireStoreOK(t, db.Accept(id, raw))
		if id != 5 {
			requireStoreOK(t, db.Submit(id, m.MessageID))
		}
		w.admitReferences(queued{id: id, replyTo: m.MessageID, user: 7})
	}
	find := func(query string) []store.PersonalReference {
		t.Helper()
		r, err := db.FindReferences(t.Context(), 21, 7, 11, "image", query)
		requireStoreOK(t, err)
		return r
	}
	refs := find("晚霞")
	if len(refs) != 1 || refs[0].MessageID != 81 || refs[0].Kind != "owner_image" || refs[0].Ref == "" || len(find("private")) != 0 {
		t.Fatalf("lookup included unrelated data: %+v", refs)
	}
	for _, key := range [][3]int64{{21, 7, 0}, {22, 7, 11}, {21, 8, 11}} {
		if _, err := db.ResolveReference(key[0], key[1], key[2], refs[0].Ref); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("token accepted by another bot, chat or topic: %v", err)
		}
	}
	if _, err := db.ResolveReference(21, 7, 11, "81"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("numeric Telegram ID accepted as ref")
	}
	_, err := db.DB.Exec(`DELETE FROM inbox`)
	requireStoreOK(t, err)
	if len(find("晚霞")) != 0 || len(find("")) != 1 {
		t.Fatal("retention must drop search text but keep bounded metadata")
	}
}

func TestReferenceReactionNotAPrompt(t *testing.T) {
	w := referenceWorker(t)
	b := w.b
	m := telegram.Message{MessageID: 87, MessageThreadID: 11, Chat: telegram.Chat{Type: "private", ID: 7}}
	out := store.Output{Kind: "text", Chat: 7, Thread: 11}
	b.recordPersonalDelivery(out, m)
	refs, err := b.db.FindReferences(t.Context(), 21, 7, 11, "", "")
	requireStoreOK(t, err)
	if len(refs) != 0 {
		t.Fatal("control notice was indexed as assistant output")
	}
	out.AssistantBody = true
	b.recordPersonalDelivery(out, m)
	date := time.Now().Unix()
	react := func(id, by, target int64, emoji string) {
		t.Helper()
		icons := []telegram.ReactionType{}
		if emoji != "" {
			icons = append(icons, telegram.ReactionType{Type: "emoji", Emoji: emoji})
		}
		requireStoreOK(t, b.acceptReaction(telegram.Update{UpdateID: id, MessageReaction: &telegram.MessageReactionUpdated{
			Chat: m.Chat, MessageID: target, Date: date, User: &telegram.User{ID: by}, NewReaction: icons}}))
	}
	q := queued{id: 27, user: 7, replyTo: 97, text: "hello"}
	react(1, 8, 87, "👎")
	react(2, 7, 99, "👎")
	if w.withReactionContext(q, 4096) != q.text {
		t.Fatal("foreign actor or unknown original changed the prompt")
	}
	react(3, 7, 87, "👍")
	react(4, 7, 87, "❤")
	text := w.withReactionContext(q, 4096)
	if !strings.Contains(text, "❤") || strings.Contains(text, "👍") || !strings.HasSuffix(text, q.text) || w.withReactionContext(q, 64) != q.text {
		t.Fatalf("bad reaction context: %q", text)
	}
	w.key.thread = 0
	if w.withReactionContext(q, 4096) != q.text {
		t.Fatal("reaction crossed private topics")
	}
	w.key.thread = 11
	react(5, 7, 87, "")
	react(4, 7, 87, "❤")
	if text := w.withReactionContext(q, 4096); strings.Contains(text, "❤") || !strings.Contains(text, `"reaction_at"`) {
		t.Fatal("reaction removal was lost or replayed")
	}
	pending, err := b.db.Pending(10)
	requireStoreOK(t, err)
	if len(pending) != 0 {
		t.Fatal("reaction produced synthetic task")
	}
}
