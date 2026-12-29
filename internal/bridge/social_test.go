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
