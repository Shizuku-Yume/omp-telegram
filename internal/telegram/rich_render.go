package telegram

import (
	"regexp"
	"strconv"
	"strings"
)

// Use Rich HTML, not raw Rich Markdown: the latter allows arbitrary embedded
// Telegram buttons, callbacks and remote media. Only emit tags we own. The
// existing inline renderer escapes source HTML and turns images into links.
func renderRich(h richHeader, text string) map[string]string {
	if h.Summary == "" && h.Details == "" && !structuredMarkdown(h.Normal) && !structuredMarkdown(text) {
		return nil
	}
	var out strings.Builder
	if h.Details != "" {
		if text != "" {
			richBlocks(&out, strings.Split(text, "\n"), 0)
		}
		out.WriteString("<details><summary>")
		out.WriteString(escapeHTML(h.Summary))
		out.WriteString("</summary><p>")
		out.WriteString(strings.ReplaceAll(escapeHTML(h.Details), "\n", "<br>"))
		out.WriteString("</p>")
		if h.Normal != "" {
			richBlocks(&out, strings.Split(h.Normal, "\n"), 1)
		}
		out.WriteString("</details>")
		return map[string]string{"html": out.String()}
	}
	if h.Summary != "" {
		out.WriteString("<p>" + escapeHTML(h.Summary) + "</p>")
	}
	for _, section := range []string{h.Normal, text} {
		if section != "" {
			richBlocks(&out, strings.Split(section, "\n"), 0)
		}
	}
	return map[string]string{"html": out.String()}
}

func structuredMarkdown(text string) bool {
	if text == "" {
		return false
	}
	if inlineMath.MatchString(text) || strings.Contains(text, "$$") {
		return true
	}
	lines := strings.Split(text, "\n")
	for i := range lines {
		if strings.TrimSpace(lines[i]) != "" && paragraphBoundary(lines, i) {
			return true
		}
	}
	return false
}

var (
	richLanguage = regexp.MustCompile(`^[A-Za-z0-9_+#.-]+$`)
	inlineMath   = regexp.MustCompile(`\$[^$\s](?:[^$\n]*[^$\s])?\$`)
	blockMath    = regexp.MustCompile(`(?ms)^\s*\$\$(.+?)\$\$\s*$`)
)

func richBlocks(out *strings.Builder, lines []string, depth int) {
	// Keep deeply nested input readable without recursing past Telegram's
	// nesting limit. Leave room for inline styles and list item wrappers.
	if depth >= 12 {
		out.WriteString("<pre>" + escapeHTML(strings.Join(lines, "\n")) + "</pre>")
		return
	}
	for i := 0; i < len(lines); {
		block := collectMarkdownBlock(lines, i)
		switch block.kind {
		case markdownFence:
			fence := strings.TrimSpace(lines[i])
			lang := strings.TrimSpace(fence[len(fenceMarker(fence)):])
			code := escapeHTML(strings.Join(block.body, "\n"))
			switch {
			case lang == "math":
				out.WriteString("<tg-math-block>" + code + "</tg-math-block>")
			case richLanguage.MatchString(lang):
				out.WriteString(`<pre><code class="language-` + lang + `">` + code + `</code></pre>`)
			default:
				out.WriteString("<pre>" + code + "</pre>")
			}
		case markdownTable:
			richTable(out, block.body)
		case markdownHeading:
			m := headingRe.FindStringSubmatch(lines[i])
			tag := "h" + strconv.Itoa(len(m[1]))
			out.WriteString("<" + tag + ">" + richInline(m[2]) + "</" + tag + ">")
		case markdownQuote:
			out.WriteString("<blockquote>")
			richBlocks(out, block.body, depth+1)
			out.WriteString("</blockquote>")
		case markdownRule:
			out.WriteString("<hr/>")
		case markdownList:
			richList(out, lines[i:block.end], depth)
		case markdownParagraph:
			paragraph := strings.Join(lines[i:block.end], "\n")
			start := 0
			for _, match := range blockMath.FindAllStringSubmatchIndex(paragraph, -1) {
				richParagraph(out, paragraph[start:match[0]])
				out.WriteString("<tg-math-block>" + escapeHTML(strings.TrimSpace(paragraph[match[2]:match[3]])) + "</tg-math-block>")
				start = match[1]
			}
			richParagraph(out, paragraph[start:])
		}
		i = block.end
	}
}

func richParagraph(out *strings.Builder, s string) {
	if s = strings.Trim(s, "\r\n"); s != "" {
		out.WriteString("<p>" + strings.ReplaceAll(richInline(s), "\n", "<br>") + "</p>")
	}
}

// Parse LaTeX before Markdown can consume its escapes and subscripts, but
// leave dollars inside opaque code spans and link destinations alone.
func richInline(s string) string {
	if !strings.Contains(s, "$") {
		return convertInline(s)
	}
	var out strings.Builder
	start, pos := 0, 0
	matches := inlineMath.FindAllStringIndex(s, -1)
	for _, token := range parseInline(s, true) {
		end := pos + len(token.raw)
		for len(matches) != 0 && matches[0][0] < end {
			m := matches[0]
			matches = matches[1:]
			if token.kind == inlineCode || token.kind == inlineLink || token.kind == inlineEscape {
				continue
			}
			out.WriteString(convertInline(s[start:m[0]]))
			out.WriteString("<tg-math>" + escapeHTML(s[m[0]+1:m[1]-1]) + "</tg-math>")
			start = m[1]
		}
		pos = end
	}
	out.WriteString(convertInline(s[start:]))
	return out.String()
}

func richTable(out *strings.Builder, rows []string) {
	align := columnAligns(tableCells(rows[1]))
	if len(align) > 20 {
		out.WriteString(renderTable(rows))
		return
	}
	out.WriteString("<table bordered compact>")
	for i, row := range rows {
		if i == 1 {
			continue
		}
		tag := "td"
		if i == 0 {
			tag = "th"
		}
		out.WriteString("<tr>")
		row = strings.TrimSuffix(strings.TrimPrefix(row, "|"), "|")
		start, column := 0, 0
		for j := 0; j <= len(row); j++ {
			if j < len(row) && (row[j] != '|' || inlineEscaped(row, j)) {
				continue
			}
			out.WriteString("<" + tag)
			if column < len(align) && align[column] != "" {
				out.WriteString(` align="` + align[column] + `"`)
			}
			out.WriteString(">" + richInline(strings.TrimSpace(row[start:j])) + "</" + tag + ">")
			start = j + 1
			column++
		}
		out.WriteString("</tr>")
	}
	out.WriteString("</table>")
}

func richList(out *strings.Builder, lines []string, depth int) {
	tag := ""
	for i := 0; i < len(lines); {
		m := listItemRe.FindStringSubmatch(lines[i])
		kind := "ul"
		if len(m[2]) > 1 {
			kind = "ol"
		}
		if tag != kind {
			if tag != "" {
				out.WriteString("</" + tag + ">")
			}
			tag = kind
			out.WriteString("<" + tag)
			if tag == "ol" {
				out.WriteString(` start="` + strings.TrimRight(m[2], ".)") + `"`)
			}
			out.WriteString(">")
		}
		out.WriteString("<li>")
		body := m[3]
		switch {
		case strings.HasPrefix(body, "[x] "), strings.HasPrefix(body, "[X] "):
			out.WriteString(`<input type="checkbox" checked>`)
			body = body[4:]
		case strings.HasPrefix(body, "[ ] "):
			out.WriteString(`<input type="checkbox">`)
			body = body[4:]
		}
		out.WriteString(richInline(body))
		end := i + 1
		for end < len(lines) {
			next := listItemRe.FindStringSubmatch(lines[end])
			if next != nil && len(next[1]) <= len(m[1]) {
				break
			}
			end++
		}
		if end > i+1 {
			richBlocks(out, lines[i+1:end], depth+2)
		}
		out.WriteString("</li>")
		i = end
	}
	out.WriteString("</" + tag + ">")
}
