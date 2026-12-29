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
	"omp-telegram/internal/telegram"
)

const socialTool = "telegram_social"

var stickerName = regexp.MustCompile(`^[\p{L}\p{N}_-]{1,64}$`)

func (w *worker) telegramTools() []map[string]any {
	if !w.personal() {
		return telegramSendTools
	}
	actions := []string{"react"}
	if w.b.cfg.ProgressMode != "off" {
		actions = append(actions, "progress")
	}
	if w.b.cfg.SpeechCommand != "" {
		actions = append(actions, "voice")
	}
	if w.b.cfg.StickerDir != "" {
		actions = append(actions, "sticker", "stickers")
	}
	return append(telegramSendTools, map[string]any{
		"name": socialTool, "label": "Telegram personal reply", "loadMode": "essential",
		"description": "Choose how to reply in this private chat. react: one standard emoji on the current message. voice: speak up to 500 characters. sticker: send one sticker by name. stickers: list names. progress: show live progress for this task only when useful. Use only available actions. A sent reply needs no text echo; do not retry an uncertain send.",
		"parameters": map[string]any{"type": "object", "properties": map[string]any{
			"action": map[string]any{"type": "string", "enum": actions},
			"value":  map[string]any{"type": "string", "description": "Emoji, spoken text, or sticker name. Omit for stickers and progress."},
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
	case "progress":
		if b.cfg.ProgressMode == "off" || r.Value != "" {
			return "Progress must be enabled and takes no value."
		}
	case "voice":
		if b.cfg.SpeechCommand == "" {
			return b.local("Voice is not configured.", "尚未配置语音.")
		}
		if r.Value == "" || utf8.RuneCountInString(r.Value) > 500 {
			return "Provide 1 to 500 characters of speech."
		}
	case "stickers", "sticker":
		if b.cfg.StickerDir == "" {
			return b.local("Stickers are not configured.", "尚未配置贴纸.")
		}
		if r.Action == "sticker" && !stickerName.MatchString(r.Value) || r.Action == "stickers" && r.Value != "" {
			return "Use stickers without a value to list names, then sticker with one name."
		}
	case "react":
		if messageID <= 0 || telegram.StandardReaction(r.Value) == "" {
			return "A reaction needs a current message and one standard Telegram emoji."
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
	switch r.Action {
	case "progress":
		w.showProgress = true
		w.sendHostResult(client, event.ID, "Progress enabled for this task.", false)
		return
	case "stickers":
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
	w.assistantDelivery.socialSent = true
	w.sendHostResult(result.client, result.id, "Sent to the current Telegram chat.", false)
}
