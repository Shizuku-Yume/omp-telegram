package store

import (
	"errors"
	"testing"
)

func TestPanelPromptIsolationAndRestart(t *testing.T) {
	dir := t.TempDir()
	s := openTestStore(t, dir)
	b := Binding{Bot: 99, Chat: 7, Thread: 11, Generation: 3, Session: "/sessions/abcdef12.jsonl", SessionID: "abcdef12", Workspace: "/project", Running: true}
	requireStoreOK(t, s.Save(b))
	requireStoreOK(t, s.Accept(81, []byte(`{}`)))
	stale := b
	stale.Generation--
	if _, err := s.ReservePanelPrompt(t.Context(), stale); !errors.Is(err, ErrStaleBinding) {
		t.Fatalf("accepted stale panel generation: %v", err)
	}
	pending, err := s.ReservePanelPrompt(t.Context(), b)
	requireStoreOK(t, err)
	active, err := s.ReservePanelPrompt(t.Context(), b)
	requireStoreOK(t, err)
	if pending >= 0 || active >= 0 || active == pending {
		t.Fatal("panel tasks did not get independent non-Telegram identities")
	}
	if err := s.Accept(active, []byte(`{}`)); err == nil {
		t.Fatal("polling was allowed to claim a panel task")
	}
	if offset, err := s.Offset(); err != nil || offset != 82 {
		t.Fatalf("panel reservation changed polling offset: %d, %v", offset, err)
	}
	page, err := s.PendingAfter(-100, 82, 10)
	requireStoreOK(t, err)
	if len(page) != 1 || page[0].ID != 81 {
		t.Fatalf("panel input entered polling: %+v", page)
	}
	requireStoreOK(t, s.Submit(active, 0))
	s.Close()
	s = openTestStore(t, dir)
	for id, expected := range map[int64]string{pending: "cancelled", active: "uncertain", 81: "pending"} {
		var state string
		requireStoreOK(t, s.DB.QueryRow("SELECT state FROM inbox WHERE id=?", id).Scan(&state))
		if state != expected {
			t.Fatalf("input %d recovered as %s", id, state)
		}
	}
	current, err := s.Binding(b.Bot, b.Chat, b.Thread)
	requireStoreOK(t, err)
	if !current.Interrupted {
		t.Fatal("lost the submitted panel task's interruption notice")
	}
	_, err = s.DB.Exec("DELETE FROM inbox WHERE id<0")
	requireStoreOK(t, err)
	id, err := s.ReservePanelPrompt(t.Context(), b)
	requireStoreOK(t, err)
	if id == pending || id == active {
		t.Fatal("cleanup allowed an old task identity to be reused")
	}
	requireStoreOK(t, s.Submit(id, 0))
	requireStoreOK(t, s.SetProgressMessage(id, b.Chat, 44))
	requireStoreOK(t, s.CompleteInboxWithReplies(t.Context(), id, b.Chat, b.Thread, []string{"answer"}))
	out, err := s.NextOutput()
	requireStoreOK(t, err)
	if out.InboxID != id || out.Text != "answer" || out.Chat != b.Chat || out.Thread != b.Thread {
		t.Fatalf("misrouted panel task reply: %+v", out)
	}
}
