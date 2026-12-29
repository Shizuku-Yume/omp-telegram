package bridge

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"regexp"
	"strings"
	"time"

	"omp-telegram/internal/omp"
)

type panelCompression struct {
	At           int64 `json:"at,omitempty"`
	Handoff      bool  `json:"handoff"`
	TokensBefore int64 `json:"tokensBefore,omitempty"`
}

type panelContextJournal struct {
	Events    []panelCompression `json:"events"`
	Partial   bool               `json:"partial"`
	Available bool               `json:"available"`
}

var panelSensitive = regexp.MustCompile(`(?i)(?:` + terminalFailureCredentialKeyPattern + `\s*["']?\s*[:=]|\bbearer\s+|\b(?:sk-|gh[opsu]_|github_pat_|AKIA|xox[baprs]-)[a-z0-9_-]{6,}|\d{6,}:[a-z0-9_-]{20,}|\b[A-Za-z0-9_-]{36,}\b|密码|密钥|令牌|验证码|/[^\s/]+/|[a-z]:\\|<[^>]+>|private key|\bsecret\b)`)

func panelSafePreview(s string) string {
	if strings.HasPrefix(s, replyContextStart) {
		_, s, _ = strings.Cut(s, replyContextEnd+"\n\n"+currentMessageTag+"\n")
	}
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "Telegram attachment:\n") || strings.HasPrefix(s, "Telegram album:\n") || strings.HasPrefix(s, "/") || strings.Contains(s, replyContextStart) || panelSensitive.MatchString(s) {
		return ""
	}
	return queuePreview(strings.Join(strings.FieldsFunc(s, panelUnsafeRune), " "))
}

func panelMessagePreview(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return panelSafePreview(text)
	}
	var blocks []struct{ Type, Text string }
	if json.Unmarshal(raw, &blocks) == nil {
		for _, block := range blocks {
			if block.Type == "text" {
				return panelSafePreview(block.Text)
			}
		}
	}
	return ""
}

// Read the fixed title slot separately. Large tool results, images and partial
// writes must not make newer records unreachable or grow memory unboundedly.
func panelReadJournal(ctx context.Context, source *omp.SessionSource, entry *panelSessionEntry, journal *panelContextJournal) {
	const lineLimit = 128 << 10
	var limit int64 = 256 << 10
	if entry != nil {
		var title struct{ Type, Title string }
		if json.NewDecoder(io.NewSectionReader(source.File, 0, 4096)).Decode(&title) == nil && title.Type == "title" {
			entry.Title = panelSafePreview(title.Title)
		}
	} else {
		limit = 8 << 20
		journal.Available = true
	}
	size := source.Info.Size()
	start := max(int64(0), size-limit)
	reader := bufio.NewReaderSize(io.NewSectionReader(source.File, start, size-start), int(min(size-start, lineLimit)))
	skip := start != 0
	if journal != nil {
		journal.Partial = skip
	}
	for ctx.Err() == nil {
		line, err := reader.ReadSlice('\n')
		if err == bufio.ErrBufferFull {
			skip = true
			if journal != nil {
				journal.Partial = true
			}
			continue
		}
		if err != nil {
			if journal != nil && (err != io.EOF || len(line) > 0) {
				journal.Partial = true
			}
			break
		}
		if skip {
			skip = false
			continue
		}
		var record struct {
			Type, Method, Timestamp, CustomType string
			TokensBefore                        int64
			Message                             struct {
				Role    string
				Content json.RawMessage
			}
		}
		if json.Unmarshal(line, &record) != nil {
			if journal != nil {
				journal.Partial = true
			}
			continue
		}
		if entry != nil && record.Type == "message" && record.Message.Role == "user" {
			entry.Preview = panelMessagePreview(record.Message.Content)
		}
		// The migration extension seeds a role=user summary, then commits its
		// marker. Only messages after that marker can be a human preview.
		if entry != nil && record.Type == "custom" && record.CustomType == omp.MigrationMarkerType {
			entry.Preview = ""
		}
		if journal != nil && record.Type == "compaction" {
			event := panelCompression{Handoff: record.Method == "handoff", TokensBefore: max(0, record.TokensBefore)}
			if t, err := time.Parse(time.RFC3339Nano, record.Timestamp); err == nil {
				event.At = t.Unix()
			}
			journal.Events = append(journal.Events, event)
		}
	}
	if journal != nil && len(journal.Events) > 50 {
		journal.Events = journal.Events[len(journal.Events)-50:]
		journal.Partial = true
	}
}
