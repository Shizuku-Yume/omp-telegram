package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"omp-telegram/internal/media"
	"omp-telegram/internal/omp"
	"omp-telegram/internal/store"
	"omp-telegram/internal/telegram"
)

const socialTool = "telegram_social"

var stickerName = regexp.MustCompile(`^[\p{L}\p{N}_-]{1,64}$`)

func (w *worker) telegramTools() []map[string]any {
	if !w.personal() {
		return telegramSendTools
	}
	actions := []string{"react"}
	if w.b.cfg.SpeechCommand != "" {
		actions = append(actions, "voice")
	}
	if w.b.cfg.StickerDir != "" {
		actions = append(actions, "sticker", "stickers")
	}
	return append(telegramSendTools, map[string]any{
		"name": socialTool, "label": "Telegram personal reply", "loadMode": "essential",
		"description": "Optionally reply in the current private Telegram chat. react: one standard emoji on the current user message. voice: speak up to 500 characters. stickers: list available names. sticker: send one listed name. Only the actions in the schema are enabled. Sends immediately; do not repeat the same content as text or retry an uncertain send.",
		"parameters": map[string]any{"type": "object", "properties": map[string]any{
			"action": map[string]any{"type": "string", "enum": actions},
			"value":  map[string]any{"type": "string", "description": "Emoji, spoken text, or sticker name. Omit for stickers."},
		}, "required": []string{"action"}, "additionalProperties": false},
	})
}

type socialRequest struct {
	Action string `json:"action"`
	Value  string `json:"value"`
}

// Validate again at the host boundary. Neither the chat nor the message ID
// is ever taken from tool arguments.
func (b *Bridge) socialProblem(r socialRequest, messageID int64) string {
	switch r.Action {
	case "voice":
		if b.cfg.SpeechCommand == "" {
			return b.local("Voice is not configured.", "尚未配置语音.")
		}
		if r.Value == "" || utf8.RuneCountInString(r.Value) > 500 {
			return b.local("Use /voice <text> (up to 500 characters), or reply to a bot message with /voice.", "用法: /voice <文本> (最多 500 字), 或回复机器人的文字消息发送 /voice.")
		}
	case "stickers", "sticker":
		if b.cfg.StickerDir == "" {
			return b.local("Stickers are not configured.", "尚未配置贴纸.")
		}
		if r.Action == "sticker" && !stickerName.MatchString(r.Value) || r.Action == "stickers" && r.Value != "" {
			return b.local("Use /sticker to list sticker names.", "用 /sticker 查看贴纸名称.")
		}
	case "react":
		if messageID <= 0 || telegram.StandardReaction(r.Value) == "" {
			return b.local("Reply to a message with /react <one standard Telegram emoji>.", "请回复一条消息并发送 /react <一个 Telegram 支持的表情>.")
		}
	default:
		return "Unsupported Telegram action."
	}
	return ""
}

func (b *Bridge) stickerList() string {
	files, err := os.ReadDir(b.cfg.StickerDir)
	if err != nil {
		return b.local("Cannot read sticker directory.", "无法读取贴纸目录.")
	}
	var names []string
	for _, file := range files {
		name, ok := strings.CutSuffix(file.Name(), ".webp")
		if ok && file.Type().IsRegular() && stickerName.MatchString(name) {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return b.local("No stickers available.", "暂无可用贴纸.")
	}
	return strings.Join(names, ", ")
}

func (w *worker) handleSocial(in incoming, command, args string) bool {
	if !w.personal() || in.msg == nil || in.msg.From == nil || in.msg.From.ID != w.key.chat {
		return false
	}
	r := socialRequest{Value: strings.TrimSpace(args)}
	var messageID int64
	reply := in.msg.ReplyToMessage
	if reply != nil && (reply.Chat.ID != w.key.chat || reply.MessageThreadID != 0) {
		reply = nil
	}
	switch command {
	case "/voice":
		r.Action = "voice"
		if r.Value == "" && reply != nil && reply.From != nil && reply.From.ID == w.b.bot.ID {
			r.Value = strings.TrimSpace(reply.Text)
		}
	case "/sticker":
		r.Action = "sticker"
		if r.Value == "" {
			r.Action = "stickers"
		}
	case "/react":
		r.Action = "react"
		if reply != nil {
			messageID = reply.MessageID
		}
	default:
		return false
	}
	if problem := w.b.socialProblem(r, messageID); problem != "" {
		w.say(problem)
		return true
	}
	if r.Action == "stickers" {
		w.say(w.b.stickerList())
		return true
	}
	if !w.mark(in.id, store.InboxSubmitted) {
		return true
	}
	w.initMedia()
	select {
	case w.b.mediaSlots <- struct{}{}:
	default:
		w.say(w.b.local("Media is busy. Try again shortly.", "媒体处理中, 请稍后再试."))
		return true
	}
	b, chat, parent := w.b, w.key.chat, w.ctx
	w.background.Add(1)
	go func() {
		defer w.background.Done()
		defer func() { <-b.mediaSlots }()
		ctx, cancel := context.WithTimeout(parent, 2*time.Minute)
		defer cancel()
		if err := b.sendSocial(ctx, chat, messageID, r); err != nil && parent.Err() == nil {
			if err := b.db.Enqueue(chat, 0, b.socialFailure()); err != nil {
				b.fail(err)
			}
		}
	}()
	return true
}

func (b *Bridge) sendSocial(ctx context.Context, chat, messageID int64, r socialRequest) error {
	switch r.Action {
	case "voice":
		file, err := os.CreateTemp("", "telegram-voice-*.ogg")
		if err != nil {
			return err
		}
		defer file.Close()
		// Keep no pathname or recoverable spool for a private voice note.
		if err := os.Remove(file.Name()); err != nil {
			return err
		}
		if err := media.RunSpeech(ctx, b.cfg.SpeechCommand, []string{"speak"}, strings.NewReader(r.Value), file, telegram.MaxVoiceBytes); err != nil {
			return err
		}
		return b.tg.SendVoice(ctx, chat, file)
	case "sticker":
		return b.tg.SendSticker(ctx, chat, filepath.Join(b.cfg.StickerDir, r.Value+".webp"))
	case "react":
		return b.tg.SetReaction(ctx, chat, messageID, r.Value)
	default:
		panic("unvalidated Telegram action")
	}
}

func (b *Bridge) socialFailure() string {
	return b.local("Could not confirm Telegram delivery. Check the chat before retrying.", "无法确认 Telegram 是否已送达. 重试前请先查看聊天记录.")
}

func parseSocial(raw json.RawMessage) (socialRequest, bool) {
	var r socialRequest
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&r) != nil || decoder.Decode(new(any)) != io.EOF || r.Action == "" {
		return socialRequest{}, false
	}
	r.Value = strings.TrimSpace(r.Value)
	return r, true
}

// hostSend has already checked the active turn, batch order and request limit.
func (w *worker) hostSocial(client *omp.Client, event rpcEvent) {
	r, ok := parseSocial(event.Arguments)
	if !ok || w.owner != w.key.chat {
		w.sendHostResult(client, event.ID, "Invalid personal reply request.", true)
		return
	}
	if problem := w.b.socialProblem(r, w.activeReplyTo); problem != "" {
		w.sendHostResult(client, event.ID, problem, true)
		return
	}
	if r.Action == "stickers" {
		w.sendHostResult(client, event.ID, w.b.stickerList(), false)
		return
	}
	ctx, cancel := context.WithTimeout(w.ctx, 2*time.Minute)
	w.hostRequests[event.ID] = cancel
	result := sendResult{id: event.ID, client: client, generation: w.binding.Generation, social: true}
	b, chat, messageID := w.b, w.key.chat, w.activeReplyTo
	w.background.Add(1)
	go func() {
		defer w.background.Done()
		defer cancel()
		select {
		case b.mediaSlots <- struct{}{}:
			result.err = b.sendSocial(ctx, chat, messageID, r)
			<-b.mediaSlots
		case <-ctx.Done():
			result.err = ctx.Err()
		}
		select {
		case w.sendResults <- result:
		case <-w.ctx.Done():
		}
	}()
}

func (w *worker) finishSocial(result sendResult) {
	if result.err != nil {
		w.sendHostResult(result.client, result.id, w.b.socialFailure(), true)
		return
	}
	w.sendHostResult(result.client, result.id, "Sent to the current Telegram chat.", false)
}
