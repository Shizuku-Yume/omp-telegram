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
	actions := []string{"react", "find", "reply", "compose", "edit", "emojis", "pin", "unpin", "receipts", "sequence"}
	if w.b.cfg.SpeechCommand != "" {
		actions = append(actions, "voice")
	}
	if w.b.cfg.StickerDir != "" {
		actions = append(actions, "sticker", "stickers")
	}
	return append(telegramSendTools, w.personalMediaSchema(actions))
}

type socialRequest struct {
	Action string                 `json:"action"`
	Value  string                 `json:"value"`
	Ref    string                 `json:"ref"`
	Kind   string                 `json:"kind"`
	Items  []personalItem         `json:"items"`
	Path   string                 `json:"path"`
	Blocks []telegram.LetterBlock `json:"blocks"`
	Effect string                 `json:"effect"`
}

// Validate again at the host boundary. Neither the chat nor the message ID
// is ever taken from tool arguments.
func (b *Bridge) socialProblem(r socialRequest, messageID int64) string {
	if r.Ref != "" && r.Action != "react" && r.Action != "reply" && r.Action != "edit" && r.Action != "pin" && r.Action != "unpin" || len(r.Ref) > 64 || r.Kind != "" && r.Action != "find" ||
		r.Blocks != nil && r.Action != "compose" && r.Action != "edit" || r.Effect != "" && r.Action != "compose" ||
		r.Path != "" && r.Action != "video_note" || r.Items != nil && r.Action != "album" && r.Action != "sequence" {
		return b.local("Unexpected personal reply parameter.", "这个操作不接受这些参数.")
	}
	switch r.Action {
	case "pin", "unpin":
		if r.Ref == "" || r.Value != "" {
			return b.local("Select a reference from find.", "请用 find 选择消息 ref.")
		}
	case "receipts":
		if r.Value != "" {
			return b.local("No value needed.", "不需要 value.")
		}
	case "sequence":
		if r.Value != "" || len(r.Items) < 2 || len(r.Items) > 10 {
			return b.local("Provide 2-10 items.", "请选择 2 到 10 项.")
		}
		for _, part := range r.Items {
			if part.Kind == "photo" && part.Path != "" && utf16Length(part.Value) <= 1024 {
				continue
			}
			if part.Path != "" || (part.Kind != "text" && part.Kind != "sticker" && part.Kind != "voice") || strings.TrimSpace(part.Value) == "" {
				return b.local("Invalid sequence item.", "分条只支持文字、贴纸、语音和照片.")
			}
			if part.Kind == "text" {
				if utf16Length(part.Value) > telegram.MaxMessageUTF16 {
					return b.local("Text item too long.", "单条文字过长.")
				}
				continue
			}
			if problem := b.socialProblem(socialRequest{Action: part.Kind, Value: part.Value}, messageID); problem != "" {
				return problem
			}
		}
	case "compose", "edit":
		if r.Action == "edit" && r.Ref == "" {
			return b.local("Choose one of your own text replies using find.", "请用 find 选择同话题中自己发出的 assistant_text 的 ref.")
		}
		if (r.Value == "") == (r.Blocks == nil) || r.Blocks != nil && (len(r.Blocks) == 0 || len(r.Blocks) > 64) {
			return b.local("Provide text in value or 1-64 blocks, not both.", "只填 value 正文或 1 到 64 个 blocks, 两者选一.")
		}
		if r.Effect != "" && telegram.EffectID(r.Effect) == "" {
			return b.local("Choose a listed effect.", "请选择列表中的特效.")
		}
	case "emojis":
		if r.Value != "" {
			return b.local("List emoji without a value.", "emojis 不需要 value.")
		}
	case "album", "video_note":
		return b.personalMediaProblem(r)
	case "find":
		switch r.Kind {
		case "", "text", "image", "file", "sticker":
		default:
			return b.local("Unknown message type.", "未知的消息类型.")
		}
		if utf8.RuneCountInString(r.Value) > 80 {
			return b.local("Search up to 80 characters.", "查找关键词最多 80 个字.")
		}
	case "reply":
		if messageID <= 0 && r.Ref == "" || r.Value == "" || utf16Length(r.Value) > telegram.MaxMessageUTF16 {
			return b.local("Reply to the current message or a reference from find with one message of text.", "请用一条消息长度内的正文回复当前消息或 find 返回的 ref.")
		}
	case "voice":
		if b.cfg.SpeechCommand == "" {
			return b.local("Voice is not configured.", "尚未配置语音.")
		}
		if r.Value == "" || utf8.RuneCountInString(r.Value) > 4000 {
			return b.local("Provide 1 to 4000 characters of speech.", "语音内容应为 1 到 4000 个字.")
		}
	case "stickers", "sticker":
		if b.cfg.StickerDir == "" {
			return b.local("Stickers are not configured.", "尚未配置贴纸.")
		}
		if r.Action == "sticker" && !stickerName.MatchString(r.Value) || r.Action == "stickers" && r.Value != "" {
			return b.local("Use stickers without a value to list names, then sticker with one name.", "用 stickers 列出名称, 再用 sticker 指定其中一个名称.")
		}
	case "react":
		if messageID <= 0 && r.Ref == "" || telegram.StandardReaction(r.Value) == "" {
			return b.local("Use one standard Telegram emoji on the current message or a reference.", "请为当前消息或引用的原消息选择一个 Telegram 标准表情.")
		}
	default:
		return b.local("Unsupported Telegram action.", "不支持这个 Telegram 操作.")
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

func (b *Bridge) sendSocial(ctx context.Context, key target, messageID int64, r socialRequest) error {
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
		started := time.Now()
		err = media.RunSpeech(ctx, b.cfg.SpeechCommand, []string{"speak"}, strings.NewReader(r.Value), file, telegram.MaxVoiceBytes)
		b.qualitySpeech(key, "tts", time.Since(started), err)
		if err != nil {
			return err
		}
		m, err := b.tg.SendVoice(ctx, key.chat, key.thread, file)
		b.receipt(key, store.DeliveryReceipt{ID: m.MessageID, Action: r.Action, Status: deliveryState(err)})
		b.qualityDirect(key, err)
		if err == nil {
			b.recordDirectReference(key, m, "assistant_file")
		}
		return err
	case "sticker":
		m, err := b.tg.SendSticker(ctx, key.chat, key.thread, filepath.Join(b.cfg.StickerDir, r.Value+".webp"))
		b.receipt(key, store.DeliveryReceipt{ID: m.MessageID, Action: r.Action, Status: deliveryState(err)})
		b.qualityDirect(key, err)
		if err == nil {
			b.recordDirectReference(key, m, "assistant_sticker")
		}
		return err
	case "reply", "text":
		m, err := b.tg.SendRich(ctx, key.chat, key.thread, r.Value, telegram.SendOptions{ReplyToMessageID: messageID, RequireReply: r.Action == "reply"})
		b.receipt(key, store.DeliveryReceipt{ID: m.MessageID, Action: r.Action, Status: deliveryState(err), Format: m.WireFormat})
		b.qualityDirect(key, err)
		if err == nil {
			b.recordDirectReference(key, m, "assistant_text")
			if e := b.db.SaveLetter(b.bot.ID, key.chat, key.thread, m.MessageID, r.Value); e != nil {
				b.referenceFailure()
			}
		}
		return err
	case "react":
		err := b.tg.SetReaction(ctx, key.chat, messageID, r.Value)
		b.qualityDirect(key, err)
		return err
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
	if !ok || !w.personal() || w.owner != w.key.chat {
		w.sendHostResult(client, event.ID, w.b.local("Invalid personal reply request.", "无效的私聊操作."), true)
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
	b, key, messageID := w.b, w.key, w.activeReplyTo
	if r.Action == "receipts" {
		rows, err := b.db.Receipts(w.ctx, b.bot.ID, key.chat, key.thread)
		if err != nil {
			w.sendHostResult(client, event.ID, b.local("Receipts unavailable.", "暂时无法读取回执."), true)
			return
		}
		data, _ := json.Marshal(rows)
		w.sendHostResult(client, event.ID, string(data), false)
		return
	}
	if r.Action == "find" {
		refs, err := b.db.FindReferences(w.ctx, b.bot.ID, key.chat, key.thread, r.Kind, r.Value)
		if err != nil {
			w.sendHostResult(client, event.ID, b.local("Lookup unavailable.", "暂时无法查找消息."), true)
			return
		}
		data, _ := json.Marshal(refs)
		w.sendHostResult(client, event.ID, string(data), false)
		return
	}
	if r.Ref != "" && (r.Action == "react" || r.Action == "reply") {
		id, err := b.db.ResolveReference(b.bot.ID, key.chat, key.thread, r.Ref)
		if err != nil || id <= 0 {
			w.sendHostResult(client, event.ID, b.local("Use a current reference from find in this topic.", "请使用本话题 find 查到的有效 ref."), true)
			return
		}
		messageID = id
	}
	timeout := 2 * time.Minute
	if r.Action == "album" || r.Action == "video_note" || r.Action == "voice" || r.Action == "sequence" || r.Blocks != nil {
		timeout = 10 * time.Minute
	}
	ctx, cancel := context.WithTimeout(w.ctx, timeout)
	w.hostRequests[event.ID] = cancel
	result := sendResult{id: event.ID, client: client, generation: w.binding.Generation, social: r.Action}
	workspace := w.binding.Workspace
	w.background.Add(1)
	go func() {
		defer w.background.Done()
		defer cancel()
		select {
		case b.mediaSlots <- struct{}{}:
			switch r.Action {
			case "pin", "unpin":
				result.notice, result.err = b.changePin(ctx, key, r)
			case "sequence":
				result.notice, result.err = b.sendSequence(ctx, key, workspace, r.Items)
			case "compose", "edit", "emojis":
				result.notice, result.err = b.deliverLetter(ctx, key, workspace, r)
			case "album", "video_note":
				result.err = b.sendPersonalMedia(ctx, key, workspace, r)
			case "voice":
				result.err = b.sendLongVoice(ctx, key, messageID, r)
			default:
				result.err = b.sendSocial(ctx, key, messageID, r)
			}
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
		if result.notice == "" {
			result.notice = w.b.socialFailure()
			if !telegram.DeliveryUncertain(result.err) {
				result.notice = w.b.local("Telegram rejected this action. Check previous receipts; do not repeat the sequence.", "本次操作被拒绝, 请核对前面的回执, 不要重发整组.")
			}
		}
		w.sendHostResult(result.client, result.id, result.notice, true)
		return
	}
	if result.social == "emojis" {
		w.sendHostResult(result.client, result.id, result.notice, false)
		return
	}
	w.assistantDelivery.socialSent = true
	if result.notice == "" {
		result.notice = w.b.local("Sent to the current Telegram chat.", "已发送到当前 Telegram 话题.")
	}
	w.sendHostResult(result.client, result.id, result.notice+noTextHint, false)
}
