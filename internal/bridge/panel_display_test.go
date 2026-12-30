package bridge

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"omp-telegram/internal/config"
)

func displayBridge(t *testing.T) *Bridge {
	t.Helper()
	return &Bridge{cfg: config.Config{
		PersonalChat: true, PanelURL: "https://example.org/panel/", DataDir: t.TempDir(),
		AllowedUsers: []int64{7}, AllowedChats: []int64{7}, ProgressMode: "typing-only", ShowTodo: true,
	}}
}

func TestPanelDisplaySharedAndRestored(t *testing.T) {
	b := displayBridge(t)
	root := &worker{b: b, key: target{chat: 7}}
	topic := &worker{b: b, key: target{chat: 7, thread: 11}}
	if err := b.loadPanelDisplay(); err != nil {
		t.Fatal(err)
	}
	if !root.progressHidden() || !topic.progressHidden() || !b.panelDisplay().Todo || b.panelDisplay().Thinking {
		t.Fatal("initial settings did not follow config")
	}
	if _, err := b.savePanelDisplay(`{"progress":true,"thinking":true,"todo":false,"details":false,"status":false}`); err != nil {
		t.Fatal(err)
	}
	if root.progressHidden() || topic.progressHidden() || !topic.showThinkingPreview() || topic.statusNeedsNative("final") {
		t.Fatal("existing workers did not adopt the same settings")
	}
	restarted := &Bridge{cfg: b.cfg}
	if err := restarted.loadPanelDisplay(); err != nil {
		t.Fatal(err)
	}
	if got := restarted.panelDisplay(); got != (panelDisplay{Progress: true, Thinking: true}) {
		t.Fatalf("lost settings after restart: %+v", got)
	}
	restarted.cfg.PanelURL = ""
	topic.b = restarted
	if !topic.progressHidden() || topic.showThinkingPreview() || !topic.statusNeedsNative("final") {
		t.Fatal("stored settings overrode configuration without a panel")
	}
}

func TestPanelDisplayRejectsInvalidAndFailedWrites(t *testing.T) {
	b := displayBridge(t)
	const valid = `{"progress":true,"thinking":true,"todo":false,"details":false,"status":true}`
	before, err := b.savePanelDisplay(valid)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		strings.Replace(valid, `"thinking":true,`, "", 1),
		strings.Replace(valid, `"thinking":true`, `"thinking":null`, 1),
		strings.Replace(valid, `"thinking":true`, `"thinking":"true"`, 1),
		strings.Replace(valid, `{`, `{"thinking":false,`, 1),
		strings.Replace(valid, `{`, `{"verbose":true,`, 1),
		valid + `{}`,
	} {
		if _, err := b.savePanelDisplay(bad); err == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
	restarted := &Bridge{cfg: b.cfg}
	if err := restarted.loadPanelDisplay(); err != nil || restarted.panelDisplay() != before {
		t.Fatalf("invalid input damaged saved settings: %v", err)
	}
	b.cfg.DataDir = t.TempDir()
	if err := os.Mkdir(filepath.Join(b.cfg.DataDir, panelDisplayFile), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := b.savePanelDisplay(strings.ReplaceAll(valid, "true", "false")); err == nil || b.panelDisplay() != before {
		t.Fatal("failed replacement changed active settings")
	}
}

func TestPanelDisplayLiveAndFinalPrivacy(t *testing.T) {
	b := displayBridge(t)
	b.cfg.ProgressMode = "verbose"
	w := &worker{b: b, key: target{chat: 7}, active: 1, busy: true}
	if _, err := b.savePanelDisplay(`{"progress":false,"thinking":true,"todo":true,"details":true,"status":false}`); err != nil {
		t.Fatal(err)
	}
	if !w.progressHidden() || w.typingDisabled() || !w.collectTrace() || !w.showThinkingPreview() {
		t.Fatal("typing-only progress disabled final details")
	}
	sendTraceEvent(t, w, `{"type":"message_update","assistantMessageEvent":{"type":"thinking_end","contentIndex":0},"message":{"role":"assistant","content":[{"type":"thinking","summary":true,"thinking":"public-summary"}]}}`)
	w.updateTodoProgress("todo_updated", []byte(`{"phases":[{"tasks":[{"content":"task-text","status":"pending"}]}]}`))
	const tool = `{"type":"tool_execution_start","toolName":"bash","toolCallId":"x","args":{"i":"check-files","command":"sensitive"}}`
	sendTraceEvent(t, w, tool)
	w.startProgressTool("x", "bash")
	w.recordProgressToolPayload("x", "tool_execution_start", []byte(tool))
	got := w.traceHeader("old-status", true)
	if !strings.Contains(got, "public-summary") || !strings.Contains(got, "task-text") || strings.Contains(got, "old-status") {
		t.Fatalf("unexpected final details: %q", got)
	}
	if _, err := b.savePanelDisplay(`{"progress":true,"thinking":false,"todo":false,"details":false,"status":true}`); err != nil {
		t.Fatal(err)
	}
	if got := w.traceHeader("compact", true); got != "" {
		t.Fatalf("disabled details left a status line in the answer: %q", got)
	}
	live := w.traceHeader("compact", false)
	if !strings.Contains(live, "check-files") {
		t.Fatalf("final details switch hid live tool: %q", live)
	}
	for _, text := range []string{live, w.renderProgress()} {
		if strings.Contains(text, "public-summary") || strings.Contains(text, "task-text") || strings.Contains(text, "sensitive") {
			t.Fatalf("live progress exposed hidden fields: %q", text)
		}
	}
}
