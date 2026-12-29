package bridge

import (
	"encoding/json"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func enableAskPanel(w *worker) {
	w.b.cfg.PersonalChat = true
	w.b.cfg.PanelURL = "https://example.org/panel/"
	w.b.cfg.AllowedChats, w.b.cfg.AllowedUsers = []int64{7}, []int64{7}
}

func callAskPanel(t *testing.T, w *worker, action, value string) panelReply {
	t.Helper()
	p := &panelCall{Action: action, Thread: w.key.thread, Value: value, Generation: w.binding.Generation, ctx: w.ctx, reply: make(chan panelReply, 1)}
	w.handlePanel(p)
	select {
	case result := <-p.reply:
		return result
	default:
		t.Fatal("Ask action did not settle")
		return panelReply{}
	}
}

func openAskPanel(t *testing.T, w *worker, f *fakeHTTP) string {
	t.Helper()
	_, rows := pickerView(t, f)
	app := rows[0][0]["web_app"].(map[string]any)
	u, err := url.Parse(app["url"].(string))
	requireStoreOK(t, err)
	token := u.Query().Get("ask")
	if token == "" || u.Query().Get("page") != "ask" || u.Query().Get("thread") != strconv.FormatInt(w.key.thread, 10) || len(u.Query()) != 3 {
		t.Fatal("missing or unexpected parameters in Ask link")
	}
	result := callAskPanel(t, w, "ask", token)
	if result.Error != "" || result.Data.(map[string]any)["token"] != token {
		t.Fatal("delivered Ask did not open")
	}
	return token
}

func TestPanelAskAtomicForm(t *testing.T) {
	w, f, _ := privateAskTestWorker(t)
	enableAskPanel(w)
	askTestEvent(t, w, map[string]any{"id": "native-form", "method": "form", "html": `<form>
		<input type="hidden" name="internal" value="hidden-data">
		<label>Choice<select name="key" required><option value="private-option">One</option><option disabled>Two</option></select></label>
		<label>Amount<input type="number" name="n" min="2" required></label>
		<label>Note<textarea name="note">default answer</textarea></label></form>`})
	token := openAskPanel(t, w, f)
	id := w.ask.messageID
	data, err := json.Marshal(callAskPanel(t, w, "ask", "").Data)
	requireStoreOK(t, err)
	if strings.Contains(string(data), "hidden-data") || strings.Contains(string(data), "private-option") || !strings.Contains(string(data), "default answer") {
		t.Fatal("home form exposed hidden data or lost defaults")
	}
	value := `{"token":"` + token + `","fields":[{"selected":[0],"text":""},{"selected":[],"text":"3"},{"selected":[],"text":"  A\nB  "}]}`
	for _, bad := range []string{
		strings.Replace(value, token, "wrong", 1), strings.Replace(value, "[0]", "[1]", 1),
		strings.Replace(value, "[0]", "[0,0]", 1), strings.Replace(value, "[0]", "[null]", 1),
		strings.Replace(value, `"3"`, `"1"`, 1), strings.Replace(value, `"3"`, `""`, 1),
	} {
		if callAskPanel(t, w, "askSubmit", bad).Error == "" || !w.panelAskPending() || len(w.ask.formData) != 1 {
			t.Fatal("invalid field changed the pending form")
		}
	}
	if callAskPanel(t, w, "askSubmit", value).Error != "" || callAskPanel(t, w, "askSubmit", value).Error == "" {
		t.Fatal("form was not consumed once")
	}
	results := askTestState(t, w)
	want := map[string]any{"internal": "hidden-data", "key": "private-option", "n": float64(3), "note": "  A\nB  "}
	if len(results) != 1 || results[0].ID != "native-form" || !reflect.DeepEqual(results[0].Data, want) {
		t.Fatal("form did not preserve native names, hidden values, types or whitespace")
	}
	waitFor(t, func() bool { return slices.Contains(f.deletedMessageIDs(), id) })
}

func TestPanelAskStaleAndNativeFallback(t *testing.T) {
	w, f, _ := privateAskTestWorker(t)
	enableAskPanel(w)
	askTestOpen(t, w, "first", askTestQuestion("a", "First", true, "One", "Two"))
	first := openAskPanel(t, w, f)
	id := w.ask.messageID
	askTestCallback(w, 8, first+":chat")
	if !w.panelAskPending() || callAskPanel(t, w, "askCancel", "stale").Error == "" {
		t.Fatal("foreign or stale action consumed Ask")
	}
	askTestCallback(w, 7, first+":chat")
	askTestSettle(t, w)
	if w.panelAskPending() || callAskPanel(t, w, "askCancel", first).Error == "" {
		t.Fatal("fallback left the panel token live")
	}
	waitFor(t, func() bool { return slices.Contains(f.deletedMessageIDs(), id) })
	askTestCallback(w, 7, w.ask.token+":0")
	askTestSettle(t, w)
	askTestCallback(w, 7, w.ask.token+":confirm")
	askTestSettle(t, w)
	askTestEvent(t, w, map[string]any{"id": "second", "method": "input", "title": "Next"})
	second := openAskPanel(t, w, f)
	if callAskPanel(t, w, "ask", first).Error == "" || callAskPanel(t, w, "askCancel", first).Error == "" || callAskPanel(t, w, "askCancel", second).Error != "" {
		t.Fatal("wrong interaction settled")
	}
	results := askTestState(t, w)
	if len(results) != 2 || results[0].Answers[0].Selected[0] != "One" || !results[1].Cancelled {
		t.Fatal("fallback or cancellation did not reach the original requests")
	}
}

func TestPanelAskChoiceAndStop(t *testing.T) {
	w, f, _ := privateAskTestWorker(t)
	enableAskPanel(w)
	askTestOpen(t, w, "single", askTestQuestion("a", "Choose", false, "One", "Two"))
	_, rows := pickerView(t, f)
	if w.panelAskPending() || len(rows[0]) != 2 || rows[0][1]["text"] != "2. Two" {
		t.Fatal("simple choice lost its native buttons")
	}
	id := w.ask.messageID
	askTestCallback(w, 7, rows[0][1]["callback_data"].(string))
	askTestSettle(t, w)
	waitFor(t, func() bool { return slices.Contains(f.deletedMessageIDs(), id) })
	askTestOpen(t, w, "multi", askTestQuestion("b", "Pick", true, "A", "B"), askTestQuestion("c", "Write", false))
	token := openAskPanel(t, w, f)
	value := `{"token":"` + token + `","fields":[{"selected":[1,0],"text":" C "},{"selected":[],"text":" D "}]}`
	if callAskPanel(t, w, "askSubmit", value).Error != "" {
		t.Fatal("valid multi-field answer rejected")
	}
	results := askTestState(t, w)
	if len(results) != 2 || !reflect.DeepEqual(results[1].Answers, []askTestAnswer{{ID: "b", Selected: []string{"A", "B"}, Custom: "C"}, {ID: "c", Selected: []string{}, Custom: "D"}}) {
		t.Fatal("Ask lost native label order or custom answers")
	}
	askTestEvent(t, w, map[string]any{"id": "timeout", "method": "editor", "title": "Edit"})
	token = openAskPanel(t, w, f)
	id = w.ask.messageID
	askTestEvent(t, w, map[string]any{"method": "cancel", "targetId": "timeout", "timedOut": true})
	if callAskPanel(t, w, "askSubmit", `{"token":"`+token+`","fields":[{"selected":[],"text":"late"}]}`).Error == "" || len(askTestState(t, w)) != 2 {
		t.Fatal("expired question accepted an answer or sent a second cancellation")
	}
	waitFor(t, func() bool { return slices.Contains(f.deletedMessageIDs(), id) })
	askTestEvent(t, w, map[string]any{"id": "last", "method": "editor", "title": "Edit"})
	token = openAskPanel(t, w, f)
	w.pauseAsk()
	if w.panelAskPending() || callAskPanel(t, w, "askCancel", token).Error == "" {
		t.Fatal("Stop left a live Ask")
	}
}
