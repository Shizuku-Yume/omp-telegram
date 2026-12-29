package telegram

import (
	"context"
	"errors"
)

// WidgetQuery deliberately omits wallet payloads and viewer metadata.
type WidgetQuery struct {
	ID              string `json:"id"`
	From            User   `json:"from"`
	Chat            Chat   `json:"chat"`
	MessageID       int64  `json:"message_id"`
	InlineMessageID string `json:"inline_message_id,omitempty"`
	WidgetID        string `json:"widget_id,omitempty"`
	Type            struct {
		Type string `json:"type"`
	} `json:"type"`
	Data string `json:"data"`
}

func (c *Client) SendWidget(ctx context.Context, chat int64, html, caption string) (int64, error) {
	var m Message
	err := c.call(ctx, "sendWidget", map[string]any{
		"chat_id": chat, "html": html, "caption": caption, "allow_queries": true, "disable_notification": true,
	}, &m, false)
	if err != nil {
		return 0, err
	}
	if m.Chat.ID != chat || m.Chat.Type != "private" || m.MessageID <= 0 {
		return 0, errors.New("telegram: missing private widget receipt")
	}
	return m.MessageID, nil
}

func (c *Client) AnswerWidget(ctx context.Context, id, data string) error {
	return c.call(ctx, "answerWidgetQuery", map[string]string{"widget_query_id": id, "data": data}, nil, true)
}

func (c *Client) EditWidget(ctx context.Context, chat, message int64, data string) error {
	return c.call(ctx, "editMessageWidgetData", map[string]any{"chat_id": chat, "message_id": message, "chat_data": data}, nil, true)
}
