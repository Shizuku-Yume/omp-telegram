package telegram

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// LetterBlock is an explicit decoration request, not a fragment of HTML.
type LetterBlock struct {
	Kind  string `json:"kind"`
	Text  string `json:"text,omitempty"`
	Title string `json:"title,omitempty"`
	Path  string `json:"path,omitempty"`
	ID    string `json:"id,omitempty"`
}

// LetterHTML renders a single rich message. The caller supplies the photos in
// block order; paths never become URLs or other parts of the message.
func LetterHTML(blocks []LetterBlock) (string, error) {
	if len(blocks) > 64 {
		return "", errors.New("telegram: at most 64 letter blocks")
	}
	var out strings.Builder
	var paragraph, content bool
	var chars, photos int
	for i, b := range blocks {
		chars += utf8.RuneCountInString(b.Text) + utf8.RuneCountInString(b.Title)
		if chars > 32768 {
			return "", errors.New("telegram: at most 32768 letter characters")
		}
		if (b.Kind != "details" && b.Title != "") || (b.Kind != "photo" && b.Path != "") ||
			(b.Kind != "emoji" && b.ID != "") || (b.Kind == "divider" && b.Text != "") {
			return "", fmt.Errorf("telegram: unexpected field in letter block %d", i+1)
		}
		hasText := strings.TrimSpace(b.Text) != ""
		if !hasText && b.Kind != "photo" && b.Kind != "divider" && !(b.Kind == "plain" && b.Text != "") {
			return "", fmt.Errorf("telegram: letter block %d needs text", i+1)
		}
		content = content || hasText || b.Kind == "photo"
		switch b.Kind {
		case "plain", "spoiler", "mark", "sub", "sup", "emoji":
			if !paragraph {
				out.WriteString("<p>")
				paragraph = true
			}
			text := letterLiteral(b.Text)
			switch b.Kind {
			case "plain":
				out.WriteString(text)
			case "spoiler":
				out.WriteString("<tg-spoiler>" + text + "</tg-spoiler>")
			case "emoji":
				// The bridge resolves the alternative from Telegram for this ID.
				id, err := strconv.ParseInt(b.ID, 10, 64)
				if err != nil || id <= 0 || b.ID[0] == '+' || utf8.RuneCountInString(b.Text) > 16 {
					return "", fmt.Errorf("telegram: letter block %d needs a numeric ID and a short fallback emoji", i+1)
				}
				out.WriteString(`<tg-emoji emoji-id="` + b.ID + `">` + text + `</tg-emoji>`)
			default: // mark, sub, sup
				out.WriteString("<" + b.Kind + ">" + text + "</" + b.Kind + ">")
			}
			continue
		}
		if paragraph {
			out.WriteString("</p>")
			paragraph = false
		}
		switch b.Kind {
		case "text":
			richBlocks(&out, strings.Split(b.Text, "\n"), 0)
		case "quote":
			out.WriteString("<blockquote>")
			richBlocks(&out, strings.Split(b.Text, "\n"), 1)
			out.WriteString("</blockquote>")
		case "details":
			if strings.TrimSpace(b.Title) == "" {
				return "", fmt.Errorf("telegram: letter block %d needs a details title", i+1)
			}
			out.WriteString("<details><summary>" + richInline(b.Title) + "</summary>")
			richBlocks(&out, strings.Split(b.Text, "\n"), 1)
			out.WriteString("</details>")
		case "photo":
			if strings.TrimSpace(b.Path) == "" {
				return "", fmt.Errorf("telegram: letter block %d needs a photo path", i+1)
			}
			if photos == 10 {
				return "", errors.New("telegram: at most 10 letter photos")
			}
			if hasText {
				out.WriteString("<figure>")
			}
			out.WriteString(`<img src="tg://photo?id=p` + strconv.Itoa(photos) + `"/>`)
			photos++
			if hasText {
				out.WriteString("<figcaption>" + letterLiteral(b.Text) + "</figcaption></figure>")
			}
		case "divider":
			out.WriteString("<hr/>")
		default:
			return "", fmt.Errorf("telegram: unknown kind in letter block %d", i+1)
		}
	}
	if !content {
		return "", errors.New("telegram: letter needs text or a photo")
	}
	if paragraph {
		out.WriteString("</p>")
	}
	return out.String(), nil
}

func letterLiteral(text string) string {
	return strings.ReplaceAll(escapeHTML(text), "\n", "<br>")
}
