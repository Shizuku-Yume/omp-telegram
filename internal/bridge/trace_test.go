package bridge

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"omp-telegram/internal/i18n"
)

func sendTraceEvent(t *testing.T, w *worker, raw string) {
	t.Helper()
	var e rpcEvent
	if err := json.Unmarshal([]byte(raw), &e); err != nil {
		t.Fatal(err)
	}
	w.updateThinkingPreview(e)
	w.traceEvent(e, []byte(raw))
}

func TestPersonalTracePrivacyAndHistory(t *testing.T) {
	w := &worker{b: &Bridge{}}
	w.b.setLanguage(i18n.Chinese)
	w.b.cfg.ShowThinking = true
	w.progress.StartedAt = time.Now()
	sendTraceEvent(t, w, `{"type":"message_update","assistantMessageEvent":{"type":"thinking_delta","contentIndex":0,"delta":"private-delta"},"message":{"role":"assistant","content":[{"type":"thinking","thinking":"private-reasoning"}]}}`)
	if got := w.traceHeader("model status", true); got != "" {
		t.Fatalf("short casual reply had a disclosure: %q", got)
	}
	sendTraceEvent(t, w, `{"type":"message_update","assistantMessageEvent":{"type":"thinking_end","contentIndex":0},"message":{"role":"assistant","content":[{"type":"thinking","titles":true,"thinking":"公开标题"}]}}`)
	sendTraceEvent(t, w, `{"type":"tool_execution_start","toolName":"bash","toolCallId":"a","args":{"i":"检查磁盘","command":"private-command"}}`)
	if !w.traceActive() || !strings.Contains(w.traceHeader("", false), "检查磁盘") {
		t.Fatal("live tool lost its intent")
	}
	sendTraceEvent(t, w, `{"type":"tool_execution_end","toolName":"bash","toolCallId":"a","isError":true,"result":{"content":"private-result"}}`)
	sendTraceEvent(t, w, `{"type":"tool_execution_start","toolName":"read","toolCallId":"b","args":{"path":"/private-directory/config.yml:1-3"}}`)
	sendTraceEvent(t, w, `{"type":"tool_execution_end","toolName":"read","toolCallId":"b"}`)
	got := w.traceHeader("model status", true)
	for _, expected := range []string{"公开标题", "检查磁盘", "阅读 config.yml", "失败 1 次", "工具调用 2 次", "model status"} {
		if !strings.Contains(got, expected) {
			t.Fatalf("missing %q in %q", expected, got)
		}
	}
	if strings.Contains(got, "private-") || strings.Contains(got, ":1-3") {
		t.Fatalf("unapproved tool or thinking payload: %q", got)
	}
	w.b.cfg.ShowThinking = false
	if strings.Contains(w.traceHeader("", true), "公开标题") {
		t.Fatal("disabled thinking preview still visible")
	}
}

func TestPersonalTraceAsyncChildScope(t *testing.T) {
	w := &worker{b: &Bridge{}}
	sendTraceEvent(t, w, `{"type":"tool_execution_start","toolName":"task","toolCallId":"p","intent":"Review changes","args":{"tasks":[{"task":"private-input"}]}}`)
	sendTraceEvent(t, w, `{"type":"tool_execution_end","toolName":"task","toolCallId":"p","result":{"details":{"progress":[{"id":"Dot2","status":"running","currentToolIntent":"Checking types","currentToolArgs":"private-args"}]}}}`)
	if got := w.traceHeader("", false); !strings.Contains(got, "Dot2 · Running") || !strings.Contains(got, "Checking types") || !strings.Contains(got, "Review changes") || strings.Contains(got, "private-") {
		t.Fatalf("unexpected live children: %q", got)
	}
	sendTraceEvent(t, w, `{"type":"subagent_progress","payload":{"parentToolCallId":"old","progress":{"id":"Dot2","status":"failed","lastIntent":"private-stale"}}}`)
	sendTraceEvent(t, w, `{"type":"subagent_lifecycle","payload":{"parentToolCallId":"p","id":"Dot2","status":"completed"}}`)
	sendTraceEvent(t, w, `{"type":"subagent_progress","payload":{"parentToolCallId":"p","progress":{"id":"Dot2","status":"running","lastIntent":"private-late"}}}`)
	if got := w.traceHeader("", true); !strings.Contains(got, "Dot2 · Completed") || strings.Contains(got, "private-") || strings.Contains(got, "Running") {
		t.Fatalf("late events changed the final child status: %q", got)
	}
}

func TestPersonalTraceUsageRequiresCompleteComponents(t *testing.T) {
	w := &worker{b: &Bridge{}}
	w.b.cfg.ShowThinking = true
	w.traceEvent(rpcEvent{Type: "auto_retry_start"}, nil)
	accept := func(raw string) {
		t.Helper()
		var m message
		if err := json.Unmarshal([]byte(raw), &m); err != nil {
			t.Fatal(err)
		}
		w.replyStatus.metrics.observe(m)
		w.traceAssistant(m)
	}
	accept(`{"role":"assistant","usage":{"input":100,"output":10,"totalTokens":110,"cost":{"total":0.01}},"content":[{"type":"thinking","summary":true,"thinking":"Public summary"}]}`)
	accept(`{"role":"assistant","usage":{"input":140,"output":20,"totalTokens":160,"cost":{"total":0.02}},"content":[{"type":"thinking","summary":false,"thinking":"Private text"}]}`)
	got := w.traceHeader("", true)
	for _, expected := range []string{"Public summary", "Context 160", "Input 240", "Output 30", "Total 270", "$0.03", "Automatic retries: 1"} {
		if !strings.Contains(got, expected) || strings.Contains(got, "Private") {
			t.Fatalf("expected %q and no private text in %q", expected, got)
		}
	}
	accept(`{"role":"assistant","usage":{"output":5}}`)
	if got := w.traceHeader("", true); !strings.Contains(got, "Output 35") || strings.Contains(got, "Input ") || strings.Contains(got, "Context ") || strings.Contains(got, "$") || strings.Contains(got, "Total ") {
		t.Fatalf("reported a partial sum as a total: %q", got)
	}
}

func TestPersonalTraceKeepsLatestOperationsAndFullCount(t *testing.T) {
	w := &worker{b: &Bridge{}}
	for i := range 20 {
		id := fmt.Sprint(i)
		w.traceEvent(rpcEvent{Type: "tool_execution_start", ToolCallID: id, ToolName: "retain"}, []byte(`{"args":{"i":"step-`+id+`!","text":"private-memory"}}`))
		w.traceEvent(rpcEvent{Type: "tool_execution_end", ToolCallID: id, ToolName: "retain"}, nil)
	}
	if got := w.traceHeader("", true); !strings.Contains(got, "Completed tool calls: 20") || !strings.Contains(got, "step-19!") || strings.Contains(got, "step-0!") || strings.Contains(got, "private-memory") {
		t.Fatalf("unexpected bounded history: %q", got)
	}
}
