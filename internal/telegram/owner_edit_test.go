package telegram

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"
)

func TestOwnerEditPollingOptIn(t *testing.T) {
	for _, personal := range []bool{true, false} {
		c := localClient(t, func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				Allowed []string `json:"allowed_updates"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || slices.Contains(req.Allowed, "edited_message") != personal {
				t.Errorf("allowed updates: %+v", req.Allowed)
			}
			fmt.Fprint(w, `{"ok":true,"result":[{"update_id":8,"edited_message":{"message_id":5,"edit_date":123,"text":"/stop"}}]}`)
		})
		updates, err := c.GetUpdates(t.Context(), 0, personal)
		if err != nil || len(updates) != 1 || updates[0].Message != nil || updates[0].EditedMessage == nil || updates[0].EditedMessage.EditDate != 123 {
			t.Fatalf("edited message was lost or routed as new input: %+v %v", updates, err)
		}
	}
}
