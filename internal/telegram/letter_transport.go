package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
)

// ChangePin always selects one exact private message; never unpin the latest implicitly.
func (c *Client) ChangePin(ctx context.Context, chat, id int64, remove bool) error {
	if chat <= 0 || id <= 0 {
		return errors.New("invalid pin target")
	}
	fields := map[string]any{"chat_id": chat, "message_id": id}
	method := "unpinChatMessage"
	if !remove {
		method = "pinChatMessage"
		fields["disable_notification"] = true
	}
	var ok bool
	if err := c.call(ctx, method, fields, &ok, false); err != nil {
		return err
	}
	if !ok {
		return errors.New("unconfirmed pin")
	}
	return nil
}

// SendLetter submits the complete rendered letter once, without a plain-text fallback.
func (c *Client) SendLetter(ctx context.Context, chat, thread int64, html, effect string, photos []AlbumPart) (Message, error) {
	fields := map[string]any{"chat_id": chat}
	if thread != 0 {
		fields["message_thread_id"] = thread
	}
	if effect != "" {
		fields["message_effect_id"] = effect
	}
	var sent Message
	if err := c.letter(ctx, "sendRichMessage", fields, html, photos, &sent); err != nil {
		return Message{}, letterError(err)
	}
	if sent.Chat.ID != chat || sent.MessageThreadID != thread || sent.MessageID <= 0 {
		return Message{}, deliveryFailure(errors.New("telegram: unverified letter receipt"), true)
	}
	return sent, nil
}

// EditLetter replaces a non-inline message, including all embedded media.
func (c *Client) EditLetter(ctx context.Context, chat, messageID int64, html string, photos []AlbumPart) (Message, error) {
	fields := map[string]any{"chat_id": chat, "message_id": messageID}
	var edited Message
	if err := c.letter(ctx, "editMessageText", fields, html, photos, &edited); err != nil {
		var api *APIError
		if !DeliveryUncertain(err) && errors.As(err, &api) && api.Code == http.StatusBadRequest && strings.Contains(strings.ToLower(api.Description), "message is not modified") {
			return Message{MessageID: messageID, Chat: Chat{ID: chat}}, nil
		}
		return Message{}, letterError(err)
	}
	if edited.Chat.ID != chat || edited.MessageID != messageID {
		return Message{}, deliveryFailure(errors.New("telegram: unverified letter edit"), true)
	}
	return edited, nil
}

func (c *Client) letter(ctx context.Context, method string, fields map[string]any, html string, photos []AlbumPart, result *Message) error {
	if len(photos) > 10 {
		return deliveryFailure(errors.New("telegram: too many letter photos"), false)
	}
	rich := letterPayload(html, len(photos))
	if len(photos) == 0 {
		fields["rich_message"] = rich
		return c.call(ctx, method, fields, result, false)
	}
	for _, part := range photos {
		if part.Kind != "photo" || part.Name == "" {
			return deliveryFailure(errors.New("telegram: invalid letter photo"), false)
		}
	}
	encoded, err := json.Marshal(rich)
	if err != nil {
		return deliveryFailure(errors.New("telegram: cannot encode letter"), false)
	}
	fields["rich_message"] = string(encoded)
	return c.uploadParts(ctx, method, fields, "p", photos, result)
}

func letterPayload(html string, photos int) map[string]any {
	rich := map[string]any{"html": html}
	if photos > 0 {
		media := make([]map[string]any, photos)
		for i := range photos {
			id := "p" + strconv.Itoa(i)
			media[i] = map[string]any{"id": id, "media": map[string]string{"type": "photo", "media": "attach://" + id}}
		}
		rich["media"] = media
	}
	return rich
}

// EffectID resolves the private-chat effect names shared by both send paths.
func EffectID(name string) string {
	return letterEffects[name]
}

var letterEffects = map[string]string{
	"heart": "5159385139981059251", "party": "5046509860389126442", "fire": "5104841245755180586",
	"thumbs_up": "5107584321108051014", "thumbs_down": "5104858069142078462", "poop": "5046589136895476101",
}

// LetterFields is the wire payload for the scheduler's separate delivery seal.
// It does not read paths, accept credentials, choose destinations, or post.
func LetterFields(blocks []LetterBlock, effect string) (map[string]any, error) {
	html, err := LetterHTML(blocks)
	if err != nil {
		return nil, err
	}
	photos := 0
	for _, block := range blocks {
		if block.Kind == "photo" {
			photos++
		}
	}
	fields := map[string]any{"rich_message": letterPayload(html, photos)}
	if effect != "" {
		id := EffectID(effect)
		if id == "" {
			return nil, errors.New("telegram: invalid effect")
		}
		fields["message_effect_id"] = id
	}
	return fields, nil
}

// Telegram may quote private message contents in a rejection. Keep only metadata.
func letterError(err error) error {
	var api *APIError
	if errors.As(err, &api) {
		return deliveryFailure(&APIError{Code: api.Code, RetryAfter: api.RetryAfter, Description: "request rejected"}, DeliveryUncertain(err))
	}
	return err
}

func validStickerID(id string) bool {
	n, err := strconv.ParseUint(id, 10, 64)
	return err == nil && n != 0 && id[0] != '0'
}

// CustomEmoji resolves a set of IDs or lists forum icons for discovery only.
// Presence in the menu does not imply permission to send a custom emoji.
func (c *Client) CustomEmoji(ctx context.Context, ids []string) (map[string]string, error) {
	if len(ids) > 200 {
		return nil, errors.New("telegram: too many custom emoji IDs")
	}
	method := "getForumTopicIconStickers"
	fields := map[string][]string{}
	alts := make(map[string]string, len(ids))
	if len(ids) != 0 {
		for _, id := range ids {
			if !validStickerID(id) {
				return nil, errors.New("telegram: invalid custom emoji ID")
			}
			alts[id] = ""
		}
		method = "getCustomEmojiStickers"
		fields["custom_emoji_ids"] = ids
	}
	var stickers []struct {
		ID    string `json:"custom_emoji_id"`
		Emoji string `json:"emoji"`
	}
	if err := c.call(ctx, method, fields, &stickers, false); err != nil {
		return nil, letterError(err)
	}
	if len(ids) != 0 && len(stickers) != len(alts) {
		return nil, errors.New("telegram: incomplete custom emoji response")
	}
	for _, sticker := range stickers {
		if len(ids) != 0 {
			if alt, wanted := alts[sticker.ID]; !wanted || alt != "" || strings.TrimSpace(sticker.Emoji) == "" {
				return nil, errors.New("telegram: unverified custom emoji response")
			}
		} else if !validStickerID(sticker.ID) || strings.TrimSpace(sticker.Emoji) == "" {
			continue
		}
		alts[sticker.ID] = sticker.Emoji
	}
	return alts, nil
}
