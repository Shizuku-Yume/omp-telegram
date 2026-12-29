package bridge

import (
	"encoding/json"
	"strings"

	"omp-telegram/internal/telegram"
)

// Preserve text when the user replies to a rich answer. A disclosure on a
// bot answer is already in OMP's history; don't re-inject its trace as input.
func normalizeRichInput(m *telegram.Message, quoted bool) {
	if m == nil || len(m.RichMessage) == 0 {
		return
	}
	data := m.RichMessage
	m.RichMessage = nil
	if m.Text != "" {
		return
	}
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
			case "details":
				if quoted && m.From != nil && m.From.IsBot {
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
