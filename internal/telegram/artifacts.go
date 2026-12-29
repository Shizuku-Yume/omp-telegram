package telegram

import (
	"context"
	"errors"
)

// CopyAttachment has no independent destination. The caller resolves messageID
// from a confirmed attachment in this same owner chat and topic.
func (c *Client) CopyAttachment(ctx context.Context, chat, thread, messageID int64) error {
	if chat <= 0 || thread < 0 || messageID <= 0 {
		return errors.New("telegram: invalid attachment reference")
	}
	fields := map[string]int64{"chat_id": chat, "from_chat_id": chat, "message_id": messageID}
	if thread != 0 {
		fields["message_thread_id"] = thread
	}
	var result struct {
		MessageID int64 `json:"message_id"`
	}
	if err := c.call(ctx, "copyMessage", fields, &result, false); err != nil {
		return err
	}
	if result.MessageID <= 0 {
		return deliveryFailure(errors.New("telegram: unconfirmed attachment copy"), true)
	}
	return nil
}
