package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
)

// Keep this envelope exclusively in the outbox header. User-controlled body
// text is never decoded, even if it happens to start with the same marker.
const richHeaderPrefix = "\x1eomp-rich-v1:"

type richHeader struct {
	Summary string `json:"summary"`
	Details string `json:"details"`
	Normal  string `json:"normal"`
}

// RichHeader adds a plain-text disclosure to an independent Markdown header.
func RichHeader(summary, details, normalHeader string) string {
	if summary == "" && details == "" {
		return normalHeader
	}
	data, _ := json.Marshal(richHeader{summary, details, normalHeader})
	return richHeaderPrefix + string(data)
}

// RefreshHeader keeps the disclosure when an asynchronous quota sample arrives.
func RefreshHeader(original, normal string) string {
	if !strings.HasPrefix(original, richHeaderPrefix) {
		return normal
	}
	h := decodeRichHeader(original)
	return RichHeader(h.Summary, h.Details, normal)
}

func decodeRichHeader(header string) richHeader {
	data, ok := strings.CutPrefix(header, richHeaderPrefix)
	if !ok {
		return richHeader{Normal: header}
	}
	var h richHeader
	if json.Unmarshal([]byte(data), &h) != nil {
		// Never display a damaged internal envelope as user-facing text.
		return richHeader{}
	}
	return h
}

// Only a definitive rejection of the method or content permits a downgrade.
// In particular, a missing endpoint must not be inferred from a proxy's 404.
func richRejected(err error) bool {
	var api *APIError
	if DeliveryUncertain(err) || !errors.As(err, &api) {
		return false
	}
	desc := strings.TrimPrefix(strings.ToLower(api.Description), "bad request: ")
	if api.Code == http.StatusNotFound {
		return desc == "not found" || desc == "method not found"
	}
	if api.Code != http.StatusBadRequest {
		return false
	}
	if parseEntitiesError(err) {
		return true
	}
	for _, reason := range []string{
		"method not found", "method is not available", "unsupported method",
		"can't parse rich", "can't parse inputrichmessage", "can't parse html",
		"rich messages are not supported", "rich message is not supported", "rich message is invalid",
		"rich message is too long", "rich_message_invalid", "rich_message_too_long",
		"unsupported rich", "invalid rich", "text must be non-empty",
		"message is too long", "message text is empty", "too many blocks",
	} {
		if strings.HasPrefix(desc, reason) {
			return true
		}
	}
	return false
}

// A plain message cannot keep a folded status out of the body.
func (h richHeader) plainHeader() string {
	if h.Details != "" {
		return ""
	}
	return h.Normal
}

// SendRich accepts one ordinary-sized outbox part. Keep the same reply,
// keyboard and split boundaries on downgrade; the trace is optional, not body.
func (c *Client) SendRich(ctx context.Context, chatID, threadID int64, text string, options SendOptions) (Message, error) {
	h := decodeRichHeader(options.Header)
	options.Header = h.plainHeader()
	rich := renderRich(h, text)
	if rich == nil {
		m, err := c.Send(ctx, chatID, threadID, text, options)
		m.WireFormat = "text"
		return m, err
	}
	message, err := sendWithReplyFallback(c.logger, chatID, threadID, options, func(opts SendOptions) (Message, error) {
		// A deleted reply target must stay dropped if we later downgrade.
		options.ReplyToMessageID = opts.ReplyToMessageID
		fields := map[string]any{"chat_id": chatID, "rich_message": rich}
		if threadID != 0 {
			fields["message_thread_id"] = threadID
		}
		if opts.ReplyToMessageID != 0 {
			fields["reply_parameters"] = map[string]int64{"message_id": opts.ReplyToMessageID}
		}
		switch {
		case opts.Keyboard != nil:
			fields["reply_markup"] = compactKeyboard(opts.Keyboard)
		case opts.ForceReply != nil:
			fields["reply_markup"] = opts.ForceReply
		case opts.RemoveKeyboard != nil:
			fields["reply_markup"] = opts.RemoveKeyboard
		}
		var message Message
		err := c.call(ctx, "sendRichMessage", fields, &message, false)
		return message, err
	})
	if richRejected(err) {
		m, e := c.Send(ctx, chatID, threadID, text, options)
		m.WireFormat = "rich_to_text"
		return m, e
	}
	message.WireFormat = "rich"
	return message, err
}

// EditRich replaces the whole message, including any previous disclosure.
func (c *Client) EditRich(ctx context.Context, chatID, messageID int64, header, text string, keyboard *Keyboard) error {
	h := decodeRichHeader(header)
	if rich := renderRich(h, text); rich != nil {
		fields := map[string]any{"chat_id": chatID, "message_id": messageID, "rich_message": rich}
		if keyboard != nil {
			fields["reply_markup"] = compactKeyboard(keyboard)
		}
		err := c.call(ctx, "editMessageText", fields, nil, false)
		var api *APIError
		if !DeliveryUncertain(err) && errors.As(err, &api) && api.Code == http.StatusBadRequest && strings.Contains(strings.ToLower(api.Description), "message is not modified") {
			return nil
		}
		if !richRejected(err) {
			return err
		}
	}
	return c.EditWithHeader(ctx, chatID, messageID, h.plainHeader(), text, keyboard)
}

// SendDraft updates an ephemeral preview only. An empty draft requests the
// native thinking indicator, not an empty rich message or a permanent send.
func (c *Client) SendDraft(ctx context.Context, chatID, threadID, draftID int64, header, text string) error {
	fields := map[string]any{"chat_id": chatID, "draft_id": draftID, "can_stop": true}
	if threadID != 0 {
		fields["message_thread_id"] = threadID
	}
	h := decodeRichHeader(header)
	if rich := renderRich(h, text); rich != nil {
		fields["rich_message"] = rich
		err := c.call(ctx, "sendRichMessageDraft", fields, nil, false)
		if !richRejected(err) {
			return err
		}
		delete(fields, "rich_message")
	}
	// Activity stays literal even when the rich endpoint is unavailable.
	markup := ConvertMarkdownWithHeader(h.Normal, text)
	if h.Summary != "" {
		markup = escapeHTML(h.Summary) + "\n" + markup
	}
	if markup == "" {
		fields["text"] = ""
	} else if renderedUTF16Len(markup) > MaxMessageUTF16 {
		fields["text"] = clipUnits(plainHTMLText(markup), MaxMessageUTF16)
	} else {
		fields["text"] = markup
		fields["parse_mode"] = "HTML"
	}
	err := c.call(ctx, "sendMessageDraft", fields, nil, false)
	if fields["parse_mode"] != nil && !DeliveryUncertain(err) && parseEntitiesError(err) {
		delete(fields, "parse_mode")
		fields["text"] = plainHTMLText(markup)
		err = c.call(ctx, "sendMessageDraft", fields, nil, false)
	}
	return err
}
