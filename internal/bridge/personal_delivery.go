package bridge

import (
	"context"
	"regexp"
	"strings"
	"sync"
	"time"

	"omp-telegram/internal/store"
)

const personalBubbleBytes = 1200
const personalBubbleInterval = 300 * time.Millisecond

// Be conservative about Markdown: don't detach an introduction or conclusion
// from a list, quotation, heading, code block, table or reference link.
var structuredReply = regexp.MustCompile("(?m)^[ \\t]*(?:[#>•+*-]|[0-9]+[.)]\\s|_{3}|={3}|~~~|\\[)|^ {4}|^\\t|[`|]")

// The standard Telegram splitter has already normalized blank lines and
// verified that this entire message fits. Keep any extra paragraphs together.
func personalBubbles(parts []string) []string {
	text := parts[0]
	if len(text) > personalBubbleBytes || !strings.Contains(text, "\n\n") || structuredReply.MatchString(text) {
		return parts
	}
	return strings.SplitN(text, "\n\n", 4)
}

// ClaimNextOutput fences concurrent sends within a conversation, but the
// next bubble can be claimed by another delivery worker. Keep only the last
// successful send per private topic, never the message itself.
type personalDeliveryPace struct {
	mu   sync.Mutex
	last map[target]bubbleReceipt
}

type bubbleReceipt struct {
	inbox int64
	at    time.Time
}

func (p *personalDeliveryPace) sent(o store.Output) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.last == nil {
		p.last = make(map[target]bubbleReceipt)
	}
	p.last[target{o.Chat, o.Thread}] = bubbleReceipt{o.InboxID, time.Now()}
}

func (p *personalDeliveryPace) wait(ctx context.Context, o store.Output) bool {
	// Only the first part of each assistant body is header-editable.
	if o.HeaderEditable {
		return ctx.Err() == nil
	}
	p.mu.Lock()
	last := p.last[target{o.Chat, o.Thread}]
	p.mu.Unlock()
	if last.inbox != o.InboxID {
		return ctx.Err() == nil
	}
	if delay := personalBubbleInterval - time.Since(last.at); delay > 0 {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return false
		case <-timer.C:
		}
	}
	return ctx.Err() == nil
}
