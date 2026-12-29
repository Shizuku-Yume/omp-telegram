package bridge

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"omp-telegram/internal/store"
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
	for _, text := range []string{"\n /plan on", "\ufeff/stop", "\u200b/review", "\x00/exit", "\ufeff!echo"} {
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
	snapshot := q.Data.(panelQueueSnapshot)
	if snapshot.Active != "wait" || strings.Join(snapshot.Items, ",") != "first,second" {
		t.Fatalf("unexpected queue: %+v", snapshot)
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

func TestPanelQueueMutationsRejectStaleAndPreparedInputs(t *testing.T) {
	w := panelSessionWorker(t)
	for _, value := range []string{"first", "second"} {
		if r := callSessionPanel(t, w, "followup", value); r.Error != "" {
			t.Fatal(r.Error)
		}
	}
	snapshot := func() panelQueueSnapshot { return callSessionPanel(t, w, "queue", "").Data.(panelQueueSnapshot) }
	change := func(s panelQueueSnapshot, action, value string) panelReply {
		raw, err := json.Marshal(map[string]any{"id": s.Pending[0].ID, "revision": s.Revision, "delta": 1, "text": value})
		requireStoreOK(t, err)
		return callSessionPanel(t, w, action, string(raw))
	}
	first, second := w.queue[0].id, w.queue[1].id
	s := snapshot()
	if change(s, "queueEdit", " \ufeff\u200b/stop").Error == "" || w.queue[0].text != "first" {
		t.Fatal("edited pending text became a command")
	}
	if change(s, "queueEdit", "updated").Error != "" || w.queue[0].text != "updated" || w.queue[0].displayText != "updated" {
		t.Fatal("edit did not replace the pending prompt")
	}
	if change(s, "queueCancel", "").Error == "" || len(w.queue) != 2 {
		t.Fatal("stale cancellation removed edited input")
	}
	s = snapshot()
	if change(s, "queueMove", "").Error != "" || w.queue[0].id != second || w.queue[1].id != first {
		t.Fatal("move changed identity or order")
	}
	w.queue[1].text = "prepared private prompt"
	s = snapshot()
	if s.Pending[1].Text != "" || change(s, "queueMove", "").Error == "" || w.queue[0].id != second {
		t.Fatal("move bypassed prepared input")
	}
	if change(s, "queueCancel", "").Error != "" || len(w.queue) != 1 || w.queue[0].id != first || queueState(t, w, second) != "cancelled" {
		t.Fatal("individual cancellation did not preserve other work")
	}
}

func TestPanelSessionJournalAndTopicLabels(t *testing.T) {
	w := panelSessionWorker(t)
	b := w.binding
	raw, err := os.ReadFile(b.Session)
	requireStoreOK(t, err)
	journal := `{"type":"title","title":"阅读计划"}` + "\n" + strings.TrimSpace(string(raw)) + "\n" +
		`{"type":"message","message":{"role":"toolResult","content":"` + strings.Repeat("x", 200000) + `"}}` + "\n" +
		`{"type":"message","message":{"role":"user","content":[{"type":"text","text":"[Telegram reply context - quoted content]\nprivate\n[/Telegram reply context]\n\n[Current user message]\n今天读什么"}]}}` + "\n" +
		`{"type":"message","message":{"role":"assistant","content":"private"}}` + "\n" +
		`{"type":"compaction","timestamp":"2026-05-14T09:00:00Z","method":"handoff","tokensBefore":12400,"summary":"private"}` + "\n"
	requireStoreOK(t, os.WriteFile(b.Session, []byte(journal), 0600))
	if r := callSessionPanel(t, w, "sessionRename", `{"id":"`+b.SessionID+`","alias":"我的读书会"}`); r.Error != "" {
		t.Fatal(r.Error)
	}
	if r := callSessionPanel(t, w, "sessionFavorite", `{"id":"`+b.SessionID+`","favorite":true}`); r.Error != "" {
		t.Fatal(r.Error)
	}
	entry := callSessionPanel(t, w, "sessions", "").Data.([]panelSessionEntry)[0]
	if entry.Title != "阅读计划" || entry.Name != "我的读书会" || !entry.Favorite || entry.Preview != "今天读什么" || entry.LastActive <= 0 || w.panelSessionLabel() != entry.Name {
		t.Fatal("wrong native metadata or alias")
	}
	labels, err := w.b.db.PanelSessionLabels(w.ctx, b.Bot, b.Chat, b.Thread+1)
	requireStoreOK(t, err)
	if len(labels) != 0 {
		t.Fatal("labels crossed topic boundary")
	}
	view := callSessionPanel(t, w, "context", "").Data.(map[string]any)
	history := view["history"].(panelContextJournal)
	encoded, err := json.Marshal(view)
	requireStoreOK(t, err)
	if len(history.Events) != 1 || !history.Events[0].Handoff || history.Events[0].TokensBefore != 12400 || strings.Contains(string(encoded), "private") {
		t.Fatal("journal leaked content or lost handoff record")
	}
	for _, input := range []string{"Authorization: Bearer example", "请读/home/user/private", "Telegram attachment:\nfile", "<system-reminder>private"} {
		if panelSafePreview(input) != "" {
			t.Fatal("unsafe preview")
		}
	}
}

func TestPanelInheritCommitsWithoutChatReceipt(t *testing.T) {
	w, _, _ := migrationWorkflowWorker(t, "success")
	source := w.binding
	if r := callSessionPanel(t, w, "inherit", ""); r.Error != "" {
		t.Fatal(r.Error)
	}
	id := w.migrationRun.inboxID
	for _, stage := range []string{"prepare", "handoff", "candidate", "verify"} {
		migrationWorkflowStep(t, w, stage)
	}
	if w.migrationLocked() || w.binding.Generation != source.Generation+1 || w.binding.SessionID == source.SessionID {
		t.Fatal("verified handoff did not replace the binding")
	}
	migrationWorkflowInbox(t, w, id, store.InboxDone)
	list := callSessionPanel(t, w, "sessions", "").Data.([]panelSessionEntry)
	if len(list) < 2 || list[0].Preview != "" || list[1].ID != source.SessionID {
		t.Fatal("migration exposed the synthetic summary or lost the original session")
	}
	var count int
	requireStoreOK(t, w.b.db.DB.QueryRow("SELECT count(*) FROM outbox WHERE inbox_id=?", id).Scan(&count))
	if count != 0 {
		t.Fatal("panel migration delivered an extra chat receipt")
	}
}

func TestPanelRecoveryOnlyRestoresVerifiedOriginal(t *testing.T) {
	w, _, trace := migrationWorkflowWorker(t, "held")
	source, m := migrationWorkflowToVerify(t, w)
	waitFixtureRPCTrace(t, trace, "migration_waiting", m.CandidateID)
	if r := callSessionPanel(t, w, "recoverOld", m.ID); r.Error == "" {
		t.Fatal("recovery overtook live migration")
	}
	acceptWorkerInput(t, w, 101, "/stop")
	if r := callSessionPanel(t, w, "recoverOld", m.CandidateID); r.Error == "" || w.migrationRun != nil {
		t.Fatal("recovery accepted a candidate instead of journal identity")
	}
	if r := callSessionPanel(t, w, "recoverOld", m.ID); r.Error != "" {
		t.Fatal(r.Error)
	}
	migrationWorkflowStep(t, w, "recover-start")
	migrationWorkflowStep(t, w, "recover-verify")
	if w.migrationLocked() || w.binding.Session != source.Session || w.binding.Generation != source.Generation+1 || len(w.b.slots) != 1 || migrationWorkflowTraceCount(trace, "new_session") != 1 {
		t.Fatal("recovery recreated or replaced original session")
	}
	var count int
	requireStoreOK(t, w.b.db.DB.QueryRow("SELECT count(*) FROM outbox WHERE inbox_id=?", m.InboxID).Scan(&count))
	if count != 0 {
		t.Fatal("panel recovery delivered a chat receipt")
	}
}

func TestPanelHandoffReceiptIsNotSentToChat(t *testing.T) {
	w := panelSessionWorker(t)
	if r := callSessionPanel(t, w, "handoff", ""); r.Error != "" {
		t.Fatal(r.Error)
	}
	nativeUntil(t, w, func() bool { return !w.sessionOperationActive() })
	if w.panelContext.pending || !strings.Contains(w.panelContext.message, "已完成") {
		t.Fatal("missing completion receipt")
	}
	requireNoPanelOutput(t, w)
}
