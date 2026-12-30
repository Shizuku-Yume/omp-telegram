package bridge

import (
	"encoding/json"
	"strings"
	"time"
	"unicode/utf8"

	"omp-telegram/internal/store"
	"omp-telegram/internal/telegram"
)

const (
	burstPause = 800 * time.Millisecond
	burstLimit = 2500 * time.Millisecond
	burstParts = 6
	burstRunes = 160
)

// Only the inbox carries these IDs. A recovered burst is already complete;
// do not merge it again or mistake the whole prompt for a single edited text.
type burstUpdate struct {
	telegram.Update
	Fragments []int64 `json:"burst_fragments,omitempty"`
}

// Owned by the worker actor. Until flush, every fragment remains pending in
// the ordinary inbox, including when the daemon shuts down mid-burst.
type textBurst struct {
	first           incoming
	firstDate       int64
	parts           []string
	fragments       []int64
	lastDate        int64
	limit, deadline time.Time
	timer           *time.Timer
	ready           <-chan time.Time
}

func plainOwnerMessage(in incoming) bool {
	m := in.msg
	if in.callback != nil || in.widget != nil || in.stopDraft != 0 || m == nil || m.From == nil || m.From.IsBot || m.Chat.Type != "private" || m.From.ID != m.Chat.ID ||
		m.HasProtectedContent || m.ExternalReply != nil || m.Quote != nil || m.WebAppData != nil || m.Sticker != nil ||
		m.MediaGroupID != "" || m.ForumTopicCreated != nil || m.ForumTopicEdited != nil {
		return false
	}
	// Telegram can attach the topic creation message to ordinary topic input.
	if reply := m.ReplyToMessage; reply != nil && (m.MessageThreadID == 0 || reply.MessageID != m.MessageThreadID || reply.ForumTopicCreated == nil) {
		return false
	}
	return true
}

func plainPhoto(m *telegram.Message) bool {
	return len(m.Photo) > 0 && m.Text == "" && m.Document == nil && m.Video == nil && m.Voice == nil && m.Audio == nil && m.VideoNote == nil &&
		!strings.HasPrefix(strings.TrimSpace(m.Caption), "/")
}

func (b *textBurst) add(in incoming, now time.Time) bool {
	if len(in.referenceIDs) != 0 || !plainOwnerMessage(in) {
		return false
	}
	m := in.msg
	part := m.Text
	hasPhoto := b.ready != nil && len(b.first.msg.Photo) != 0
	if m.HasAttachment() {
		if hasPhoto || !plainPhoto(m) {
			return false
		}
		part = m.Caption
	} else if text := strings.TrimSpace(part); m.Caption != "" || text == "" || strings.HasPrefix(text, "/") ||
		strings.ContainsAny(text, "\r\n") || !hasPhoto && strings.ContainsAny(text, "?？؟") || utf8.RuneCountInString(part) > burstRunes {
		return false
	}
	if b.ready == nil {
		b.first = in
		b.firstDate = m.Date
		b.limit = now.Add(burstLimit)
	} else {
		first := b.first.msg
		// Telegram timestamps have second precision. Also check them so a
		// recovered backlog cannot collapse messages sent minutes apart.
		if !now.Before(b.deadline) || m.From.ID != first.From.ID || m.Chat.ID != first.Chat.ID || m.MessageThreadID != first.MessageThreadID ||
			m.Date < b.lastDate || m.Date-b.lastDate > 1 || m.Date-b.firstDate > 3 {
			return false
		}
		// Keep the photo's original message ID and file metadata. Every
		// other update remains individually addressable as a text fragment.
		if len(m.Photo) != 0 {
			b.fragments = append([]int64{b.first.id}, b.fragments...)
			b.first = in
		} else {
			b.fragments = append(b.fragments, in.id)
		}
	}
	if strings.TrimSpace(part) != "" {
		b.parts = append(b.parts, part)
	}
	b.lastDate = m.Date
	b.deadline = now.Add(burstPause)
	if b.deadline.After(b.limit) {
		b.deadline = b.limit
	}
	if b.timer == nil {
		b.timer = time.NewTimer(b.deadline.Sub(now))
		b.ready = b.timer.C
	} else {
		b.timer.Reset(b.deadline.Sub(now))
	}
	return true
}

func (w *worker) receiveInput(b *textBurst, in incoming) {
	// Passive dashboard refreshes must not split a burst of owner messages.
	if in.panel != nil && !in.panel.mutation() {
		w.handle(in)
		return
	}
	if w.personalInput(in.msg) && !w.taskActive() && !w.sessionControlBusy() && !w.hasRuntimeConfirmation() &&
		w.autoSessionName == nil && !w.autoSessionNameReady && w.workspaceMove == nil &&
		len(w.queue) == 0 && len(w.albums) == 0 && b.add(in, time.Now()) {
		if 1+len(b.fragments) == burstParts {
			w.flushBurst(b)
		}
		return
	}
	if b.ready != nil {
		w.flushBurst(b)
		if w.ctx.Err() != nil {
			return
		}
		w.dispatch()
	}
	w.handle(in)
}

func (b *textBurst) take(db *store.Store) (incoming, error) {
	b.timer.Stop()
	in := b.first
	if len(b.fragments) > 0 {
		if len(in.msg.Photo) != 0 {
			in.msg.Caption = strings.Join(b.parts, "\n")
		} else {
			in.msg.Text = strings.Join(b.parts, "\n")
		}
		in.referenceIDs = b.fragments
		raw, err := json.Marshal(burstUpdate{Update: telegram.Update{UpdateID: in.id, Message: in.msg}, Fragments: b.fragments})
		if err != nil {
			return incoming{}, err
		}
		if err := db.MergePending(in.id, raw, b.fragments); err != nil {
			return incoming{}, err
		}
	}
	return in, nil
}

// The text fragments are already merged in the inbox. A failed download
// must not discard their content, or present a missing image as available.
func (w *worker) recoverPhotoBurst(index int, result mediaResult) bool {
	q := &w.queue[index]
	if q.album || len(q.referenceIDs) == 0 || q.reply == nil || !plainPhoto(q.reply) || mediaCancellation(result.err) || w.ctx.Err() != nil {
		return false
	}
	w.b.discardIncoming(result.input.Directory, result.logger)
	q.text = w.b.local("[Telegram photo unavailable]", "[Telegram 照片无法读取]") + "\n" + q.reply.Caption
	q.preparing, q.reply, q.cancel, q.photoSteer = false, nil, nil, nil
	return true
}

func (w *worker) flushBurst(b *textBurst) {
	in, err := b.take(w.b.db)
	*b = textBurst{}
	if err != nil {
		w.b.fail(err)
		w.cancel()
		return
	}
	w.handle(in)
}
