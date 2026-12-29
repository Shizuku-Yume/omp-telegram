package bridge

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"omp-telegram/internal/store"
	"omp-telegram/internal/telegram"
)

func burstInput(id int64, text string) incoming {
	return incoming{id: id, msg: &telegram.Message{
		MessageID: 100 + id, Date: 1000, Text: text,
		From: &telegram.User{ID: 7}, Chat: telegram.Chat{ID: 7, Type: "private"},
	}}
}

func TestBurstBoundaries(t *testing.T) {
	now := time.Now()
	var b textBurst
	if !b.add(burstInput(1, "first"), now) {
		t.Fatal("first message refused")
	}
	defer b.timer.Stop()
	for name, change := range map[string]func(*incoming){
		"command":       func(in *incoming) { in.msg.Text = "  /stop" },
		"question":      func(in *incoming) { in.msg.Text = "why?" },
		"wide question": func(in *incoming) { in.msg.Text = "何时？" },
		"long":          func(in *incoming) { in.msg.Text = strings.Repeat("字", burstRunes+1) },
		"reply":         func(in *incoming) { in.msg.ReplyToMessage = &telegram.Message{MessageID: 8} },
		"quote":         func(in *incoming) { in.msg.Quote = &telegram.TextQuote{Text: "answer"} },
		"attachment":    func(in *incoming) { in.msg.Document = &telegram.Document{} },
		"album":         func(in *incoming) { in.msg.MediaGroupID = "album" },
		"callback":      func(in *incoming) { in.callback = &telegram.CallbackQuery{} },
		"sender":        func(in *incoming) { in.msg.From.ID++ },
		"chat":          func(in *incoming) { in.msg.Chat.ID++ },
		"thread":        func(in *incoming) { in.msg.MessageThreadID++ },
		"backlog":       func(in *incoming) { in.msg.Date += 30 },
	} {
		in := burstInput(2, "next")
		change(&in)
		if b.add(in, now) {
			t.Fatalf("crossed %s boundary", name)
		}
	}
	if b.add(burstInput(3, "late"), now.Add(burstPause)) {
		t.Fatal("accepted input after deadline before timer selection")
	}
}

func TestBurstDeadline(t *testing.T) {
	for _, n := range []int{2, 5} {
		synctest.Test(t, func(t *testing.T) {
			var b textBurst
			start := time.Now()
			const interval = 600 * time.Millisecond
			for i := range n {
				if i > 0 {
					<-time.After(interval)
				}
				if !b.add(burstInput(int64(i+1), "text"), time.Now()) {
					t.Fatal("separated consecutive messages")
				}
			}
			want := min(time.Duration(n-1)*interval+burstPause, burstLimit)
			if got := (<-b.ready).Sub(start); got != want {
				t.Fatalf("flushed after %v, want %v", got, want)
			}
		})
	}
}

func TestBurstRecovery(t *testing.T) {
	for _, stale := range []bool{false, true} {
		dir := t.TempDir()
		db, err := store.Open(dir)
		requireStoreOK(t, err)
		var b textBurst
		now := time.Now()
		for i, text := range []string{"first", "  第二", "third"} {
			in := burstInput(int64(i+1), text)
			in.msg.MessageThreadID = 11
			in.msg.ReplyToMessage = &telegram.Message{MessageID: 11, ForumTopicCreated: &telegram.ForumTopicCreated{Name: "Travel"}}
			raw, err := json.Marshal(telegram.Update{UpdateID: in.id, Message: in.msg})
			requireStoreOK(t, err)
			requireStoreOK(t, db.Accept(in.id, raw))
			if !b.add(in, now) {
				t.Fatal("message refused")
			}
		}
		if stale {
			requireStoreOK(t, db.Mark(3, store.InboxCancelled))
		}
		_, err = b.take(db)
		if stale && !errors.Is(err, store.ErrInboxStateTransition) || !stale && err != nil {
			t.Fatalf("stale=%v: merge error %v", stale, err)
		}
		db.Close()
		db, err = store.Open(dir)
		requireStoreOK(t, err)
		pending, err := db.PendingAfter(-1, 3, 4)
		db.Close()
		requireStoreOK(t, err)
		want := []string{"first\n  第二\nthird"}
		if stale {
			want = []string{"first", "  第二"}
		}
		if len(pending) != len(want) {
			t.Fatalf("stale=%v: recovered %d prompts", stale, len(pending))
		}
		for i, row := range pending {
			var u telegram.Update
			requireStoreOK(t, json.Unmarshal(row.Raw, &u))
			if row.ID != int64(i+1) || u.UpdateID != row.ID || u.Message == nil || u.Message.MessageThreadID != 11 || u.Message.MessageID != 100+row.ID || u.Message.Text != want[i] {
				t.Fatalf("stale=%v: unexpected recovered update %s", stale, row.Raw)
			}
		}
	}
}
