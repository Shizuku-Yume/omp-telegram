package bridge

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestPersonalDraftChecklistReceipt(t *testing.T) {
	w := timelineWorker(t)
	w.b.display.Store(&panelDisplay{Progress: true, Details: true, Todo: true})
	now := time.Unix(1000, 0)
	w.progress.StartedAt = now.Add(-67 * time.Second)
	w.updateTodoProgress("todo_updated", []byte(`{"phases":[{"tasks":[{"status":"completed","content":"collect examples"},{"status":"in_progress","content":"review cases"}]}]}`))
	phase, details := w.traceText(now, false)
	if !strings.Contains(phase, "TODO 1/2") || !strings.Contains(phase, "1m5s") || !strings.Contains(details, "▶ review cases") {
		t.Fatalf("live checklist lost current work: %q / %q", phase, details)
	}
	w.updateTodoProgress("message_end", []byte(`{"role":"toolResult","toolName":"todo","details":{"phases":[{"tasks":[{"status":"completed","content":"collect examples"},{"status":"abandoned","content":"review cases"}]}]}}`))
	w.updateTodoProgress("todo_auto_clear", nil)
	if phase, _ := w.traceText(now, false); strings.Contains(phase, "TODO") {
		t.Fatal("cleared checklist still live")
	}
	got := w.traceHeaderAt("", true, now)
	for _, want := range []string{"TODO 1/2", "1 abandoned", "1m7s", "× review cases"} {
		if !strings.Contains(got, want) {
			t.Fatalf("incorrect receipt after clear: %q", got)
		}
	}
	w.b.display.Store(&panelDisplay{Details: true})
	if got := w.traceHeaderAt("", true, now); strings.Contains(got, "review cases") || strings.Contains(got, "TODO") {
		t.Fatalf("hidden checklist visible in receipt: %q", got)
	}
}

func TestPersonalDraftAsyncAggregateAfterParentEviction(t *testing.T) {
	w := &worker{b: &Bridge{}}
	sendTraceEvent(t, w, `{"type":"tool_execution_start","toolCallId":"p","toolName":"task"}`)
	sendTraceEvent(t, w, `{"type":"tool_execution_end","toolCallId":"p","toolName":"task","result":{"details":{"results":[{"id":"first","exitCode":0},{"id":"second","exitCode":1}]}}}`)
	for i := range 10 {
		id := fmt.Sprint(i)
		w.traceEvent(rpcEvent{Type: "tool_execution_start", ToolCallID: id, ToolName: "read"}, nil)
		w.traceEvent(rpcEvent{Type: "tool_execution_end", ToolCallID: id, ToolName: "read"}, nil)
		sendTraceEvent(t, w, fmt.Sprintf(`{"type":"subagent_lifecycle","payload":{"parentToolCallId":"p","id":"agent%d","status":"completed"}}`, i))
	}
	sendTraceEvent(t, w, `{"type":"subagent_lifecycle","payload":{"parentToolCallId":"p","id":"second","status":"running"}}`)
	sendTraceEvent(t, w, `{"type":"subagent_lifecycle","payload":{"parentToolCallId":"9","id":"stranger","status":"completed"}}`)
	sendTraceEvent(t, w, `{"type":"subagent_progress","payload":{"parentToolCallId":"p","progress":{"id":"last","status":"running","currentToolIntent":"Checking examples"}}}`)
	got := w.traceHeader("", false)
	if !strings.Contains(got, "Subtasks 11/13 completed, 1 failed") || !strings.Contains(got, "last · Running · Checking examples") || strings.Contains(got, "stranger") {
		t.Fatalf("lost or misattributed detached work: %q", got)
	}
}

func TestPersonalDraftSafeLabelsAndWaiting(t *testing.T) {
	w := &worker{b: &Bridge{}, taskState: taskState{active: 1, busy: true}}
	w.b.cfg.ProgressMode = "verbose"
	w.b.cfg.ShowThinking = true
	sendTraceEvent(t, w, `{"type":"tool_execution_start","toolCallId":"a","toolName":"private-extension","args":{"i":"private-intent"}}`)
	sendTraceEvent(t, w, `{"type":"tool_execution_end","toolCallId":"a","toolName":"private-extension"}`)
	sendTraceEvent(t, w, `{"type":"tool_execution_start","toolCallId":"b","toolName":"read","args":{"path":"/private-dir/report.txt:3-7","i":"Read /private-dir/report.txt"}}`)
	sendTraceEvent(t, w, `{"type":"tool_execution_end","toolCallId":"b","toolName":"read"}`)
	sendTraceEvent(t, w, `{"type":"message_update","assistantMessageEvent":{"type":"thinking_delta","contentIndex":0,"delta":"private-delta","partial":{"role":"assistant","content":[{"type":"thinking","summary":true,"thinking":"Checking results"}]}}}`)
	sendTraceEvent(t, w, `{"type":"tool_execution_start","toolCallId":"c","toolName":"wait","args":{"i":"Bearer private-credential","command":"private-command"}}`)
	for _, got := range []string{w.traceHeader("", false), w.personalFallbackProgress(time.Now())} {
		if strings.Contains(got, "private-") || !strings.Contains(got, "Reading report.txt") || !strings.Contains(got, "Checking results") || !strings.Contains(got, "Waiting for results") || strings.Contains(got, "0.0s") {
			t.Fatalf("incorrect safe activity: %q", got)
		}
	}
	w.awaitingContinuation = true
	w.progress.Retrying = true
	w.compacting = true
	if !strings.Contains(w.tracePhase(false), "Compacting") || !strings.Contains(w.timelinePhase(), "上下文") {
		t.Fatal("compaction masked by stale work")
	}
	w.compacting, w.progress.Retrying = false, false
	if w.tracePhase(false) != "Waiting to resume" || !strings.Contains(w.timelinePhase(), "继续") {
		t.Fatal("yielded run displayed as active work")
	}
}

func TestPersonalSocialOnlyHasNoReceipt(t *testing.T) {
	w := &worker{b: &Bridge{}}
	w.traceEvent(rpcEvent{Type: "tool_execution_start", ToolCallID: "r", ToolName: socialTool}, nil)
	w.traceEvent(rpcEvent{Type: "tool_execution_end", ToolCallID: "r", ToolName: socialTool}, nil)
	if got := w.traceHeader("", true); got != "" {
		t.Fatalf("casual reaction generated a technical receipt: %q", got)
	}
}
