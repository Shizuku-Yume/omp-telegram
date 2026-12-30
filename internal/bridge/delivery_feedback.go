package bridge

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"omp-telegram/internal/store"
	"omp-telegram/internal/telegram"
)

// Only the latest non-spoiler body can be searched, never media paths.
func letterBody(blocks []telegram.LetterBlock) string {
	var body strings.Builder
	inline := false
	for _, block := range blocks {
		next := false
		switch block.Kind {
		case "plain", "mark", "sub", "sup", "emoji":
			next = true
		}
		if body.Len() != 0 && !(inline && next) {
			body.WriteByte('\n')
		}
		inline = next
		if block.Kind == "spoiler" {
			continue
		}
		if block.Title != "" {
			body.WriteString(block.Title)
			body.WriteByte('\n')
		}
		body.WriteString(block.Text)
	}
	return strings.TrimSpace(body.String())
}

func deliveryState(err error) string {
	if err == nil {
		return "confirmed"
	}
	if telegram.DeliveryUncertain(err) {
		return "uncertain"
	}
	return "rejected"
}

func (b *Bridge) receipt(key target, r store.DeliveryReceipt) {
	if !b.personalChat(key.chat, key.thread) {
		return
	}
	if err := b.db.SaveReceipt(b.bot.ID, key.chat, key.thread, r); err != nil {
		b.referenceFailure()
	}
}

func (b *Bridge) recordLetterReceipt(key target, req socialRequest, ids []string, m telegram.Message, err error) {
	r := store.DeliveryReceipt{ID: m.MessageID, Action: req.Action, Status: deliveryState(err), Effect: req.Effect, Emoji: ids}
	if err == nil {
		r.EffectReturned = req.Effect != "" && m.EffectID == telegram.EffectID(req.Effect)
		if len(m.RichMessage) > 0 {
			r.Format = "rich"
		} else if m.Text != "" {
			r.Format = "text"
		}
		// Record only actual custom-emoji entities, never matches in visible text.
		if len(ids) > 0 && len(m.RichMessage) > 0 {
			var body any
			var visit func(any)
			visit = func(v any) {
				switch x := v.(type) {
				case []any:
					for _, a := range x {
						visit(a)
					}
				case map[string]any:
					if id, ok := x["custom_emoji_id"].(string); ok && x["type"] == "custom_emoji" && slices.Contains(ids, id) && !slices.Contains(r.EmojiReturned, id) {
						r.EmojiReturned = append(r.EmojiReturned, id)
					}
					for _, a := range x {
						visit(a)
					}
				}
			}
			if json.Unmarshal(m.RichMessage, &body) == nil {
				visit(body)
			}
		}
	}
	b.receipt(key, r)
}

func (b *Bridge) changePin(ctx context.Context, key target, r socialRequest) (string, error) {
	remove := r.Action == "unpin"
	id, err := b.db.PinTarget(ctx, b.bot.ID, key.chat, key.thread, r.Ref, remove)
	if err != nil {
		return b.local("Select your own message in this topic. Only your recorded pins can be removed.", "请选本话题自己的消息, 只能取消自己置顶过的消息."), err
	}
	err = b.tg.ChangePin(ctx, key.chat, id, remove)
	b.receipt(key, store.DeliveryReceipt{ID: id, Action: r.Action, Status: deliveryState(err)})
	if err != nil {
		return "", err
	}
	finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if e := b.db.RecordPin(finish, r.Ref, remove); e != nil {
		b.referenceFailure()
		return b.local("Pin change confirmed; local index unavailable. Do not repeat.", "置顶操作已成功, 但索引未更新, 不要重复操作."), nil
	}
	return b.local("Updated the selected pin.", "已更新选中消息的置顶状态."), nil
}

func (b *Bridge) sendSequence(ctx context.Context, key target, workspace string, items []personalItem) (string, error) {
	for i, part := range items {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		r := socialRequest{Action: part.Kind, Value: part.Value}
		var err error
		switch part.Kind {
		case "photo":
			r.Action = "compose"
			r.Value = ""
			r.Blocks = []telegram.LetterBlock{{Kind: "photo", Path: part.Path, Text: part.Value}}
			_, err = b.deliverLetter(ctx, key, workspace, r)
		case "voice":
			err = b.sendLongVoice(ctx, key, 0, r)
		default:
			err = b.sendSocial(ctx, key, 0, r)
		}
		if err != nil {
			return fmt.Sprintf(b.local("%d items confirmed. Stopped at item %d; do not replay this sequence.", "已确认前 %d 项, 第 %d 项未能确认, 后续未发. 不要重发整组."), i, i+1), err
		}
	}
	return b.local("Sequence delivered in order.", "已按顺序送达."), nil
}
