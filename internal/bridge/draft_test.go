package bridge

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"omp-telegram/internal/telegram"
)

func waitDraft(t *testing.T, w *worker) previewResult {
	t.Helper()
	select {
	case result := <-w.previewResult:
		requireStoreOK(t, result.err)
		if result.draftID == 0 || result.created {
			t.Fatal("expected a temporary preview, not an outbox message")
		}
		w.previewFinished(result)
		return result
	case <-time.After(4 * time.Second):
		t.Fatal("missing draft update")
		return previewResult{}
	}
}

func TestPersonalDraftStopDoesNotCancelFollowup(t *testing.T) {
	w, _, _ := setupWorkspaceWorker(t)
	w.key = target{chat: 7, thread: 12}
	w.b.cfg.PersonalChat = true
	w.b.cfg.AllowedUsers, w.b.cfg.AllowedChats = []int64{7}, []int64{7}
	w.b.cfg.ProgressMode = "summary"
	w.b.cfg.QueueCapacity = 4
	w.previewResult = make(chan previewResult, 1)
	w.handle(topicPersonalInput(t, w, 1, "wait"))
	w.dispatch()
	nativeUntil(t, w, func() bool { return w.active == 1 && w.pendingSubmission == nil })
	if w.binding.Thread != 12 || w.binding.Chat != 7 || w.binding.Session == "" {
		t.Fatal("first prompt did not create a private topic session")
	}
	w.handle(topicPersonalInput(t, w, 2, "/followup queued"))
	now := time.Now()
	w.progress.StartedAt = now.Add(-time.Millisecond)
	w.flushDraft(now)
	if w.draft.id != 0 {
		t.Fatal("brief casual chat created an immediate preview")
	}
	w.flushDraft(now.Add(5 * time.Second))
	first := waitDraft(t, w)
	w.event([]byte(`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"current output"}}`))
	w.flushDraft(now.Add(8 * time.Second))
	second := waitDraft(t, w)
	if second.draftID != first.draftID || !strings.Contains(second.text, "current output") {
		t.Fatal("stream replaced instead of updating current draft")
	}
	w.flushDraft(now.Add(31 * time.Second))
	keep := waitDraft(t, w)
	if keep.draftID != first.draftID {
		t.Fatal("lost stop scope at draft refresh")
	}
	stop := func(updateID, thread, draft int64) {
		u := telegram.Update{UpdateID: updateID, Stopped: &telegram.MessageGenerationStopped{Chat: telegram.Chat{Type: "private", ID: 7}, MessageThreadID: thread, DraftID: draft}}
		raw, err := json.Marshal(u)
		requireStoreOK(t, err)
		requireStoreOK(t, w.b.db.Accept(updateID, raw))
		m := w.b.authorizedTarget(u)
		if m == nil {
			t.Fatal("owner not recognized")
		}
		w.handle(incoming{id: updateID, msg: m, stopDraft: draft})
	}
	stop(3, 14, first.draftID)
	stop(4, 12, first.draftID+1)
	if queueState(t, w, 3) != "ignored" || queueState(t, w, 4) != "ignored" || w.active != 1 {
		t.Fatal("stale or cross-topic Stop escaped its draft")
	}
	stop(5, 12, first.draftID)
	// Process the native empty end before its queued abort ACK. This ordering
	// must not commit the unconfirmed fragment as a successful answer.
	abort := waitOperation(t, w)
	if abort.kind != "abort" || abort.err != nil {
		t.Fatalf("expected abort, got %s: %v", abort.kind, abort.err)
	}
	for w.taskActive() {
		select {
		case raw := <-w.client.Events():
			w.ingestEvent(raw)
		case <-time.After(5 * time.Second):
			t.Fatal("native stop did not publish a terminal event")
		}
	}
	w.operationReturned(abort)
	w.dispatch()
	nativeUntil(t, w, func() bool { return queueState(t, w, 2) == "done" })
	if queueState(t, w, 1) != "cancelled" || queueState(t, w, 5) != "done" || replyBody(t, w, 2, 0) != "answer: queued" {
		t.Fatalf("root=%s stop=%s next=%q", queueState(t, w, 1), queueState(t, w, 5), replyBody(t, w, 2, 0))
	}
}

func TestPersonalDraftRejectsForeignUpdates(t *testing.T) {
	w := personalTask(t)
	for _, chat := range []telegram.Chat{{ID: 7, Type: "group"}, {ID: 8, Type: "private"}, {ID: -7, Type: "supergroup"}} {
		if w.b.authorizedTarget(telegram.Update{Stopped: &telegram.MessageGenerationStopped{Chat: chat, DraftID: 9}}) != nil {
			t.Fatalf("accepted stop for foreign chat: %v", chat)
		}
	}
}

func TestPersonalChatGreetingWithPanel(t *testing.T) {
	w, f, _ := setupWorkspaceWorker(t)
	w.key = target{chat: 7}
	w.b.cfg.PersonalChat = true
	w.b.cfg.AllowedUsers, w.b.cfg.AllowedChats = []int64{7}, []int64{7}
	w.b.cfg.PanelURL = "https://example.org/panel/"
	w.b.cfg.ProgressMode, w.b.cfg.ShowThinking = "summary", true
	w.b.cfg.StatusBar.Intermediate = w.b.cfg.StatusBar.Fields("final")
	in := topicPersonalInput(t, w, 1, "睦睦 醒醒")
	q := queued{id: in.id, user: 7, kind: queuedPrompt, replyTo: in.msg.MessageID, text: in.msg.Text}
	if !w.submit(q) {
		t.Fatal("could not submit greeting")
	}
	w.beginRootSubmission(q)
	w.progress.StartedAt = time.Now().Add(-13 * time.Second)
	w.progress.Trace.publicSummary = "public summary"
	const body = "醒啦醒啦! 主人, 我在呢."
	stoppedAssistantMessage(t, w, body)
	deliverReplies(t, w)
	w.event([]byte(`{"type":"agent_end"}`))
	deliverReplies(t, w)
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.messages) != 1 || f.messages[0]["text"] != body || f.messages[0]["reply_parameters"] != nil || f.messages[0]["reply_markup"] != nil || f.messages[0]["rich_message"] != nil {
		t.Fatalf("expected only the greeting, with no follow-up edit: %+v", f.messages)
	}
}

func TestPersonalTraceDeliveredWithAnswer(t *testing.T) {
	w, f, _ := setupWorkspaceWorker(t)
	w.key = target{chat: 7, thread: 21}
	w.b.cfg.PersonalChat = true
	w.b.cfg.AllowedUsers, w.b.cfg.AllowedChats = []int64{7}, []int64{7}
	w.b.cfg.ProgressMode = "summary"
	w.b.cfg.QueueCapacity = 4
	w.handle(topicPersonalInput(t, w, 1, "wait"))
	w.dispatch()
	nativeUntil(t, w, func() bool { return w.active == 1 && w.pendingSubmission == nil })
	w.event([]byte(`{"type":"tool_execution_start","toolCallId":"tool1","toolName":"bash","args":{"i":"Inspect assignments","command":"private-command"}}`))
	w.event([]byte(`{"type":"tool_execution_end","toolCallId":"tool1","toolName":"bash","result":{"content":[{"type":"text","text":"private-output"}],"details":{"delegations":[{"id":"Worker A","status":"review"}]}}}`))
	assistantMessage(t, w, "## Report\nEverything is ready.")
	w.event([]byte(`{"type":"agent_end"}`))
	nativeUntil(t, w, func() bool { return queueState(t, w, 1) == "done" })
	deliverReplies(t, w)
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.messages) != 1 {
		t.Fatalf("expected a single delivered answer, got %d", len(f.messages))
	}
	rich, _ := f.messages[0]["rich_message"].(map[string]any)
	html, _ := rich["html"].(string)
	if sentReplyTarget(f.messages[0]) != nil || !strings.HasPrefix(html, "<h2>Report</h2><p>Everything is ready.</p><details>") {
		t.Fatalf("expected unquoted answer before task details: %v", f.messages[0])
	}
	for _, s := range []string{"<details><summary>", "Inspect assignments", "Worker A", "Awaiting review", "</details>"} {
		if !strings.Contains(html, s) || strings.Contains(html, "private-") {
			t.Fatalf("missing %q or private output exposed: %s", s, html)
		}
	}
}

func TestPersonalRichReplyDoesNotRepeatTranscript(t *testing.T) {
	m := &telegram.Message{From: &telegram.User{IsBot: true}, RichMessage: json.RawMessage(`{"blocks":[{"type":"details","summary":"operations","blocks":[{"type":"paragraph","text":"process"}]},{"type":"paragraph","text":["done ",{"type":"bold","text":"today"}]},{"type":"table","rows":[{"cells":[{"text":"file"},{"text":"result"}]}]}]}`)}
	normalizeRichInput(m, true)
	if m.Text != "done today\nfile | result" || m.RichMessage != nil {
		t.Fatalf("wrong quote context %q", m.Text)
	}
}
