package bridge

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"strings"
	"time"

	"omp-telegram/internal/omp"
	"omp-telegram/internal/store"
	"omp-telegram/internal/telegram"
)

// A draft is a disposable preview, never an outbox delivery or a message ID.
// All mutations happen on the worker actor; a new segment gets a new stop ID.
type personalDraft struct {
	id          int64
	sent, next  time.Time
	cancel      context.CancelFunc
	unsupported bool
}

func (b *Bridge) authorizedTarget(u telegram.Update) *telegram.Message {
	m, user := updateSender(u)
	if m == nil || !b.cfg.Authorized(user, m.Chat.ID) {
		return nil
	}
	if b.cfg.PersonalChat && (m.Chat.Type != "private" || m.Chat.ID != user) {
		return nil
	}
	if u.Stopped != nil && !b.personalChat(m.Chat.ID, m.MessageThreadID) {
		return nil
	}
	return m
}

func (w *worker) configureTelegramRuntime(ctx context.Context, c *omp.Client) error {
	if _, err := c.Call(ctx, "set_host_tools", map[string]any{"tools": w.telegramTools()}); err != nil {
		return err
	}
	if w.personal() && (w.b.panelEnabled() || !w.progressHidden()) {
		// Older OMP versions may not advertise subagent progress. Tool snapshots still work.
		sub, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		_, _ = c.Call(sub, "set_subagent_subscription", map[string]any{"level": "progress"})
	}
	return nil
}

func (w *worker) endDraft() {
	if w.draft.cancel != nil {
		w.draft.cancel()
	}
	w.draft = personalDraft{unsupported: w.draft.unsupported}
}

func (w *worker) handleDraftStop(in incoming) {
	if !w.personal() || !w.taskRunning() || w.finishing || w.replyStatus.pending != nil || w.owner != w.key.chat ||
		in.msg.Chat.ID != w.key.chat || in.msg.MessageThreadID != w.key.thread || in.stopDraft != w.draft.id {
		w.mark(in.id, "ignored")
		return
	}
	if !w.mark(in.id, store.InboxSubmitted) {
		return
	}
	w.endDraft()
	w.progressSuppressed = true
	w.panelStop = true
	defer w.finishPanelStop()
	w.stopActiveTask()
	w.mark(in.id, store.InboxDone)
}

func (w *worker) flushDraft(now time.Time) {
	d := &w.draft
	if !w.taskRunning() || w.finishing || w.ask != nil || w.askSending != 0 || w.controlOp == controlAbort || d.cancel != nil || now.Before(d.next) || w.progress.StartedAt.IsZero() {
		return
	}
	elapsed := now.Sub(w.progress.StartedAt)
	active := w.traceActive()
	if elapsed < time.Second || (!active && w.stream.Len() == 0 && elapsed < progressInitialDelay) {
		return
	}
	text := telegram.TailForTelegram(w.assistantDelivery.visible(w.stream.String(), true), maxPreviewUnits)
	header := ""
	showSummary := w.displaySettings().Thinking && w.progress.Trace.publicSummary != ""
	if active || showSummary || w.compacting || w.progress.Retrying || w.awaitingContinuation {
		if active {
			header = w.progressNativeStatus()
		}
		header = w.traceHeaderAt(header, false, now)
	}
	// Refresh an unchanged snapshot before Telegram expires it at 30 seconds.
	snapshot := header + "\x00" + text
	if snapshot == w.lastPreview && now.Sub(d.sent) < 20*time.Second {
		return
	}
	if d.id == 0 {
		if pending, err := w.b.db.HasPendingOutputs(w.key.chat, w.key.thread); err != nil || pending {
			return
		}
		var nonce [8]byte
		rand.Read(nonce[:])
		d.id = int64(binary.BigEndian.Uint64(nonce[:])&((1<<52)-1)) | 1
	}
	ctx, cancel := context.WithTimeout(w.ctx, 5*time.Second)
	d.cancel = cancel
	d.next = now.Add(time.Second)
	result := previewResult{draftID: d.id, taskID: w.active, turn: w.turn, generation: w.binding.Generation, epoch: w.previewEpoch, text: snapshot}
	w.background.Add(1)
	go func() {
		defer w.background.Done()
		defer cancel()
		result.err = w.b.tg.SendDraft(ctx, w.key.chat, w.key.thread, result.draftID, header, text)
		select {
		case w.previewResult <- result:
		case <-w.ctx.Done():
		}
	}()
}

// A server without drafts gets the same safe projection, not the generic
// verbose tool log. Keep assistant output outside the literal activity block.
func (w *worker) personalFallbackProgress(now time.Time) string {
	phase, details := w.traceText(now, false)
	var out strings.Builder
	out.WriteString(askLiteral(phase, 900))
	if details != "" {
		out.WriteString(literalBlock(clipUTF16(details, 1000)))
	}
	if w.displaySettings().Status && w.traceActive() {
		if status := w.progressNativeStatus(); status != "" && utf16Length(status)+utf16Length(out.String()) < maxProgressUnits {
			out.WriteByte('\n')
			out.WriteString(status)
		}
	}
	preview := w.assistantDelivery.visible(w.stream.String(), true)
	if available := min(maxPreviewUnits, maxProgressUnits-utf16Length(out.String())-2); available > 0 && preview != "" {
		out.WriteString("\n\n")
		out.WriteString(telegram.TailForTelegram(preview, available))
	}
	return out.String()
}

func (w *worker) draftFinished(result previewResult) {
	d := &w.draft
	if result.draftID != d.id || result.taskID != w.active || result.epoch != w.previewEpoch || result.generation != w.binding.Generation || result.turn != w.turn {
		return
	}
	d.cancel = nil
	if result.err == nil {
		d.sent = time.Now()
		w.lastPreview = result.text
		return
	}
	info := telegram.ClassifyError(result.err)
	if info.Code == 429 {
		d.next = time.Now().Add(time.Duration(max(1, info.RetryAfter)) * time.Second)
	} else if !info.Uncertain && (info.Code == 400 || info.Code == 404) {
		// A server without draft support gets the upstream editable preview.
		w.endDraft()
		d.unsupported = true
		w.lastPreview = ""
	}
}
