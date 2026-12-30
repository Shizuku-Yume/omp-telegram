package bridge

import (
	"omp-telegram/internal/store"
	"omp-telegram/internal/telegram"
	"time"
)

func (b *Bridge) ownerContact(m *telegram.Message) bool {
	return m != nil && m.MessageID > 0 && m.From != nil && !m.From.IsBot && m.Chat.Type == "private" && m.From.ID == m.Chat.ID && b.personalChat(m.Chat.ID, m.MessageThreadID) && m.WebAppData == nil && (m.Text != "" || m.Caption != "" || m.HasAttachment() || m.Sticker != nil || m.VideoNote != nil)
}

func (b *Bridge) recordSignal(signal store.Signal) {
	// Never retry a confirmed delivery because an advisory health metric failed.
	if err := b.db.RecordSignal(signal, time.Now()); err != nil {
		b.storeLog.Warn("personal activity metric unavailable", "event", "contact_signal_failed")
	}
}
