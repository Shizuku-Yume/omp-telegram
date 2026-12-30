package telegram

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path"
	"strings"
	"sync/atomic"
	"testing"
)

func TestRichDisclosureAndNativeBlocks(t *testing.T) {
	header := RichHeader("**step** <running>", "a & b\n</details><tg-button>stop</tg-button>", "**status**")
	body := "## Changes\n\u00a0> quote\n- [x] **done**\n  - nested\n- [ ] pending\n\n" +
		"| File | Value |\n|:---|---:|\n| a\\|b | `x` |\n\n" +
		"```diff\n- a < b\n+ foo()\n```\n" +
		"See $x_1 + x_2$ and `$cost$`.\n$$y$$\nthen\n$$z$$\n" +
		"<img src=\"https://example.org/1\">\n![](https://example.org/2)\n" +
		"```go\"><tg-button>\n<img>\n```"
	got := renderRich(decodeRichHeader(header), body)["html"]
	for _, want := range []string{
		`<details><summary>**step** &lt;running&gt;</summary>`,
		`a &amp; b<br>&lt;/details&gt;&lt;tg-button&gt;stop&lt;/tg-button&gt;`,
		`<h2>Changes</h2>`, `<p><b>status</b></p></details>`,
		`<blockquote><p>quote</p></blockquote>`,
		`<input type="checkbox" checked><b>done</b><ul><li>nested</li></ul>`,
		`<input type="checkbox">pending`, `<th align="left">File</th>`,
		`<td align="left">a|b</td><td align="right"><code>x</code></td>`,
		"<pre><code class=\"language-diff\">- a &lt; b\n+ foo()</code></pre>",
		`<tg-math>x_1 + x_2</tg-math> and <code>$cost$</code>`,
		`<tg-math-block>y</tg-math-block><p>then</p><tg-math-block>z</tg-math-block>`,
		`&lt;img`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %s", want, got)
		}
	}
	if strings.Contains(got, "<tg-button") || strings.Contains(got, "<img") || strings.Count(got, "</details>") != 1 {
		t.Fatalf("source supplied active markup: %s", got)
	}
}

type richRequest struct {
	Thread   int64             `json:"message_thread_id"`
	Draft    int64             `json:"draft_id"`
	CanStop  bool              `json:"can_stop"`
	Rich     map[string]string `json:"rich_message"`
	Text     *string           `json:"text"`
	Mode     string            `json:"parse_mode"`
	Reply    map[string]int64  `json:"reply_parameters"`
	Keyboard *Keyboard         `json:"reply_markup"`
}

func readRichRequest(t *testing.T, r *http.Request) richRequest {
	t.Helper()
	var req richRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		t.Error(err)
	}
	return req
}

func TestRichDraftThinkingDisclosureAndDowngrade(t *testing.T) {
	var calls atomic.Int32
	client := localClient(t, func(w http.ResponseWriter, r *http.Request) {
		req := readRichRequest(t, r)
		if !req.CanStop || req.Thread != 7 || req.Draft != 18 {
			t.Errorf("lost draft identity or stop control: %+v", req)
		}
		method := path.Base(r.URL.Path)
		switch calls.Add(1) {
		case 1:
			if method != "sendMessageDraft" || req.Text == nil || *req.Text != "" || req.Mode != "" {
				t.Errorf("thinking: %s %+v", method, req)
			}
		case 2:
			if method != "sendRichMessageDraft" || req.Text != nil || req.Rich["html"] != "<p>answer</p><details><summary>&lt;wait&gt;</summary><p>trace</p></details>" {
				t.Errorf("disclosure: %s %+v", method, req)
			}
			fmt.Fprint(w, `{"ok":false,"error_code":404,"description":"Not Found"}`)
			return
		case 3:
			if method != "sendMessageDraft" || req.Rich != nil || req.Text == nil || *req.Text != "&lt;wait&gt;\nanswer" || req.Mode != "HTML" {
				t.Errorf("downgrade: %s %+v", method, req)
			}
		default:
			t.Error("extra request")
		}
		fmt.Fprint(w, `{"ok":true,"result":true}`)
	})
	ctx := context.Background()
	if err := client.SendDraft(ctx, 4, 7, 18, "", ""); err != nil {
		t.Fatal(err)
	}
	if err := client.SendDraft(ctx, 4, 7, 18, RichHeader("<wait>", "trace", ""), "answer"); err != nil || calls.Load() != 3 {
		t.Fatalf("draft: %v, calls=%d", err, calls.Load())
	}
}

func TestRichSendPreservesSplitBodyAndReplyFallback(t *testing.T) {
	var calls atomic.Int32
	body := strings.Repeat("a", MaxMessageUTF16-2)
	client := localClient(t, func(w http.ResponseWriter, r *http.Request) {
		req := readRichRequest(t, r)
		if req.Thread != 5 || req.Keyboard == nil || req.Keyboard.InlineKeyboard[0][0].CallbackData != "safe" {
			t.Errorf("lost routing or keyboard: %+v", req)
		}
		method := path.Base(r.URL.Path)
		switch calls.Add(1) {
		case 1:
			if method != "sendRichMessage" || req.Reply["message_id"] != 9 {
				t.Errorf("initial: %s %+v", method, req)
			}
			fmt.Fprint(w, `{"ok":false,"error_code":400,"description":"Bad Request: reply message not found"}`)
		case 2:
			if method != "sendRichMessage" || req.Reply != nil {
				t.Errorf("reply fallback: %s %+v", method, req)
			}
			fmt.Fprint(w, `{"ok":false,"error_code":400,"description":"Bad Request: can't parse rich message"}`)
		case 3:
			if method != "sendMessage" || req.Reply != nil || req.Rich != nil || req.Text == nil || *req.Text != body {
				t.Errorf("downgrade lost body or exposed folded metadata: %s %+v", method, req)
			}
			fmt.Fprint(w, `{"ok":true,"result":{"message_id":42}}`)
		default:
			t.Error("extra request")
		}
	})
	message, err := client.SendRich(context.Background(), 3, 5, body, SendOptions{
		Header: RichHeader("summary", strings.Repeat("detail", 500), "H"), ReplyToMessageID: 9,
		Keyboard: &Keyboard{InlineKeyboard: [][]Button{{{Text: "ok", CallbackData: "safe"}}}},
	})
	if err != nil || message.MessageID != 42 {
		t.Fatalf("send: %+v %v", message, err)
	}
}

func TestRichSendNeverRetriesAmbiguousOrUnrelatedErrors(t *testing.T) {
	for _, response := range []string{
		`{"error_code":400,"description":"Bad Request: can't parse rich message"}`,
		`{"error_code":400,"description":"Bad Request: reply message not found"}`,
		`{"ok":false,"error_code":429,"description":"Too Many Requests","parameters":{"retry_after":3}}`,
		`{"ok":false,"error_code":400,"description":"Bad Request: message thread not found"}`,
		`{"ok":false,"error_code":500,"description":"Internal Server Error"}`,
		`{"ok":true,"result":null}`,
	} {
		var calls atomic.Int32
		client := localClient(t, func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			fmt.Fprint(w, response)
		})
		_, err := client.SendRich(context.Background(), 3, 5, "# heading", SendOptions{ReplyToMessageID: 9})
		if err == nil || calls.Load() != 1 {
			t.Errorf("response %s: err=%v calls=%d", response, err, calls.Load())
		}
	}
}

func TestRichChatAndHeaderEdit(t *testing.T) {
	var calls atomic.Int32
	client := localClient(t, func(w http.ResponseWriter, r *http.Request) {
		req := readRichRequest(t, r)
		method := path.Base(r.URL.Path)
		if calls.Add(1) == 1 {
			if method != "sendMessage" || req.Rich != nil || req.Text == nil || *req.Text != "hi <b>there</b>" {
				t.Errorf("ordinary chat: %s %+v", method, req)
			}
			fmt.Fprint(w, `{"ok":true,"result":{"message_id":12}}`)
			return
		}
		if method != "editMessageText" || req.Text != nil || req.Keyboard == nil || !strings.HasPrefix(req.Rich["html"], "<p>hi <b>there</b></p><details>") {
			t.Errorf("rich edit: %s %+v", method, req)
		}
		fmt.Fprint(w, `{"ok":false,"error_code":400,"description":"Bad Request: message is not modified"}`)
	})
	ctx := context.Background()
	message, err := client.SendRich(ctx, 3, 0, "hi **there**", SendOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := client.EditRich(ctx, 3, message.MessageID, RichHeader("done", "trace", ""), "hi **there**", &Keyboard{}); err != nil || calls.Load() != 2 {
		t.Fatalf("edit: %v, calls=%d", err, calls.Load())
	}
}
