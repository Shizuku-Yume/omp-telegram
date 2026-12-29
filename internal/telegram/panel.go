package telegram

import "context"

// Only reply-keyboard Mini Apps can send WebAppData without an HTTP backend.
func (c *Client) SendPanel(ctx context.Context, chat, thread int64, url, title, button string) error {
	fields := map[string]any{"chat_id": chat, "text": title, "reply_markup": map[string]any{
		"resize_keyboard": true, "one_time_keyboard": true,
		"keyboard": [][]any{{map[string]any{"text": button, "web_app": map[string]string{"url": url}}}},
	}}
	if thread != 0 {
		fields["message_thread_id"] = thread
	}
	var result Message
	return c.call(ctx, "sendMessage", fields, &result, false)
}
