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

// Owned by the worker actor. Until flush, every fragment remains pending in
// the ordinary inbox, including when the daemon shuts down mid-burst.
type textBurst struct {
	first           incoming
	parts           []string
	fragments       []int64
	lastDate        int64
	limit, deadline time.Time
	timer           *time.Timer
	ready           <-chan time.Time
}

func burstText(in incoming) bool {
	m := in.msg
	if in.callback != nil || m == nil || m.From == nil || m.Chat.Type != "private" || m.From.ID != m.Chat.ID ||
		m.HasProtectedContent || m.ExternalReply != nil || m.Quote != nil || m.WebAppData != nil ||
		m.HasAttachment() || m.MediaGroupID != "" || m.Caption != "" || m.ForumTopicCreated != nil || m.ForumTopicEdited != nil {
		return false
	}
	// Telegram can attach the topic creation message to ordinary topic input.
	if reply := m.ReplyToMessage; reply != nil && (m.MessageThreadID == 0 || reply.MessageID != m.MessageThreadID || reply.ForumTopicCreated == nil) {
		return false
	}
	text := strings.TrimSpace(m.Text)
	return text != "" && !strings.HasPrefix(text, "/") && !strings.ContainsAny(text, "?？؟\r\n") && utf8.RuneCountInString(m.Text) <= burstRunes
}

func (b *textBurst) add(in incoming, now time.Time) bool {
	if !burstText(in) {
		return false
	}
	m := in.msg
	if b.ready == nil {
		b.first = in
		b.limit = now.Add(burstLimit)
	} else {
		first := b.first.msg
		// Telegram timestamps have second precision. Also check them so a
		// recovered backlog cannot collapse messages sent minutes apart.
		if !now.Before(b.deadline) || m.From.ID != first.From.ID || m.Chat.ID != first.Chat.ID || m.MessageThreadID != first.MessageThreadID ||
			m.Date < b.lastDate || m.Date-b.lastDate > 1 || m.Date-first.Date > 3 {
			return false
		}
		b.fragments = append(b.fragments, in.id)
	}
	b.parts = append(b.parts, m.Text)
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
	if w.personal() && !w.taskActive() && !w.sessionControlBusy() && !w.hasRuntimeConfirmation() &&
		w.autoSessionName == nil && !w.autoSessionNameReady && w.workspaceMove == nil &&
		len(w.queue) == 0 && len(w.albums) == 0 && b.add(in, time.Now()) {
		if len(b.parts) == burstParts {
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
		in.msg.Text = strings.Join(b.parts, "\n")
		in.referenceIDs = b.fragments
		raw, err := json.Marshal(telegram.Update{UpdateID: in.id, Message: in.msg})
		if err != nil {
			return incoming{}, err
		}
		if err := db.MergePending(in.id, raw, b.fragments); err != nil {
			return incoming{}, err
		}
	}
	return in, nil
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
