package bridge

import (
	"context"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"omp-telegram/internal/store"
)

func TestPersonalBubblesPreserveStructure(t *testing.T) {
	for _, text := range []string{
		"One line.\nA wrapped line.",
		"Example:\n\n```go\nfirst\n\nsecond\n```",
		"Steps:\n\n1. First\n2. Second\n\nDone.",
		"Items:\n\n- First\n\n- Second",
		"# Title\n\nBody",
		"Intro\n\n> A quote\n\nAnswer",
		"Table\n\nA | B\n---|---\n1 | 2",
		"Intro\n\n" + strings.Repeat("word ", 300),
	} {
		if got := personalBubbles([]string{text}); len(got) != 1 || got[0] != text {
			t.Errorf("unexpected split: %q", got)
		}
	}
}

func TestPersonalBubblesQuoteOnlyFirstOutboxRow(t *testing.T) {
	w, _, _ := setupWorkspaceWorker(t)
	w.key = target{chat: 7}
	w.b.cfg.AllowedUsers = []int64{7}
	w.b.cfg.AllowedChats = []int64{7}
	w.active, w.owner = 10, 7
	requireStoreOK(t, w.b.db.Accept(w.active, []byte(`{}`)))
	requireStoreOK(t, w.b.db.Submit(w.active, 42))
	text := "早安.\n\nHow was your day?\n\nMine was quiet.\n\nSee you\n\nsoon."
	if got, truncated := w.boundedAssistantRepliesWithHeader(text, ""); truncated || !slices.Equal(got, []string{text}) {
		t.Fatalf("default mode changed: %q", got)
	}
	w.b.cfg.PersonalChat = true
	if !w.queueAssistantTextWithHeader(text, false, "Status") {
		t.Fatal("could not queue assistant reply")
	}
	want := []string{"早安.", "How was your day?", "Mine was quiet.", "See you\n\nsoon."}
	for i, part := range want {
		o, err := w.b.db.ClaimNextOutput(w.ctx, time.Now().Unix())
		requireStoreOK(t, err)
		if o.Text != part || !o.AssistantBody || o.HeaderEditable != (i == 0) {
			t.Fatalf("part %d: %+v", i, o)
		}
		if i == 0 && (o.ReplyTo != 42 || o.Header != "Status") || i > 0 && (o.ReplyTo != 0 || o.Header != "") {
			t.Fatalf("quote/header on part %d: %+v", i, o)
		}
		requireStoreOK(t, w.b.db.MarkOutputDelivered(o.ID, int64(i+1), o.Header, o.FinalActions))
	}
}

func TestPersonalPacingIsLocalAndCancellable(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var pace personalDeliveryPace
		o := store.Output{Chat: 7, InboxID: 42}
		pace.sent(o)
		start := time.Now()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan bool, 1)
		go func() { done <- pace.wait(ctx, o) }()
		synctest.Wait()
		for _, other := range []store.Output{{Chat: 8, InboxID: 42}, {Chat: 7, Thread: 11, InboxID: 42}, {Chat: 7, InboxID: 43}, {Chat: 7, InboxID: 42, HeaderEditable: true}} {
			if !pace.wait(t.Context(), other) || time.Since(start) != 0 {
				t.Fatal("unrelated message was delayed")
			}
		}
		cancel()
		if <-done || time.Since(start) != 0 {
			t.Fatal("cancelled bubble was not released immediately")
		}
		pace.sent(store.Output{Chat: 7, Thread: 11, InboxID: 43})
		if !pace.wait(t.Context(), o) || time.Since(start) != personalBubbleInterval {
			t.Fatal("next bubble bypassed the send interval")
		}
	})
}
