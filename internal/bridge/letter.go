package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"time"

	"omp-telegram/internal/media"
	"omp-telegram/internal/telegram"
)

func (b *Bridge) deliverLetter(ctx context.Context, key target, workspace string, r socialRequest) (string, error) {
	if r.Action == "emojis" {
		choices, err := b.tg.CustomEmoji(ctx, nil)
		if err != nil {
			return b.local("Emoji list unavailable. Nothing sent.", "暂无可用的表情目录, 没有发送消息."), err
		}
		data, _ := json.Marshal(choices)
		return string(data), nil
	}
	blocks := r.Blocks
	if r.Value != "" {
		blocks = []telegram.LetterBlock{{Kind: "text", Text: r.Value}}
	}
	var ids []string
	for _, block := range blocks {
		if block.Kind == "emoji" && !slices.Contains(ids, block.ID) {
			ids = append(ids, block.ID)
		}
	}
	if len(ids) > 0 {
		// Fetch alternatives from Telegram, not the model. Lookup is not proof
		// that the bot may use these stickers in an outgoing message.
		alts, err := b.tg.CustomEmoji(ctx, ids)
		if err != nil {
			return b.local("Cannot verify custom emoji. Nothing sent.", "无法核实自定义表情, 没有发送消息."), err
		}
		for i, block := range blocks {
			if block.Kind == "emoji" {
				alt := alts[block.ID]
				if alt == "" || block.Text != "" && block.Text != alt {
					return b.local("Use an ID from emojis and omit its text.", "请用 emojis 里的 ID, 不必填替代文字."), errors.New("custom emoji mismatch")
				}
				blocks[i].Text = alt
			}
		}
	}
	html, err := telegram.LetterHTML(blocks)
	if err != nil {
		return b.local("Invalid message blocks. Nothing sent.", "图文块的字段或长度有误, 没有发送消息."), err
	}
	var photos []telegram.AlbumPart
	for _, block := range blocks {
		if block.Kind != "photo" {
			continue
		}
		file, err := media.PersonalSnapshot(ctx, workspace, filepath.Join(b.cfg.DataDir, "attachments", "outbox"), block.Path, "photo", "")
		if err != nil {
			return b.local("Choose a shareable workspace photo. Nothing sent.", "请选择工作区内可分享的图片, 没有发送消息."), err
		}
		defer os.Remove(file.Path)
		photos = append(photos, telegram.AlbumPart{Kind: file.Kind, Name: file.Name, Path: file.Path})
	}
	if r.Action == "edit" {
		id, err := b.db.BeginPersonalEdit(ctx, b.bot.ID, key.chat, key.thread, r.Ref)
		if err != nil {
			return b.local("Use an editable assistant_text reference in this topic.", "只能更改同话题中可编辑的 assistant_text, 请用 find 确认目标."), err
		}
		msg, err := b.tg.EditLetter(ctx, key.chat, id, html, photos)
		var replacement *string
		if err == nil {
			body := letterBody(blocks)
			replacement = &body
		}
		// A cancelled HTTP request still has to release its durable claim.
		finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if e := b.db.FinishPersonalEdit(finish, b.bot.ID, key.chat, key.thread, id, err == nil || telegram.DeliveryUncertain(err), replacement); e != nil {
			b.referenceFailure()
		}
		b.recordLetterReceipt(key, r, ids, msg, err)
		if err != nil {
			return b.letterFailure(err), err
		}
		return b.local("Edited the original message in place.", "已原地更新, 没有另发消息."), nil
	}
	msg, err := b.tg.SendLetter(ctx, key.chat, key.thread, html, telegram.EffectID(r.Effect), photos)
	b.recordLetterReceipt(key, r, ids, msg, err)
	b.qualityDirect(key, err)
	if err != nil {
		return b.letterFailure(err), err
	}
	b.recordDirectReference(key, msg, "assistant_text")
	if e := b.db.SaveLetter(b.bot.ID, key.chat, key.thread, msg.MessageID, letterBody(blocks)); e != nil {
		b.referenceFailure()
	}
	return "", nil
}

func (b *Bridge) letterFailure(err error) string {
	if telegram.DeliveryUncertain(err) {
		return b.local("Telegram result unknown. Do not resend or repeat hidden content.", "无法确认 Telegram 处理结果, 不要重发或复述隐藏内容.")
	}
	return b.local("Telegram refused this update. Check the target, formatting or permissions. Do not repeat hidden content.", "Telegram 未接受本次操作. 请检查目标、格式或表情权限, 不要明文复述隐藏内容.")
}
