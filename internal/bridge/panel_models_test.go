package bridge

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"omp-telegram/internal/omp"
)

func TestPanelModelCatalogIdentityAndPrivacy(t *testing.T) {
	choices, err := panelModelCatalog([]byte(`{"models":[
		{"provider":"router","id":"group/model:beta","headers":{"authorization":"secret"},"name":"/private/name"},
		{"provider":"router","id":"group/model:beta"},
		{"provider":"router/group","id":"model:beta"},
		{"provider":"other","id":"group/model:beta"},
		{"provider":"local","id":"/private/file"},
		{"provider":"local","id":"bad\nname"}]}`))
	requireStoreOK(t, err)
	if !slices.Equal(choices, []panelModelChoice{{"router/group/model:beta", "group/model:beta"}, {"other/group/model:beta", "group/model:beta"}}) {
		t.Fatal("catalog did not preserve unique, safe provider/model identities")
	}
}

func TestPanelModelStatusAndThinking(t *testing.T) {
	var state panelModelState
	requireStoreOK(t, json.Unmarshal([]byte(`{"model":{"provider":"local","id":"test","apiKey":"secret"},"thinkingLevel":"low","configuredThinkingLevel":"auto","thinkingLevels":["off","auto","low"],"contextUsage":{"tokens":400,"contextWindow":2000},"tokensPerSecond":12.5,"sessionFile":"/private/file","systemPrompt":"secret"}`), &state))
	var view panelModelView
	state.fill(&view, "high")
	if view.Thinking != "auto" || !slices.Equal(view.Levels, []string{"off", "auto", "low"}) {
		t.Fatal("effective or cached effort replaced the live selector")
	}
	text := state.status(view, []byte(`{"tokens":{"total":321},"cost":0.25,"sessionFile":"/private/file"}`))
	for _, part := range []string{"local/test", "auto", "20%", "12.5 tok/s", "321 tokens", "$0.25"} {
		if !strings.Contains(text, part) {
			t.Errorf("status missing %q", part)
		}
	}
	if strings.Contains(text, "secret") || strings.Contains(text, "private") {
		t.Fatal("status exposed private RPC data")
	}
	state.ThinkingLevels = nil
	state.fill(&view, "high")
	if len(view.Levels) != 0 || view.Thinking != "auto" {
		t.Fatal("missing ladder should not enable controls or hide the configured selector")
	}
	for _, levels := range []string{"[]", "null", `["high","high"]`, `["bogus"]`} {
		state.ThinkingLevels = json.RawMessage(levels)
		state.fill(&view, "high")
		if len(view.Levels) != 0 || view.Thinking != "" {
			t.Fatal("missing or invalid RPC ladder left previously selectable effort levels")
		}
	}
}

func TestPanelModelBusyAndInterruption(t *testing.T) {
	w := testWorker(t, &worker{queue: []queued{{id: 1}}})
	p := &panelCall{Action: "thinking", Value: "high", ctx: t.Context(), reply: make(chan panelReply, 1)}
	w.panelModels(p)
	select {
	case reply := <-p.reply:
		if reply.Error != panelModelBusy || len(w.queue) != 1 {
			t.Fatal("a queued prompt must prevent model mutations without dropping work")
		}
	default:
		t.Fatal("busy model mutation did not return immediately")
	}
	p = &panelCall{Action: "model", Value: "local/test", ctx: t.Context(), reply: make(chan panelReply, 1)}
	w.panelModel = &panelModelOperation{call: p}
	w.beginControlOperation(controlModel)
	w.interruptPanelModel()
	select {
	case reply := <-p.reply:
		if reply.Error == "" || w.controlInProgress() {
			t.Fatal("interrupted model change claimed success or stalled the next prompt")
		}
	default:
		t.Fatal("interrupted selection left the browser waiting")
	}
}

func TestRealOMPPanelModelsCompatibility(t *testing.T) {
	binary := realOMPBinary(t)
	root, err := filepath.Abs(t.TempDir())
	requireStoreOK(t, err)
	for _, name := range []string{"home", "agent", "tmp", "sessions", "workspace"} {
		requireStoreOK(t, os.MkdirAll(filepath.Join(root, name), 0700))
	}
	t.Setenv("HOME", filepath.Join(root, "home"))
	t.Setenv("PI_CODING_AGENT_DIR", filepath.Join(root, "agent"))
	t.Setenv("TMPDIR", filepath.Join(root, "tmp"))
	t.Setenv("PATH", "/usr/local/bin:/usr/bin:/bin")
	environment, err := omp.NewEnvironment("allowlist", []string{"HOME", "PI_CODING_AGENT_DIR", "TMPDIR", "PATH"}, nil)
	requireStoreOK(t, err)
	provider := &realOMPProvider{errors: make(chan string, 1)}
	server := httptest.NewServer(http.HandlerFunc(provider.serve))
	t.Cleanup(server.Close)
	model := func(id string, reasoning bool) string {
		return fmt.Sprintf(`{"id":%q,"name":%q,"reasoning":%t,"input":["text"],"contextWindow":128000,"maxTokens":4096,"cost":{"input":0,"output":0,"cacheRead":0,"cacheWrite":0},"compat":{"supportsReasoningEffort":true}}`, id, id, reasoning)
	}
	models := fmt.Sprintf(`{"providers":{"openai":{"baseUrl":%q,"apiKey":"local-smoke-placeholder","api":"openai-completions","models":[%s,%s]}}}`, server.URL+"/v1", model("gpt-5", true), model("panel-only", false))
	requireStoreOK(t, os.WriteFile(filepath.Join(root, "agent", "models.yml"), []byte(models), 0600))
	config := filepath.Join(root, "native.yml")
	requireStoreOK(t, os.WriteFile(config, []byte(`{"modelRoles":{"default":"openai/gpt-5"},"defaultThinkingLevel":"off","prewalk":{"enabled":false},"task":{"crossInstance":false},"disabledProviders":["ollama","llama.cpp","lm-studio","apple"]}`), 0600))
	w, fake, command := setupWorkspaceWorker(t)
	w.b.cfg.OMP, w.b.cfg.OMPEnvironment = binary, environment
	w.b.cfg.OMPArgs = [][]string{{"--config", config, "--session-dir", filepath.Join(root, "sessions"), "--no-title", "--no-tools", "--no-lsp", "--no-extensions", "--no-skills", "--no-rules", "--no-ui"}}
	command("/new " + filepath.Join(root, "workspace"))
	if w.client == nil {
		t.Fatal("isolated panel session did not start")
	}
	count := func() int {
		var n int
		requireStoreOK(t, w.b.db.DB.QueryRow("SELECT COUNT(*) FROM outbox").Scan(&n))
		return n
	}
	before, messages := count(), fake.messageCount()
	call := func(action, value string) panelModelView {
		t.Helper()
		p := &panelCall{Action: action, Value: value, ctx: w.ctx, reply: make(chan panelReply, 1)}
		w.panelModels(p)
		realOMPUntil(t, w, provider, func() bool { return len(p.reply) != 0 })
		r := <-p.reply
		view, ok := r.Data.(panelModelView)
		if !ok || r.Error != "" {
			t.Fatalf("panel %s failed: %s", action, r.Error)
		}
		return view
	}
	view := call("models", "")
	if view.Model != "openai/gpt-5" || !slices.ContainsFunc(view.Models, func(m panelModelChoice) bool { return m.ID == "openai/panel-only" }) {
		t.Fatal("native model catalog omitted the current model or a non-role model")
	}
	if call("model", "openai/panel-only").Model != "openai/panel-only" || call("status", "").Model != "openai/panel-only" {
		t.Fatal("model switch did not reach the native session")
	}
	view = call("model", "openai/gpt-5")
	if !slices.Contains(view.Levels, "high") || !slices.Contains(view.Levels, "off") {
		t.Fatal("model switch did not reload the reasoning ladder")
	}
	for _, effort := range []string{"high", "off"} {
		if call("thinking", effort).Thinking != effort {
			t.Fatal("native thinking readback did not confirm the requested selection")
		}
		status := call("status", "")
		if status.Thinking != effort || !strings.Contains(status.Status, "openai/gpt-5") || !strings.Contains(status.Status, effort) || strings.Contains(status.Status, root) {
			t.Fatal("native status is stale or exposes session paths")
		}
	}
	if count() != before || fake.messageCount() != messages || provider.count() != 0 {
		t.Fatal("panel controls produced chat receipts or invoked the model")
	}
}
