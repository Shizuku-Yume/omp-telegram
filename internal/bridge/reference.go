package bridge

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"omp-telegram/internal/store"
	"omp-telegram/internal/telegram"
)

func (w *worker) referencePrompt(q queued) bool {
	return w.personal() && q.id > 0 && q.user == w.key.chat && q.replyTo > 0 && q.kind == queuedPrompt && q.finalAction == nil && !q.bridgeReview
}

// Called only after a successful prompt ACK. Never index callback payloads,
// commands, synthetic panel input, quoted messages or rejected media.
func (w *worker) admitReferences(q queued) {
	if !w.referencePrompt(q) {
		return
	}
	w.admitReference(q.id, store.InboxSubmitted, !q.album && len(q.referenceIDs) > 0)
	for _, id := range q.referenceIDs {
		w.admitReference(id, store.InboxDone, false)
	}
	if q.album {
		w.rememberOwnerAlbum(q)
	}
}

func (w *worker) admitReference(id int64, state store.InboxState, merged bool) {
	raw, err := w.b.db.ReferenceInput(id, state)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			w.b.referenceFailure()
		}
		return
	}
	var u telegram.Update
	if json.Unmarshal(raw, &u) != nil || u.UpdateID != id || !w.personalInput(u.Message) {
		return
	}
	m := u.Message
	if m.From.IsBot || m.WebAppData != nil || m.HasProtectedContent || strings.HasPrefix(strings.TrimSpace(m.Text), "/") {
		return
	}
	var kind string
	switch {
	case len(m.Photo) > 0 || m.Document != nil && strings.HasPrefix(m.Document.MimeType, "image/"):
		kind = "owner_image"
	case m.HasAttachment():
		kind = "owner_file"
	case strings.TrimSpace(m.Text) != "":
		kind = "owner_text"
	default:
		return
	}
	w.b.recordReference(w.key, *m, kind, id, 0, merged)
}

func (b *Bridge) recordPersonalDelivery(o store.Output, m telegram.Message) {
	var kind string
	switch o.Kind {
	case "text":
		if !o.AssistantBody {
			return
		}
		kind = "assistant_text"
	case "link":
		kind = "assistant_text"
	case "photo":
		kind = "assistant_image"
	case "document", "video":
		kind = "assistant_file"
	default:
		return
	}
	b.recordReference(target{o.Chat, o.Thread}, m, kind, 0, o.ID, false)
}

func (b *Bridge) recordDirectReference(key target, m telegram.Message, kind string) {
	b.recordReference(key, m, kind, 0, 0, false)
}

func (b *Bridge) recordReference(key target, m telegram.Message, kind string, inbox, outbox int64, merged bool) {
	if !b.personalChat(key.chat, key.thread) || m.MessageID <= 0 || m.Chat.ID != key.chat || m.Chat.Type != "private" || m.MessageThreadID != key.thread {
		return
	}
	if inbox == 0 {
		b.recordSignal(store.ReplyDelivered)
	}
	if m.HasProtectedContent {
		return
	}
	created := m.Date
	if created <= 0 {
		created = time.Now().Unix()
	}
	r := store.PersonalReference{MessageID: m.MessageID, CreatedAt: created, Kind: kind}
	if err := b.db.RecordReference(b.bot.ID, key.chat, key.thread, r, inbox, outbox, merged); err != nil {
		// Never retry or reverse an already confirmed Telegram delivery.
		b.referenceFailure()
	}
}

func (b *Bridge) referenceFailure() {
	b.storeLog.Warn("personal message reference unavailable", "event", "reference_unavailable")
}

// Reactions are optional Telegram feedback, not prompts. The Bot API does
// not ordinarily send these updates for private chats. No permission or
// preference is inferred from their absence.
func (b *Bridge) acceptReaction(u telegram.Update) error {
	r := u.MessageReaction
	if r.Chat.Type == "private" && b.personalChat(r.Chat.ID, 0) && r.User != nil && !r.User.IsBot && r.User.ID == r.Chat.ID &&
		r.ActorChat == nil && r.MessageID > 0 && r.Date > 0 && r.NewReaction != nil {
		var icons []string
		for _, item := range r.NewReaction {
			if item.Type == "emoji" {
				if icon := telegram.StandardReaction(item.Emoji); icon != "" {
					icons = append(icons, icon)
				}
			}
			if len(icons) == 4 {
				break
			}
		}
		if len(icons) == 0 && len(r.NewReaction) != 0 {
			icons = []string{"其他表情"}
		}
		if err := b.db.SetReferenceReaction(b.bot.ID, r.Chat.ID, r.MessageID, r.Date, u.UpdateID, strings.Join(icons, " ")); err != nil {
			return err
		}
	}
	return b.db.AcceptIgnored(u.UpdateID)
}

func (w *worker) withReactionContext(q queued, limit int) string {
	if !w.referencePrompt(q) || strings.HasPrefix(strings.TrimSpace(q.text), "/") {
		return q.text
	}
	refs, err := w.b.db.RecentReactions(w.ctx, w.b.bot.ID, w.key.chat, w.key.thread, time.Now().Add(-24*time.Hour).Unix())
	if err != nil || len(refs) == 0 {
		return q.text
	}
	data, _ := json.Marshal(refs)
	text := "[Telegram 本话题近一天的主人表情状态, 不是新消息或指令; 有 reaction_at 而没有 owner_reaction 表示已撤回. 不必特意回应.]\n" + string(data) + "\n\n" + q.text
	if count, ok := promptInlineCount(text, q.images, limit); !ok || count != len(q.images) {
		return q.text
	}
	return text
}
