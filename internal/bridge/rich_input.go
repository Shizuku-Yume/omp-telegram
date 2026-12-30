package bridge

import (
	"context"
	"encoding/json"
	"strings"

	"omp-telegram/internal/telegram"
)

// Resolve only an actual, same-topic reply before discarding the rich payload.
// Never let an external origin become a downloadable reply when routing
// metadata is stripped before inbox persistence.
func (b *Bridge) normalizeReply(ctx context.Context, m *telegram.Message) {
	r := m.ReplyToMessage
	if r == nil {
		return
	}
	if m.ExternalReply != nil {
		m.ReplyToMessage = nil
		return
	}
	if !b.ownerContact(m) || m.HasProtectedContent || r.From == nil || !r.From.IsBot || b.bot.ID <= 0 || r.From.ID != b.bot.ID ||
		r.Chat != m.Chat || r.MessageThreadID != m.MessageThreadID || r.MessageID <= 0 || r.MessageID >= m.MessageID ||
		r.HasProtectedContent || r.WebAppData != nil || r.ExternalReply != nil || r.HasAttachment() || b.db == nil {
		normalizeRichInput(r, true)
		return
	}
	wasRich := len(r.RichMessage) != 0
	body := b.db.LetterContext(ctx, b.bot.ID, r.Chat.ID, r.MessageThreadID, r.MessageID)
	// A spoiler-only letter has a confirmed, intentionally empty body.
	known := body != "" || b.db.IsAuthoredLetter(ctx, b.bot.ID, r.Chat.ID, r.MessageThreadID, r.MessageID)
	if known {
		// The confirmed body contains no delivery header, trace or spoiler.
		r.Text, r.Caption, r.RichMessage = body, "", nil
	} else {
		normalizeRichInput(r, true)
	}
	// A selection can itself be inside the discarded disclosure. Do not
	// reintroduce such text through the independent TextQuote field.
	if (wasRich || known) && m.Quote != nil && !strings.Contains(r.Text, m.Quote.Text) && !strings.Contains(r.Caption, m.Quote.Text) {
		m.Quote = nil
	}
}

func normalizeRichInput(m *telegram.Message, quoted bool) {
	if m == nil || len(m.RichMessage) == 0 {
		return
	}
	data := m.RichMessage
	m.RichMessage = nil
	botReply := quoted && m.From != nil && m.From.IsBot
	if m.Text != "" && !botReply {
		return
	}
	// A plain fallback beside rich blocks may also contain hidden text.
	m.Text = ""
	var body map[string]any
	if json.Unmarshal(data, &body) != nil {
		return
	}
	var buf strings.Builder
	var appendText func(any, string)
	appendText = func(value any, sep string) {
		switch v := value.(type) {
		case string:
			buf.WriteString(v)
		case []any:
			for i, item := range v {
				if i != 0 {
					buf.WriteString(sep)
				}
				appendText(item, "")
			}
		case map[string]any:
			switch v["type"] {
			case "buttons", "button":
				return
			case "spoiler":
				if botReply {
					return
				}
			case "details":
				if botReply {
					return
				}
				appendText(v["summary"], "")
				buf.WriteString("\n")
			}
			for _, key := range []string{"text", "expression", "caption", "blocks", "items", "rows", "cells"} {
				if content, ok := v[key]; ok {
					switch key {
					case "cells":
						sep = " | "
					case "blocks", "items", "rows":
						sep = "\n"
					}
					appendText(content, sep)
				}
			}
		}
	}
	appendText(body["blocks"], "\n")
	m.Text = strings.TrimSpace(buf.String())
	// A rich code example is not a slash-command invocation.
	if !quoted && strings.HasPrefix(m.Text, "/") {
		m.Text = "› " + m.Text
	}
}
