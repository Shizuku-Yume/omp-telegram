package telegram

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
)

func TestSelectedOriginalDoesNotFallBack(t *testing.T) {
	var sends atomic.Int32
	c := localClient(t, func(w http.ResponseWriter, r *http.Request) {
		sends.Add(1)
		var req struct {
			Chat   int64 `json:"chat_id"`
			Thread int64 `json:"message_thread_id"`
			Reply  struct {
				Message int64 `json:"message_id"`
			} `json:"reply_parameters"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Chat != 7 || req.Thread != 5 || req.Reply.Message != 8 {
			t.Errorf("lost reply target: %+v", req)
		}
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"ok":false,"error_code":400,"description":"Bad Request: message to be replied not found"}`)
	})
	_, err := c.Send(t.Context(), 7, 5, "hello", SendOptions{ReplyToMessageID: 8, RequireReply: true})
	if err == nil || sends.Load() != 1 {
		t.Fatalf("missing original: %v, sends=%d", err, sends.Load())
	}
}

func TestReactionPollingOptIn(t *testing.T) {
	for _, personal := range []bool{true, false} {
		c := localClient(t, func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				Allowed []string `json:"allowed_updates"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || slices.Contains(req.Allowed, "message_reaction") != personal {
				t.Errorf("allowed updates: %+v", req.Allowed)
			}
			fmt.Fprint(w, `{"ok":true,"result":[{"update_id":7,"message_reaction":{"user":{"id":7},"message_id":5,"new_reaction":[]}}]}`)
		})
		updates, err := c.GetUpdates(t.Context(), 0, personal)
		if err != nil || len(updates) != 1 || updates[0].MessageReaction == nil || updates[0].MessageReaction.NewReaction == nil {
			t.Fatalf("lost removal update: %+v %v", updates, err)
		}
	}
}
