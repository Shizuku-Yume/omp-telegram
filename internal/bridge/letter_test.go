package bridge

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"omp-telegram/internal/telegram"
)

func TestPersonalLetterTargets(t *testing.T) {
	w := personalTask(t)
	key := target{chat: 7, thread: 18}
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	var calls []string
	http.DefaultTransport = logTestTransport(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		method := filepath.Base(r.URL.Path)
		calls = append(calls, method)
		var req struct {
			Chat    int64  `json:"chat_id"`
			Thread  int64  `json:"message_thread_id"`
			Message int64  `json:"message_id"`
			Effect  string `json:"message_effect_id"`
			Rich    struct {
				HTML string `json:"html"`
			} `json:"rich_message"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			return nil, err
		}
		response := `{"ok":true,"result":{"message_id":47,"message_thread_id":18,"chat":{"type":"private","id":7}}}`
		switch method {
		case "getCustomEmojiStickers", "getForumTopicIconStickers":
			response = `{"ok":true,"result":[{"type":"custom_emoji","custom_emoji_id":"5368324170671202286","emoji":"👍"}]}`
		case "sendRichMessage":
			if req.Chat != 7 || req.Thread != 18 || req.Message != 0 || req.Effect != "5046509860389126442" || !strings.Contains(req.Rich.HTML, `<tg-emoji emoji-id="5368324170671202286">👍</tg-emoji>`) || !strings.Contains(req.Rich.HTML, "<tg-spoiler>礼物</tg-spoiler>") {
				t.Errorf("lost style or chat: %+v", req)
			}
		case "editMessageText":
			if req.Chat != 7 || req.Message != 47 || req.Thread != 0 || req.Effect != "" || !strings.Contains(req.Rich.HTML, "<summary>附言</summary>") {
				t.Errorf("unexpected edit: %+v", req)
			}
		default:
			t.Errorf("unexpected method %s", method)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(response)), Header: make(http.Header)}, nil
	})
	run := func(key target, r socialRequest, success bool) string {
		t.Helper()
		if problem := w.b.socialProblem(r, 0); problem != "" {
			t.Fatal(problem)
		}
		notice, err := w.b.deliverLetter(w.ctx, key, w.binding.Workspace, r)
		if (err == nil) != success {
			t.Fatalf("%s: %v %q", r.Action, err, notice)
		}
		return notice
	}
	const id = "5368324170671202286"
	if !strings.Contains(run(key, socialRequest{Action: "emojis"}, true), id) {
		t.Fatal("no emoji choice")
	}
	run(key, socialRequest{Action: "compose", Effect: "party", Blocks: []telegram.LetterBlock{{Kind: "emoji", ID: id}, {Kind: "spoiler", Text: "礼物"}}}, true)
	refs, err := w.b.db.FindReferences(w.ctx, w.b.bot.ID, 7, 18, "text", "")
	requireStoreOK(t, err)
	if len(refs) != 1 || refs[0].Kind != "assistant_text" || refs[0].MessageID != 47 {
		t.Fatalf("missing private letter reference: %+v", refs)
	}
	edit := socialRequest{Action: "edit", Ref: refs[0].Ref, Blocks: []telegram.LetterBlock{{Kind: "details", Title: "附言", Text: "改好的内容"}}}
	run(target{chat: 7, thread: 19}, edit, false)
	run(key, edit, true)
	run(key, edit, true)
	if got := strings.Join(calls, ","); got != "getForumTopicIconStickers,getCustomEmojiStickers,sendRichMessage,editMessageText,editMessageText" {
		t.Fatal(got)
	}
}

func TestPersonalLetterPhotoBoundary(t *testing.T) {
	w := personalTask(t)
	workspace := w.binding.Workspace
	image := testPNG(t)
	requireStoreOK(t, os.WriteFile(filepath.Join(workspace, "view.png"), image, 0600))
	outside := filepath.Join(t.TempDir(), "private.png")
	requireStoreOK(t, os.WriteFile(outside, image, 0600))
	requireStoreOK(t, os.Symlink(outside, filepath.Join(workspace, "alias.png")))
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	var calls int
	http.DefaultTransport = logTestTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		defer r.Body.Close()
		if err := r.ParseMultipartForm(1024 * 1024); err != nil {
			return nil, err
		}
		defer r.MultipartForm.RemoveAll()
		var body struct {
			HTML string `json:"html"`
		}
		if err := json.Unmarshal([]byte(r.FormValue("rich_message")), &body); err != nil {
			return nil, err
		}
		f, _, err := r.FormFile("p0")
		if err != nil {
			return nil, err
		}
		defer f.Close()
		raw, err := io.ReadAll(f)
		if err != nil {
			return nil, err
		}
		if !bytes.Equal(image, raw) || !strings.Contains(body.HTML, "<blockquote>") || !strings.Contains(body.HTML, `tg://photo?id=p0`) || strings.Contains(body.HTML, "view.png") || r.FormValue("chat_id") != "7" {
			t.Errorf("unexpected photo layout %s", body.HTML)
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"ok":true,"result":{"message_id":1,"chat":{"id":7,"type":"private"}}}`))}, nil
	})
	blocks := []telegram.LetterBlock{{Kind: "quote", Text: "今晚的月色"}, {Kind: "photo", Path: "view.png", Text: "窗外"}}
	for _, path := range []string{"../private.png", "alias.png", "我的东西/私人.png", ""} {
		request := socialRequest{Action: "compose", Blocks: blocks}
		if path != "" {
			request.Blocks = append(request.Blocks, telegram.LetterBlock{Kind: "photo", Path: path})
		}
		_, err := w.b.deliverLetter(w.ctx, w.key, workspace, request)
		if (err == nil) != (path == "") {
			t.Fatalf("photo %q: %v", path, err)
		}
		entries, e := os.ReadDir(filepath.Join(w.b.cfg.DataDir, "attachments", "outbox"))
		requireStoreOK(t, e)
		if len(entries) != 0 {
			t.Fatalf("snapshots retained: %v", entries)
		}
	}
	if calls != 1 {
		t.Fatalf("expected one complete letter, got %d uploads", calls)
	}
}

func TestPersonalLetterNoDowngrade(t *testing.T) {
	w := personalTask(t)
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	calls := 0
	http.DefaultTransport = logTestTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		r.Body.Close()
		if filepath.Base(r.URL.Path) != "sendRichMessage" {
			t.Errorf("unexpected downgrade %s", filepath.Base(r.URL.Path))
		}
		return &http.Response{StatusCode: 400, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"ok":false,"error_code":400,"description":"Bad Request: rich message is not supported"}`))}, nil
	})
	notice, err := w.b.deliverLetter(w.ctx, w.key, w.binding.Workspace, socialRequest{Action: "compose", Blocks: []telegram.LetterBlock{{Kind: "spoiler", Text: "sensitive"}}})
	if err == nil || calls != 1 || strings.Contains(notice, "sensitive") {
		t.Fatalf("hidden content repeated after rejection: %d %q %v", calls, notice, err)
	}
}

func TestPersonalLetterInvalidActions(t *testing.T) {
	b := &Bridge{}
	for _, raw := range []string{
		`{"action":"compose","value":"hello","message_id":9}`,
		`{"action":"compose","blocks":[{"kind":"photo","url":"https://example.org"}]}`,
		`{"action":"compose","value":"t","effect":"invalid"}`,
		`{"action":"compose","value":"t","blocks":[{"kind":"plain","text":"x"}]}`,
		`{"action":"compose","ref":"old","value":"t"}`,
		`{"action":"edit","value":"missing target"}`,
		`{"action":"edit","ref":"x","value":"hi","effect":"heart"}`,
		`{"action":"edit","ref":"x","blocks":[]}`,
		`{"action":"emojis","value":"t"}`,
		`{"action":"reply","value":"hello","blocks":[{"kind":"spoiler","text":"x"}]}`,
	} {
		if r, ok := parseSocial([]byte(raw)); ok && b.socialProblem(r, 19) == "" {
			t.Errorf("accepted %s", raw)
		}
	}
}
