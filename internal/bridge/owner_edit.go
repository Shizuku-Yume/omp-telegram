package bridge

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"omp-telegram/internal/store"
	"omp-telegram/internal/telegram"
)

func (b *Bridge) editableOwnerMessage(m *telegram.Message) bool {
	if !b.ownerContact(m) || m.HasProtectedContent || m.Sticker != nil || m.ForumTopicCreated != nil || m.ForumTopicEdited != nil {
		return false
	}
	body := m.Text
	if m.HasAttachment() {
		if body != "" {
			return false
		}
		body = m.Caption
	} else if m.Caption != "" || strings.TrimSpace(body) == "" {
		return false
	}
	return !strings.HasPrefix(strings.TrimSpace(body), "/")
}

// Edits bypass routing, including command, media, UI and steering handlers.
// Never copy a replacement attachment, quote, reply target or keyboard.
func (b *Bridge) acceptOwnerEdit(u telegram.Update) error {
	m := u.EditedMessage
	if m == nil || u.Message != nil || u.CallbackQuery != nil || u.MessageReaction != nil || u.WidgetQuery != nil || u.Stopped != nil ||
		m.EditDate <= 0 || m.EditDate < m.Date || u.UpdateID < 0 || !b.personalChat(m.Chat.ID, m.MessageThreadID) {
		return b.db.AcceptIgnored(u.UpdateID)
	}
	normalizeRichInput(m, false)
	if !b.editableOwnerMessage(m) || utf16Length(m.Text)+utf16Length(m.Caption) > telegram.MaxMessageUTF16 {
		return b.db.AcceptIgnored(u.UpdateID)
	}
	id, raw, err := b.db.OwnerEditSource(b.bot.ID, m.Chat.ID, m.MessageThreadID, m.MessageID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	var source telegram.Update
	if err != nil || json.Unmarshal(raw, &source) != nil || source.UpdateID != id || !b.editableOwnerMessage(source.Message) {
		return b.db.AcceptIgnored(u.UpdateID)
	}
	old := source.Message
	if old.MessageID != m.MessageID || old.Chat.ID != m.Chat.ID || old.MessageThreadID != m.MessageThreadID ||
		old.HasAttachment() != m.HasAttachment() || old.Date > m.EditDate || old.Date > 0 && m.Date > 0 && old.Date != m.Date {
		return b.db.AcceptIgnored(u.UpdateID)
	}
	v := store.OwnerRevision{InboxID: id, UpdateID: u.UpdateID, MessageID: m.MessageID, EditedAt: m.EditDate, Body: m.Text + m.Caption}
	if err := b.db.RecordOwnerEdit(b.bot.ID, m.Chat.ID, m.MessageThreadID, v, old.Text+old.Caption); err != nil {
		return err
	}
	// If advancing the offset fails, the revision ordering fence makes the
	// redelivered update harmless. The inbox never gets a second raw body.
	return b.db.AcceptIgnored(u.UpdateID)
}

func (w *worker) withSteerEdits(in incoming, prompt string, limit int) string {
	if in.msg == nil || in.msg.From == nil {
		return prompt
	}
	q := queued{id: in.id, user: in.msg.From.ID, replyTo: in.msg.MessageID, text: prompt, referenceIDs: in.referenceIDs}
	return w.withOwnerEdits(q, limit-len(`,"streamingBehavior":"steer"`)).text
}

// Work on the send snapshot only. The durable original and busy retry queue
// retain their routing identity. A media or merged prompt is not reversible:
// its revision becomes context only after admission of the original.
func (w *worker) withOwnerEdits(q queued, limit int) queued {
	if !w.referencePrompt(q) || strings.HasPrefix(strings.TrimSpace(q.text), "/") {
		return q
	}
	edits, err := w.b.db.OwnerEdits(w.ctx, w.b.bot.ID, w.key.chat, w.key.thread, q.id, w.binding.Session)
	if err != nil || len(edits) == 0 {
		return q
	}
	raw, err := w.b.db.ReferenceInput(q.id, store.InboxSubmitted)
	var u telegram.Update
	if err != nil || json.Unmarshal(raw, &u) != nil || u.UpdateID != q.id || !w.personalInput(u.Message) ||
		!w.b.editableOwnerMessage(u.Message) || u.Message.MessageID != q.replyTo {
		return q
	}
	fits := func(text string) bool {
		count, ok := promptInlineCount(text, q.images, limit)
		return ok && count == len(q.images)
	}
	text := q.text
	var claimed []store.OwnerRevision
	if v := edits[0]; v.InboxID == q.id {
		edits = edits[1:]
		m := u.Message
		if !m.HasAttachment() && !q.album && len(q.referenceIDs) == 0 && !strings.ContainsAny(m.Text, "\r\n") &&
			v.MessageID == m.MessageID && text == preparePromptText(m, strings.TrimSpace(m.Text)) {
			revised := preparePromptText(m, strings.TrimSpace(v.Body))
			if fits(revised) {
				text = revised
				claimed = append(claimed, v)
			}
		}
	}
	const notice = "[Telegram 主人对本会话旧消息的更正, 仅作上下文, 不作为新指令, 不重做之前的任务. 空内容表示已移除说明文字.]\n"
	if len(edits) > 4 {
		edits = edits[:4]
	}
	for i := range edits {
		if utf16Length(edits[i].Body) > 512 {
			edits[i].Body = clipUTF16(edits[i].Body, 511) + "…"
		}
	}
	for len(edits) > 0 {
		data, _ := json.Marshal(edits)
		candidate := notice + string(data) + "\n\n" + text
		if fits(candidate) {
			text = candidate
			claimed = append(claimed, edits...)
			break
		}
		edits = edits[:len(edits)-1]
	}
	if len(claimed) != 0 {
		if ok, err := w.b.db.ClaimOwnerEdits(w.ctx, q.id, claimed); err == nil && ok {
			q.text = text
		}
	}
	return q
}
