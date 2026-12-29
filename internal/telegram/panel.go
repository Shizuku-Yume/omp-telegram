package telegram

import "context"

// EditReminder preserves the literal reminder and retires its action buttons.
func (c *Client) EditReminder(ctx context.Context, chat, message int64, text string) error {
	return c.call(ctx, "editMessageText", map[string]any{"chat_id": chat, "message_id": message, "text": text, "link_preview_options": map[string]bool{"is_disabled": true}, "reply_markup": Keyboard{InlineKeyboard: [][]Button{}}}, nil, false)
}

func panelButton(url, button string) map[string]any {
	return map[string]any{"text": button, "web_app": map[string]string{"url": url}}
}

// ConfigurePanel replaces the owner's command browser with a signed Web App
// launch. Remove the fallback scopes previously published by the bridge too.
func (c *Client) ConfigurePanel(ctx context.Context, chat int64, url, button string) error {
	menu := panelButton(url, button)
	menu["type"] = "web_app"
	if err := c.call(ctx, "setChatMenuButton", map[string]any{"chat_id": chat, "menu_button": menu}, nil, true); err != nil {
		return err
	}
	for _, scope := range []map[string]any{{"type": "chat", "chat_id": chat}, {"type": "default"}} {
		for _, language := range []string{"", "zh"} {
			if err := c.call(ctx, "deleteMyCommands", map[string]any{"scope": scope, "language_code": language}, nil, true); err != nil {
				return err
			}
		}
	}
	return nil
}

// Explicit /panel fallback for clients without a visible menu button. Inline
// launches carry signed initData; reply-keyboard launches do not.
func (c *Client) SendPanel(ctx context.Context, chat, thread int64, url, title, button string) error {
	fields := map[string]any{"chat_id": chat, "text": title, "reply_markup": map[string]any{
		"inline_keyboard": [][]any{{panelButton(url, button)}},
	}}
	if thread != 0 {
		fields["message_thread_id"] = thread
	}
	var result Message
	return c.call(ctx, "sendMessage", fields, &result, false)
}
