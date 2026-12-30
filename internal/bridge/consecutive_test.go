package bridge

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"omp-telegram/internal/store"
	"omp-telegram/internal/telegram"
)

func consecutivePhoto(id int64, caption string) incoming {
	in := burstInput(id, "")
	in.msg.Photo = []telegram.PhotoSize{{FileID: "photo", Width: 8, Height: 8}}
	in.msg.Caption = caption
	return in
}

func acceptConsecutive(t *testing.T, db *store.Store, in incoming) {
	t.Helper()
	raw, err := json.Marshal(telegram.Update{UpdateID: in.id, Message: in.msg})
	requireStoreOK(t, err)
	requireStoreOK(t, db.Accept(in.id, raw))
}

func TestPhotoBurstRecoveryAndFailedDownload(t *testing.T) {
	for _, tc := range []struct {
		name      string
		messages  []incoming
		owner     int64
		fragments []int64
		want      string
	}{
		{"photo first", []incoming{consecutivePhoto(1, ""), burstInput(2, "which one?")}, 1, []int64{2}, "which one?"},
		{"photo last", []incoming{burstInput(1, "look"), burstInput(2, "here"), consecutivePhoto(3, "this one")}, 3, []int64{1, 2}, "look\nhere\nthis one"},
		{"photo between", []incoming{burstInput(1, "look"), consecutivePhoto(2, "today"), burstInput(3, "  this one")}, 2, []int64{1, 3}, "look\ntoday\n  this one"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, err := store.Open(t.TempDir())
			requireStoreOK(t, err)
			t.Cleanup(func() { db.Close() })
			var b textBurst
			now := time.Now()
			for _, in := range tc.messages {
				acceptConsecutive(t, db, in)
				if !b.add(in, now) {
					t.Fatal("separated consecutive photo and text")
				}
			}
			_, err = b.take(db)
			requireStoreOK(t, err)
			pending, err := db.PendingAfter(-1, 3, 4)
			requireStoreOK(t, err)
			if len(pending) != 1 || pending[0].ID != tc.owner {
				t.Fatal("recovery did not preserve the photo as the only pending input")
			}
			var recovered burstUpdate
			requireStoreOK(t, json.Unmarshal(pending[0].Raw, &recovered))
			m := recovered.Message
			if recovered.UpdateID != tc.owner || m.MessageID != tc.owner+100 || len(m.Photo) != 1 || m.Photo[0].FileID != "photo" || m.Caption != tc.want || !slices.Equal(recovered.Fragments, tc.fragments) {
				t.Fatalf("lost photo identity, caption order or source references: %s", pending[0].Raw)
			}
			w := testWorker(t, &worker{ctx: t.Context(), b: &Bridge{db: db}, queue: []queued{{id: tc.owner, preparing: true, reply: m, referenceIDs: recovered.Fragments}}})
			w.preparedMedia(mediaResult{id: tc.owner, err: errors.New("download failed"), logger: w.log})
			if len(w.queue) != 1 || w.queue[0].preparing || !strings.HasSuffix(w.queue[0].text, "\n"+tc.want) || queueState(t, w, tc.owner) != "pending" {
				t.Fatal("download failure discarded the owner's text")
			}
		})
	}
}

func TestPhotoBurstBoundaries(t *testing.T) {
	var b textBurst
	now := time.Now()
	if !b.add(burstInput(1, "first"), now) {
		t.Fatal("first input refused")
	}
	defer b.timer.Stop()
	for name, change := range map[string]func(*incoming){
		"album":       func(in *incoming) { in.msg.MediaGroupID = "album" },
		"protected":   func(in *incoming) { in.msg.HasProtectedContent = true },
		"reply":       func(in *incoming) { in.msg.ReplyToMessage = &telegram.Message{MessageID: 4} },
		"command":     func(in *incoming) { in.msg.Caption = "  /skill_use" },
		"recovered":   func(in *incoming) { in.referenceIDs = []int64{3} },
		"other topic": func(in *incoming) { in.msg.MessageThreadID = 8 },
	} {
		in := consecutivePhoto(2, "caption")
		change(&in)
		if b.add(in, now) {
			t.Fatalf("crossed %s boundary", name)
		}
	}
	if !b.add(consecutivePhoto(2, ""), now) || b.add(consecutivePhoto(3, ""), now) || b.add(burstInput(4, "/stop"), now) {
		t.Fatal("a second photo or a command was absorbed")
	}
}

func consecutiveRoot(t *testing.T) (*worker, *fakeHTTP) {
	t.Helper()
	w, f, _ := privateAskTestWorker(t)
	w.b.cfg.PersonalChat = true
	w.b.cfg.AllowedUsers, w.b.cfg.AllowedChats = []int64{7}, []int64{7}
	return w, f
}

func TestPersonalPhotoDuringAnswer(t *testing.T) {
	for _, mode := range []string{"live", "caption queued", "epoch changed"} {
		t.Run(mode, func(t *testing.T) {
			w, f := consecutiveRoot(t)
			f.mu.Lock()
			f.files = map[string][]byte{"photo": testPNG(t)}
			f.mu.Unlock()
			in := consecutivePhoto(101, "new detail")
			in.msg.MessageThreadID = w.key.thread
			acceptConsecutive(t, w.b.db, in)
			w.handle(in)
			switch mode {
			case "caption queued":
				w.handle(topicPersonalInput(t, w, 102, "the one on the left"))
			case "epoch changed":
				w.client.InvalidateCommandCatalog()
			}
			select {
			case result := <-w.mediaResults:
				if result.err != nil || len(result.input.Images) != 1 {
					t.Fatalf("photo preparation: %v", result.err)
				}
				w.preparedMedia(result)
			case <-time.After(5 * time.Second):
				t.Fatal("photo was never prepared")
			}
			if mode != "live" {
				if len(w.steers) != 0 || len(w.queue) == 0 || w.queue[0].id != 101 || queueState(t, w, 101) != "pending" || len(w.queue[0].images) != 1 {
					t.Fatal("photo crossed a task boundary or lost its queue slot")
				}
				if mode == "caption queued" && (len(w.queue) != 2 || w.queue[1].id != 102 || queueState(t, w, 102) != "pending") {
					t.Fatal("caption was sent to the wrong root")
				}
				return
			}
			if len(w.queue) != 0 || queueState(t, w, 101) != "submitted" {
				t.Fatal("live photo did not join the current response")
			}
			nativeUntil(t, w, func() bool { return !w.taskActive() })
			if queueState(t, w, 101) != "done" || !strings.Contains(researchBody(t, w, 100), "new detail") || len(researchReplies(t, w, 101)) != 0 || len(w.b.incomingInUseSnapshot()) != 0 {
				t.Fatal("steered photo should settle once with the original response")
			}
		})
	}
}

func TestPersonalReaderAheadKeepsUnsentText(t *testing.T) {
	w, _ := consecutiveRoot(t)
	// The reader already saw agent_end, but the actor handles input first.
	nativeRPC(t, w, "fixture_finish_root", nil)
	w.handle(topicPersonalInput(t, w, 101, "one more thing"))
	if len(w.deferredSteers) != 1 || queueState(t, w, 101) != "pending" {
		t.Fatal("input crossed the reader's terminal boundary")
	}
	nativeUntil(t, w, func() bool { return !w.taskActive() && queueState(t, w, 101) == "done" })
	if !strings.Contains(researchBody(t, w, 100), "root completed") || researchBody(t, w, 101) != "answer: one more thing" || len(w.queue) != 0 || len(w.deferredSteers) != 0 {
		t.Fatal("late input was dropped, duplicated or attached to the wrong answer")
	}
}
