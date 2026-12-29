package bridge

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"omp-telegram/internal/store"
)

func timelineWorker(t *testing.T) *worker {
	t.Helper()
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	w := testWorker(t, &worker{b: &Bridge{db: db}, key: target{chat: 7, thread: 10}, ctx: context.Background(),
		binding:   store.Binding{Bot: 1, Chat: 7, Thread: 10, Session: "/private/session.jsonl", SessionID: "abcde12345678900", Generation: 3},
		taskState: taskState{active: 11, busy: true}, progress: progressState{StartedAt: time.Now().Add(-time.Second)}})
	t.Cleanup(func() { w.background.Wait(); db.Close() })
	w.b.cfg.PersonalChat = true
	w.b.cfg.PanelURL = "https://example.org/panel/"
	w.b.cfg.AllowedUsers, w.b.cfg.AllowedChats = []int64{7}, []int64{7}
	w.b.display.Store(&panelDisplay{Thinking: true, Todo: true})
	return w
}

func readTimeline(t *testing.T, w *worker, value string) timelinePage {
	t.Helper()
	ctx, cancel := context.WithTimeout(w.ctx, 5*time.Second)
	defer cancel()
	p := &panelCall{Action: "timeline", Value: value, Generation: w.binding.Generation, ctx: ctx, reply: make(chan panelReply, 1)}
	w.panelTimeline(p)
	select {
	case result := <-p.reply:
		page, ok := result.Data.(timelinePage)
		if !ok || page.Incomplete {
			t.Fatalf("timeline unavailable: %s", result.Error)
		}
		return page
	case <-ctx.Done():
		t.Fatal(ctx.Err())
		return timelinePage{}
	}
}

func TestPanelTimelinePrivacyAndDurableSessionScope(t *testing.T) {
	w := timelineWorker(t)
	for i := range 12 {
		name := "bash"
		if i == 0 {
			name = "task"
		}
		id := "private-call-" + strconv.Itoa(i)
		w.traceEvent(rpcEvent{Type: "tool_execution_start", ToolName: name, ToolCallID: id}, []byte(`{"args":{"i":"private intent","command":"private command"}}`))
		w.traceEvent(rpcEvent{Type: "tool_execution_end", ToolName: name, ToolCallID: id, IsError: i == 1}, []byte(`{"result":{"details":{"results":[{"id":"WorkerA","exitCode":0,"durationMs":10,"task":"private assignment"}],"delegations":[{"id":"Dot1","status":"review"}]},"content":"private output"}}`))
	}
	w.traceEvent(rpcEvent{Type: "subagent_lifecycle"}, []byte(`{"payload":{"parentToolCallId":"private-call-0","id":"WorkerA","status":"running"}}`))
	w.traceAssistant(message{Role: "assistant", Content: json.RawMessage(`[{"type":"thinking","summary":true,"thinking":"公开摘要"},{"type":"thinking","thinking":"private reasoning"},{"type":"text","text":"private transcript"}]`)})
	w.traceAssistant(message{Role: "assistant", Content: json.RawMessage(`[{"type":"thinking","titles":true,"thinking":"/private/path"}]`)})
	w.updateTodoProgress("todo_updated", []byte(`{"phases":[{"tasks":[{"status":"completed","content":"private task"},{"status":"pending","content":"private 2"}]}]}`))
	if live := w.panelLive(); live["done"] != 1 || live["total"] != 2 || live["elapsed"].(int64) < 1 {
		t.Fatal("home lost measured progress")
	}
	if page := readTimeline(t, w, "live"); page.Live == nil || page.Live.Tools != 12 || len(page.History) != 0 {
		t.Fatal("live and history mixed")
	}
	w.updateTodoProgress("todo_auto_clear", nil)
	w.logTaskComplete(w.active, "done")
	w.active = 0
	w.progress = progressState{}
	page := readTimeline(t, w, "")
	if page.Live != nil || len(page.History) != 1 || page.History[0].Failed != 1 || page.History[0].Status != "done" {
		t.Fatal("incorrect completed turn")
	}
	seen := map[string]int{}
	for _, e := range page.History[0].Events {
		seen[e.Kind]++
		if e.Kind == "child" && (e.Status != "completed" || e.Duration != 10) {
			t.Fatal("late progress reopened a child")
		}
	}
	if seen["tool"] != 12 || seen["child"] != 1 || seen["dot"] != 1 || seen["todo"] != 1 || seen["thinking"] != 1 {
		t.Fatalf("missing or duplicated events: %v", seen)
	}
	rows, err := w.b.db.Timeline(w.ctx, w.binding, 0, 1)
	if err != nil || len(rows) != 1 || strings.Contains(string(rows[0].Entry), "private") || !strings.Contains(string(rows[0].Entry), "公开摘要") {
		t.Fatal("unsafe or incomplete persisted projection")
	}
	w.b.display.Store(&panelDisplay{})
	data, err := json.Marshal(readTimeline(t, w, ""))
	if err != nil || strings.Contains(string(data), "公开摘要") || strings.Contains(string(data), "todo") {
		t.Fatal("history ignored current display settings")
	}
	w.binding.Session = "/other/session.jsonl"
	if len(readTimeline(t, w, "").History) != 0 {
		t.Fatal("leaked a different session's history")
	}
	w.binding.Session = "/private/session.jsonl"
	w.binding.Thread++
	if len(readTimeline(t, w, "").History) != 0 {
		t.Fatal("leaked a different topic's history")
	}
}

func TestPanelTimelineCompactionAndStableCursor(t *testing.T) {
	w := timelineWorker(t)
	w.timelineCompactEvent("auto_compaction_start", nil)
	w.timelineCompactEvent("auto_compaction_end", []byte(`{"result":{"tokensBefore":23456,"summary":"private context"}}`))
	w.logTaskComplete(w.active, "cancelled")
	w.active = 0
	for range timelinePageSize {
		w.beginTimelineCompact()
		w.endTimelineCompact(nil, false)
	}
	first := readTimeline(t, w, "")
	if first.Next == "" || first.History[0].Events[0].Status != "completed" {
		t.Fatal("manual compactions not recorded")
	}
	w.beginTimelineCompact()
	w.endTimelineCompact(nil, true)
	older := readTimeline(t, w, first.Next)
	if len(older.History) != 1 || older.History[0].Status != "cancelled" || len(older.History[0].Events) != 1 || older.History[0].Events[0].Before != 23456 {
		t.Fatal("page drift or lost automatic compaction")
	}
}

func TestPanelTimelineRetentionAndDisabledCollection(t *testing.T) {
	w := timelineWorker(t)
	w.b.display.Store(&panelDisplay{})
	w.traceAssistant(message{Role: "assistant", Content: json.RawMessage(`[{"type":"thinking","summary":true,"thinking":"disabled"}]`)})
	w.updateTodoProgress("todo_updated", []byte(`{"phases":[{"tasks":[{"status":"pending","content":"disabled"}]}]}`))
	w.b.display.Store(&panelDisplay{Thinking: true, Todo: true})
	if len(readTimeline(t, w, "live").Live.Events) != 0 {
		t.Fatal("collected hidden events")
	}
	for i := range timelineEventLimit + 5 {
		w.timelineLog().add(timelineEvent{Kind: "tool", Name: strconv.Itoa(i)})
	}
	live := readTimeline(t, w, "live").Live
	if len(live.Events) != timelineEventLimit || live.Omitted != 5 || live.Events[0].Name != "5" || live.Events[len(live.Events)-1].Name != strconv.Itoa(timelineEventLimit+4) {
		t.Fatal("bounded timeline lost event order")
	}
}
