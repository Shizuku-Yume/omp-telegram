package bridge

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"omp-telegram/internal/config"
)

func TestSocialRequestBoundaries(t *testing.T) {
	b := &Bridge{cfg: config.Config{SpeechCommand: "/bin/false", StickerDir: t.TempDir()}}
	for _, raw := range []string{
		`{"action":"react","value":"👍","message_id":9}`,
		`{"action":"voice","value":"hi","chat_id":8}`,
		`{"action":"sticker","value":"ok"} {}`,
		`{"action":"sticker","value":"../secret"}`,
		`{"action":"sticker","value":"/tmp/secret"}`,
		`{"action":"react","value":"👍👍"}`,
		`{"action":"react","value":"paid"}`,
		`{"action":"delete"}`,
		`{"action":"progress"}`,
	} {
		if r, ok := parseSocial([]byte(raw)); ok && b.socialProblem(r, 9) == "" {
			t.Errorf("accepted unsafe request %s", raw)
		}
	}
	voice := socialRequest{Action: "voice", Value: strings.Repeat("文", 4000)}
	if b.socialProblem(voice, 9) != "" {
		t.Fatal("voice limit counted bytes instead of characters")
	}
	voice.Value += "文"
	if b.socialProblem(voice, 9) == "" {
		t.Fatal("accepted overlong voice")
	}
	path := filepath.Join(b.cfg.StickerDir, "开心.webp")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path, filepath.Join(b.cfg.StickerDir, "other.webp")); err != nil {
		t.Fatal(err)
	}
	if got := b.stickerList(); got != "开心" {
		t.Fatalf("listed unsafe sticker: %q", got)
	}
}

func personalTask(t *testing.T) *worker {
	w := fenceWorker(t)
	w.key = target{chat: 7}
	w.b.cfg.PersonalChat = true
	w.b.cfg.AllowedUsers, w.b.cfg.AllowedChats = []int64{7}, []int64{7}
	return w
}

func TestSocialDeliberateQuote(t *testing.T) {
	for _, targetMessage := range []string{"current", "earlier"} {
		t.Run(targetMessage, func(t *testing.T) {
			w, f, _ := setupWorkspaceWorker(t)
			w.key = target{chat: 7, thread: 12}
			w.b.cfg.PersonalChat = true
			w.b.cfg.AllowedUsers, w.b.cfg.AllowedChats = []int64{7}, []int64{7}
			w.b.cfg.QueueCapacity = 4
			previous := topicPersonalInput(t, w, 1, "晚霞")
			q := queued{id: previous.id, user: 7, replyTo: previous.msg.MessageID, kind: queuedPrompt}
			if !w.submit(q) {
				t.Fatal("could not submit previous message")
			}
			w.admitReferences(q)
			requireStoreOK(t, w.b.db.Mark(q.id, "done"))
			current := topicPersonalInput(t, w, 2, "wait")
			w.handle(current)
			w.dispatch()
			nativeUntil(t, w, func() bool { return w.active == current.id && w.pendingSubmission == nil })
			args := map[string]string{"action": "reply", "value": "就是这句."}
			want := float64(current.msg.MessageID)
			if targetMessage == "earlier" {
				refs, err := w.b.db.FindReferences(w.ctx, w.b.bot.ID, 7, 12, "text", "晚霞")
				requireStoreOK(t, err)
				if len(refs) != 1 {
					t.Fatalf("previous message not uniquely searchable: %+v", refs)
				}
				args["ref"] = refs[0].Ref
				want = float64(previous.msg.MessageID)
			}
			fenceBatch(t, w, "quote", socialTool)
			fenceEvent(t, w, map[string]any{"type": "host_tool_call", "id": "request-1", "toolCallId": "quote", "toolName": socialTool, "arguments": args})
			w.preparedSend(fencePrepare(t, w))
			w.event([]byte(`{"type":"agent_end","messages":[{"role":"assistant","stopReason":"stop","content":[]}]}`))
			nativeUntil(t, w, func() bool { return queueState(t, w, current.id) == "done" })
			deliverReplies(t, w)
			f.mu.Lock()
			defer f.mu.Unlock()
			if len(f.messages) != 1 || f.messages[0]["text"] != args["value"] || sentReplyTarget(f.messages[0]) != want || f.messages[0]["message_thread_id"] != float64(12) {
				t.Fatalf("expected only the selected quote of %v: %+v", want, f.messages)
			}
		})
	}
}

func TestSocialReactionTargets(t *testing.T) {
	w := personalTask(t)
	w.key.thread = 11
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	var ids []int64
	http.DefaultTransport = logTestTransport(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		var request struct {
			Chat     int64                          `json:"chat_id"`
			Message  int64                          `json:"message_id"`
			Reaction []struct{ Type, Emoji string } `json:"reaction"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			return nil, err
		}
		if filepath.Base(r.URL.Path) != "setMessageReaction" || request.Chat != 7 || len(request.Reaction) != 1 || request.Reaction[0].Type != "emoji" || request.Reaction[0].Emoji != "❤" {
			t.Errorf("unexpected reaction: %+v", request)
		}
		ids = append(ids, request.Message)
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"ok":true,"result":true}`))}, nil
	})
	w.activeReplyTo = 42
	fenceBatch(t, w, "react", socialTool)
	w.event([]byte(`{"type":"host_tool_call","id":"request-1","toolCallId":"react","toolName":"telegram_social","arguments":{"action":"react","value":"❤️"}}`))
	w.preparedSend(fencePrepare(t, w))
	if len(ids) != 1 || ids[0] != 42 {
		t.Fatalf("reaction targets = %v, want only the active message", ids)
	}
	w.event([]byte(`{"type":"agent_end","messages":[{"role":"assistant","stopReason":"stop","content":[]}]}`))
	var extras int
	requireStoreOK(t, w.b.db.DB.QueryRow("SELECT count(*) FROM outbox WHERE inbox_id=99").Scan(&extras))
	if queueState(t, w, 99) != "done" || extras != 0 {
		t.Fatalf("confirmed reaction triggered a text receipt or failure, extra messages: %d", extras)
	}
	w.background.Wait()
}
