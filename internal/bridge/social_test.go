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
	"omp-telegram/internal/telegram"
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
	} {
		if r, ok := parseSocial([]byte(raw)); ok && b.socialProblem(r, 9) == "" {
			t.Errorf("accepted unsafe request %s", raw)
		}
	}
	voice := socialRequest{Action: "voice", Value: strings.Repeat("文", 500)}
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

func TestSocialReactionTargets(t *testing.T) {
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
	b := &Bridge{cfg: config.Config{PersonalChat: true, AllowedChats: []int64{7}, AllowedUsers: []int64{7}}, tg: telegram.New("test", nil)}
	w := testWorker(t, &worker{ctx: t.Context(), b: b, key: target{chat: 7}})
	in := incoming{msg: &telegram.Message{From: &telegram.User{ID: 8}, MessageID: 42, Chat: telegram.Chat{ID: 7, Type: "private"}, ReplyToMessage: &telegram.Message{MessageID: 31, Chat: telegram.Chat{ID: 7}}}}
	if w.handleSocial(in, "/react", "❤️") {
		t.Fatal("accepted another sender")
	}
	in.msg.From.ID = 7
	if !w.handleSocial(in, "/react", "❤️") {
		t.Fatal("did not handle reply reaction")
	}
	w.background.Wait()
	w.owner, w.activeReplyTo = 7, 42
	w.hostSocial(nil, rpcEvent{ID: "id", Arguments: json.RawMessage(`{"action":"react","value":"❤️"}`)})
	w.background.Wait()
	if result := <-w.sendResults; result.err != nil {
		t.Fatal(result.err)
	}
	if len(ids) != 2 || ids[0] != 31 || ids[1] != 42 {
		t.Fatalf("reaction targets = %v, want quoted message then active user message", ids)
	}
}
