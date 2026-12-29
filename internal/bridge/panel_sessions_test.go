package bridge

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func callSessionPanel(t *testing.T, w *worker, action, value string) panelReply {
	t.Helper()
	p := &panelCall{Action: action, Value: value, Thread: w.key.thread, Generation: w.conversationGeneration(), ctx: w.ctx, reply: make(chan panelReply, 1)}
	w.panelCall = p
	w.panelSession(p)
	w.panelCall = nil
	select {
	case r := <-p.reply:
		return r
	case <-time.After(5 * time.Second):
		t.Fatal("panel request did not finish")
		return panelReply{}
	}
}

func panelSessionWorker(t *testing.T) *worker {
	t.Helper()
	t.Setenv("OMP_TELEGRAM_FIXTURE_SESSION_ROOT", t.TempDir())
	w, _, _ := setupWorkspaceWorker(t)
	w.key = target{chat: 7, thread: 11}
	w.b.cfg.PersonalChat = true
	w.b.cfg.PanelURL = "https://example.org/panel/"
	w.b.cfg.AllowedUsers, w.b.cfg.AllowedChats = []int64{7}, []int64{7}
	w.b.cfg.QueueCapacity = 2
	if result := callSessionPanel(t, w, "new", ""); result.Error != "" {
		t.Fatal(result.Error)
	}
	nativeUntil(t, w, func() bool { return w.nativeCatalog.cancel == nil })
	return w
}

func requireNoPanelOutput(t *testing.T, w *worker) {
	t.Helper()
	if pending, err := w.b.db.HasPendingOutputs(w.key.chat, w.key.thread); err != nil || pending {
		t.Fatalf("panel action generated a chat receipt: pending=%t err=%v", pending, err)
	}
}

func TestPanelHistoryIsTopicScopedAndRevalidated(t *testing.T) {
	w := panelSessionWorker(t)
	first := w.binding
	w.b.cfg.WorkspaceRoot = t.TempDir()
	if r := callSessionPanel(t, w, "new", ""); r.Error != "" {
		t.Fatal(r.Error)
	}
	nativeUntil(t, w, func() bool { return w.nativeCatalog.cancel == nil })
	second := w.binding
	if first.Workspace != second.Workspace || first.SessionID == second.SessionID {
		t.Fatal("new failed to keep the companion workspace or change session")
	}
	foreign := first
	foreign.Thread++
	foreign.SessionID = "aaaa1111bbbb2222"
	foreign.Session = filepath.Join(filepath.Dir(first.Session), foreign.SessionID+".jsonl")
	writeFixtureSessionFile(t, foreign.SessionID, first.Workspace)
	requireStoreOK(t, w.b.db.Save(foreign))
	requireStoreOK(t, w.b.db.Save(foreign))
	r := callSessionPanel(t, w, "sessions", "")
	list, ok := r.Data.([]panelSessionEntry)
	if !ok || len(list) != 2 || !list[0].Current || list[0].ID != second.SessionID || list[1].Current || list[1].ID != first.SessionID {
		t.Fatalf("private session list: %+v", r)
	}
	encoded, err := json.Marshal(list)
	if err != nil || strings.Contains(string(encoded), first.Workspace) || strings.Contains(string(encoded), filepath.Dir(first.Session)) {
		t.Fatal("session metadata exposed local paths")
	}
	for _, invalid := range []string{first.Session, first.SessionID[:8], foreign.SessionID} {
		if r := callSessionPanel(t, w, "resume", invalid); r.Error == "" || w.binding != second {
			t.Fatal("an unlisted identity replaced the current session")
		}
	}
	if r := callSessionPanel(t, w, "resume", first.SessionID); r.Error != "" || w.binding.Session != first.Session || w.binding.Generation <= second.Generation {
		t.Fatalf("resume did not select saved session: %+v", r)
	}
	nativeUntil(t, w, func() bool { return w.nativeCatalog.cancel == nil })
	if err := os.Remove(second.Session); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(first.Session, second.Session); err != nil {
		t.Fatal(err)
	}
	if r := callSessionPanel(t, w, "resume", second.SessionID); r.Error == "" || w.binding.Session != first.Session {
		t.Fatal("resume trusted stale history after the file changed")
	}
	requireNoPanelOutput(t, w)
}

func TestPanelFollowupsStayFIFOAndStopSilently(t *testing.T) {
	w := panelSessionWorker(t)
	for _, text := range []string{"\n /plan on", "\ufeff/stop", "\u200b/review", "\x00/exit"} {
		if r := callSessionPanel(t, w, "followup", text); r.Error == "" {
			t.Fatal("panel accepted disguised command")
		}
	}
	if r := callSessionPanel(t, w, "followup", "wait"); r.Error != "" {
		t.Fatal(r.Error)
	}
	active := w.queue[0].id
	w.dispatch()
	nativeUntil(t, w, func() bool { return w.active == active && w.pendingSubmission == nil })
	for _, text := range []string{"first", "second"} {
		if r := callSessionPanel(t, w, "followup", text); r.Error != "" {
			t.Fatal(r.Error)
		}
	}
	if r := callSessionPanel(t, w, "followup", "overflow"); r.Error == "" {
		t.Fatal("exceeded pending input capacity")
	}
	if r := callSessionPanel(t, w, "new", ""); r.Error == "" || w.active != active || len(w.queue) != 2 || len(w.steers) != 0 {
		t.Fatal("busy session was replaced or queued follow-up became steering")
	}
	q := callSessionPanel(t, w, "queue", "")
	encoded, err := json.Marshal(q.Data)
	if err != nil || string(encoded) != `{"active":"wait","items":["first","second"]}` {
		t.Fatalf("unexpected queue: %s, %v", encoded, err)
	}
	ids := []int64{active, w.queue[0].id, w.queue[1].id}
	if r := callSessionPanel(t, w, "stop", ""); r.Error != "" {
		t.Fatal(r.Error)
	}
	nativeUntil(t, w, func() bool { return !w.taskActive() && !w.controlInProgress() })
	if len(w.queue) != 0 || w.panelStop {
		t.Fatal("stop left pending work or silenced subsequent activity")
	}
	for _, id := range ids {
		if state := queueState(t, w, id); state != "cancelled" {
			t.Fatalf("task %d ended as %s", id, state)
		}
	}
	requireNoPanelOutput(t, w)
}
