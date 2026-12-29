package bridge

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestPanelModelsCapabilitiesAreScopedToCatalog(t *testing.T) {
	models, err := panelModelCatalog([]byte(`{"models":[
		{"provider":"first","id":"same","contextWindow":128000,"input":["text","image"],"reasoning":true},
		{"provider":"second","id":"same","input":["text"],"reasoning":false},
		{"provider":"third","id":"unknown"}]}`))
	requireStoreOK(t, err)
	view := panelModelView{Models: models}
	view.applyPicker([]byte(`{"rows":[
		{"provider":"second","id":"same","overContext":true,"roles":[{"role":"default"},{"role":"smol"},{"role":"/private/path"}]},
		{"provider":"missing","id":"private","roles":[{"role":"absent"}]}]}`))
	if len(models) != 3 || models[0].Window != 128000 || models[0].Image == nil || !*models[0].Image || models[0].Reasoning == nil || !*models[0].Reasoning || models[0].OverContext {
		t.Fatal("available capabilities did not stay with their provider")
	}
	if models[1].Image == nil || *models[1].Image || models[1].Reasoning == nil || *models[1].Reasoning || !models[1].OverContext || models[2].Image != nil || models[2].Reasoning != nil {
		t.Fatal("unknown capabilities were conflated with unsupported ones")
	}
	if !slices.Equal(view.Roles, []panelModelRole{{Role: "smol", Model: "second/same"}}) {
		t.Fatal("non-catalog, default or invalid roles escaped the picker")
	}
}

func TestPanelModelHistorySeparatesTopicsAndDiscardsDiagnostics(t *testing.T) {
	w := &worker{b: &Bridge{}, key: target{chat: 42}}
	w.b.cfg.DataDir = t.TempDir()
	makeOp := func(action string) *panelModelOperation {
		return &panelModelOperation{call: &panelCall{Action: action}, selection: "a/m", favorite: true, view: panelModelView{Models: []panelModelChoice{{ID: "a/m"}, {ID: "b/m"}}}}
	}
	h := &w.panelModelHistory
	h.record("a/m", modelFailureKind(message{ErrorStatus: 503}), time.Now().Add(-25*time.Hour))
	h.record("b/m", modelFailureKind(message{StopReason: "error", ErrorMessage: "429 secret request detail"}), time.Now())
	h.use("a/m")
	requireStoreOK(t, w.populateModelHistory(makeOp("model_favorite")))
	op := makeOp("models")
	requireStoreOK(t, w.populateModelHistory(op))
	if !op.view.Models[0].Favorite || op.view.Models[1].Favorite || op.view.Models[0].Failure != "" || op.view.Models[1].Failure != "429" || !slices.Equal(op.view.Recent, []string{"a/m", "b/m"}) {
		t.Fatal("favorite, recent ordering, rate limit or expiry lost")
	}
	raw, err := json.Marshal(op.view)
	requireStoreOK(t, err)
	if strings.Contains(string(raw), "secret") {
		t.Fatal("native diagnostic escaped into model history")
	}
	w.key.thread++
	op = makeOp("models")
	requireStoreOK(t, w.populateModelHistory(op))
	if op.view.Models[0].Favorite {
		t.Fatal("a topic inherited another topic's favorites")
	}
}

func TestPanelOnceRejectsCommandsAndStaleCancellation(t *testing.T) {
	for _, value := range []string{`{"model":"a/m","prompt":" /model b/m"}`, `{"model":"a/m","prompt":"!echo"}`, `{"model":"a/m","prompt":""}`} {
		op := panelModelOperation{call: &panelCall{Action: "model_once", Value: value}}
		if op.parseSelection() {
			t.Fatal("standalone task accepted an empty prompt or native command")
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan panelOnceOutcome, 1)
	w := &worker{panelOnce: &panelOnceTask{cancel: cancel, done: done, view: panelOnceView{ID: "new", State: "running"}}}
	p := &panelCall{Action: "model_cancel", Value: "old", reply: make(chan panelReply, 1)}
	w.panelOnceResult(p)
	if (<-p.reply).Error == "" || ctx.Err() != nil {
		t.Fatal("stale cancellation reached a newer task")
	}
	prior := w.panelOnceSnapshot()
	done <- panelOnceOutcome{state: "done", text: "final answer"}
	if w.panelOnceRunning() || w.panelOnceSnapshot().Text != "final answer" || prior.State != "running" {
		t.Fatal("completion mutated a published view or was lost after a poll")
	}
	w.binding.Generation++
	if w.panelOnceSnapshot() != nil {
		t.Fatal("task result leaked into a new session generation")
	}
	w.panelOnce = &panelOnceTask{generation: w.binding.Generation, cancel: cancel, done: make(chan panelOnceOutcome, 1)}
	p = &panelCall{Action: "stop", reply: make(chan panelReply, 1)}
	w.panelSession(p)
	if (<-p.reply).Error != "" || ctx.Err() == nil || w.panelOnce.view.State != "stopping" {
		t.Fatal("queue stop left the isolated model task running")
	}
}
