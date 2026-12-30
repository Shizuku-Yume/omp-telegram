package bridge

import (
	"fmt"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"omp-telegram/internal/telegram"
)

const (
	maxReplyContextUnits = 3000
	replyContextMarker   = "...[truncated]"
	replyContextStart    = "[Telegram reply context - quoted content]"
	replyContextEnd      = "[/Telegram reply context]"
	currentMessageTag    = "[Current user message]"

	replyContextKindQuote       = "quote"
	replyContextKindText        = "text"
	replyContextKindPhoto       = "photo"
	replyContextKindVideo       = "video"
	replyContextKindVoice       = "voice"
	replyContextKindDocument    = "document"
	replyContextKindUnsupported = "unsupported"
)

type ReplyContext struct {
	Kind      string
	Sender    string
	Text      string
	MediaName string
	Truncated bool
	excerpt   string
}

func extractReplyContext(message *telegram.Message) ReplyContext {
	if message == nil {
		return ReplyContext{}
	}
	reply := message.ReplyToMessage
	quote := ""
	if message.Quote != nil {
		quote = nonEmptyReplyField(message.Quote.Text)
	}
	if reply == nil && quote == "" {
		return ReplyContext{}
	}

	ctx := ReplyContext{Sender: "user"}
	if reply != nil && reply.From != nil && reply.From.IsBot {
		ctx.Sender = "bot"
	}
	replyText, caption := "", ""
	if reply != nil {
		replyText = nonEmptyReplyField(reply.Text)
		caption = nonEmptyReplyField(reply.Caption)
	}
	switch {
	case quote != "":
		ctx.Kind = replyContextKindQuote
		ctx.Text = quote
		if reply != nil && message.Chat.Type == "private" && !reply.HasProtectedContent && message.ExternalReply == nil &&
			message.Chat == reply.Chat && message.MessageThreadID == reply.MessageThreadID {
			source := replyText
			if source == "" {
				source = caption
			}
			ctx.excerpt = quoteExcerpt(source, *message.Quote)
		}
	case reply == nil:
		return ReplyContext{}
	case replyText != "":
		ctx.Kind = replyContextKindText
		ctx.Text = replyText
	case len(reply.Photo) != 0:
		ctx.Kind = replyContextKindPhoto
		ctx.Text = caption
	case reply.Video != nil:
		ctx.Kind = replyContextKindVideo
		ctx.MediaName = reply.Video.FileName
		ctx.Text = caption
	case reply.VideoNote != nil:
		ctx.Kind = replyContextKindVideo
		ctx.Text = caption
	case reply.Voice != nil:
		ctx.Kind = replyContextKindVoice
		ctx.Text = caption
	case reply.Audio != nil:
		ctx.Kind = replyContextKindDocument
		ctx.MediaName = reply.Audio.FileName
		ctx.Text = caption
	case reply.Document != nil:
		ctx.Kind = replyContextKindDocument
		ctx.MediaName = reply.Document.FileName
		ctx.Text = caption
	case caption != "":
		ctx.Kind = replyContextKindText
		ctx.Text = caption
	default:
		ctx.Kind = replyContextKindUnsupported
	}
	ctx.Truncated = replyContextNeedsTruncation(ctx)
	return ctx
}

// Telegram offsets count UTF-16 units. Flattening rich blocks can shift
// offsets, so fall back only to a unique literal occurrence, never a guess.
func quoteExcerpt(source string, quote telegram.TextQuote) string {
	if source == "" || source == quote.Text || quote.Text == "" {
		return ""
	}
	start := -1
	remaining := quote.Position
	for i, r := range source {
		if remaining <= 0 {
			if remaining == 0 && strings.HasPrefix(source[i:], quote.Text) {
				start = i
			}
			break
		}
		remaining -= utf16.RuneLen(r)
	}
	if start < 0 {
		start = strings.Index(source, quote.Text)
		if start < 0 || start != strings.LastIndex(source, quote.Text) {
			return ""
		}
	}
	end := start + len(quote.Text)
	for n := 0; start > 0 && n < 240; n++ {
		_, size := utf8.DecodeLastRuneInString(source[:start])
		start -= size
	}
	for n := 0; end < len(source) && n < 240; n++ {
		_, size := utf8.DecodeRuneInString(source[end:])
		end += size
	}
	return source[start:end]
}

func formatReplyContext(ctx ReplyContext) string {
	body := replyContextBody(ctx)
	if body == "" {
		return ""
	}
	prefix, suffix := replyContextEnvelope(ctx.Sender)
	return prefix + truncateReplyContext(body, maxReplyContextUnits-utf16Length(prefix)-utf16Length(suffix)) + suffix
}

func preparePromptText(message *telegram.Message, current string) string {
	return prepareMediaPrompt(message, current, "")
}

func prepareMediaPrompt(message *telegram.Message, current, quoted string) string {
	context := formatReplyContext(extractReplyContext(message))
	if quoted == "" && message != nil && message.Chat.Type == "private" {
		if r := message.ReplyToMessage; r != nil && r.HasAttachment() {
			quoted = "未附上引用的原始媒体, 不要推测其内容。"
		} else if context == "" && message.From != nil && !message.From.IsBot && message.From.ID == message.Chat.ID &&
			!message.HasAttachment() && !strings.HasPrefix(strings.TrimSpace(message.Text), "/") && recentPictureNumber(message.Text) != 0 {
			return "[Telegram: 无法确认所指的近期相册图片, 请核对原图。]\n\n" + currentMessageTag + "\n" + current
		}
	}
	if quoted != "" && context != "" {
		context = strings.TrimSuffix(context, replyContextEnd) + escapeReplyContextField(quoted) + "\n" + replyContextEnd
	}
	if context == "" {
		return current
	}
	return context + "\n\n" + currentMessageTag + "\n" + current
}

func prepareReviewPrompt(message *telegram.Message, review string) string {
	context := formatReplyContext(extractReplyContext(message))
	if context == "" {
		return review
	}
	return review + " \n\n" + context
}

func nonEmptyReplyField(text string) string {
	if strings.TrimSpace(text) == "" {
		return ""
	}
	return text
}

func replyContextBody(ctx ReplyContext) string {
	text := escapeReplyContextField(ctx.Text)
	switch ctx.Kind {
	case replyContextKindQuote:
		body := "Quote:\n" + text
		if ctx.excerpt != "" {
			body += "\nSurrounding excerpt:\n" + escapeReplyContextField(ctx.excerpt)
		}
		return body
	case replyContextKindText:
		return "Message:\n" + text
	case replyContextKindPhoto:
		body := "[Photo]"
		if text != "" {
			body += "\nCaption:\n" + text
		}
		return body
	case replyContextKindDocument, replyContextKindVideo, replyContextKindVoice:
		label := "Document"
		if ctx.Kind == replyContextKindVideo {
			label = "Video"
		} else if ctx.Kind == replyContextKindVoice {
			label = "Voice note"
		}
		name := strings.TrimSpace(ctx.MediaName)
		if name != "" {
			label += ": " + escapeReplyContextField(ctx.MediaName)
		}
		body := "[" + label + "]"
		if text != "" {
			body += "\nCaption:\n" + text
		}
		return body
	case replyContextKindUnsupported:
		return "[Unsupported Telegram message]"
	default:
		return ""
	}
}

func escapeReplyContextField(text string) string {
	text = strings.ReplaceAll(text, replyContextStart, "<escaped Telegram reply context>")
	text = strings.ReplaceAll(text, replyContextEnd, "<escaped /Telegram reply context>")
	return strings.ReplaceAll(text, currentMessageTag, "<escaped Current user message>")
}

func replyContextEnvelope(sender string) (string, string) {
	if sender == "" {
		sender = "user"
	}
	return fmt.Sprintf("%s\nFrom: %s\n", replyContextStart, sender), "\n" + replyContextEnd
}

func replyContextNeedsTruncation(ctx ReplyContext) bool {
	prefix, suffix := replyContextEnvelope(ctx.Sender)
	return utf16Length(replyContextBody(ctx)) > maxReplyContextUnits-utf16Length(prefix)-utf16Length(suffix)
}

func truncateReplyContext(text string, max int) string {
	if max <= 0 {
		return ""
	}
	if utf16Length(text) <= max {
		return text
	}
	markerUnits := utf16Length(replyContextMarker)
	if max <= markerUnits {
		return clipUTF16(replyContextMarker, max)
	}
	return clipUTF16(text, max-markerUnits) + replyContextMarker
}
