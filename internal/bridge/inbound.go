package bridge

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"omp-telegram/internal/media"
	"omp-telegram/internal/telegram"
)

// Installation beside the configured companion is the opt-in. Do not discover
// commands through PATH, a workspace, a symlink or a writable drop directory.
func inboundCommand(activity string) string {
	if !filepath.IsAbs(activity) || filepath.Base(activity) != "activity.py" {
		return ""
	}
	dir := filepath.Dir(activity)
	command := filepath.Join(dir, "inbound.py")
	if real, err := filepath.EvalSymlinks(dir); err != nil || real != dir {
		return ""
	}
	for _, path := range []string{dir, activity, command} {
		info, err := os.Lstat(path)
		if err != nil || info.Mode().Perm()&0022 != 0 || (path != dir && (!info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0)) {
			return ""
		}
	}
	return command
}

func (w *worker) companionInput(m *telegram.Message) bool {
	return w.personalInput(m) && !m.From.IsBot && !m.HasProtectedContent && m.WebAppData == nil && inboundCommand(w.b.cfg.ActivityCommand) != ""
}

func normalizeRecording(m *telegram.Message) bool {
	if m.Audio == nil && m.VideoNote == nil {
		return true
	}
	if m.Audio != nil && m.VideoNote != nil || m.Document != nil || m.Video != nil || m.Voice != nil || len(m.Photo) != 0 || m.Text != "" {
		return false
	}
	if m.Audio != nil {
		d := *m.Audio
		if !strings.HasPrefix(d.MimeType, "audio/") {
			d.MimeType = "audio/unknown"
		}
		m.Document, m.Audio = &d, nil
	} else {
		m.Video, m.VideoNote = m.VideoNote, nil
	}
	return true
}

func (w *worker) quotedMediaPrompt(m *telegram.Message) bool {
	if m == nil || m.ReplyToMessage == nil || m.MediaGroupID != "" {
		return false
	}
	text := strings.TrimSpace(m.Text)
	return text != "" && !strings.HasPrefix(text, "/") && w.companionInput(m) && w.quotedAttachment(m) != nil
}

// Trust only a direct Telegram reply from the owner to their own or this
// bot's message. A quote, external origin, filename or ref alone is not a file.
func (w *worker) quotedAttachment(m *telegram.Message) *telegram.Message {
	if m == nil || m.ExternalReply != nil || m.ReplyToMessage == nil {
		return nil
	}
	r := *m.ReplyToMessage
	if r.MessageID <= 0 || r.MessageID >= m.MessageID || r.Chat.Type != "private" || r.Chat.ID != w.key.chat || r.MessageThreadID != w.key.thread ||
		r.From == nil || r.HasProtectedContent || r.WebAppData != nil || r.ExternalReply != nil || !r.HasAttachment() || r.Voice != nil || !normalizeRecording(&r) {
		return nil
	}
	if r.From.IsBot && (w.b.bot.ID <= 0 || r.From.ID != w.b.bot.ID) || !r.From.IsBot && r.From.ID != w.key.chat {
		return nil
	}
	return &r
}

func (w *worker) companionMedia(members []telegram.Message) *media.Companion {
	for i := range members {
		if !w.personalInput(&members[i]) || members[i].From.IsBot || members[i].HasProtectedContent || members[i].WebAppData != nil {
			return nil
		}
	}
	command := inboundCommand(w.b.cfg.ActivityCommand)
	if command == "" {
		return nil
	}
	c := &media.Companion{Command: command, Speech: w.b.cfg.SpeechCommand, Report: func(elapsed time.Duration, err error) {
		w.b.qualitySpeech(w.key, "asr", elapsed, err)
	}}
	if r := w.quotedAttachment(albumReply(members)); r != nil {
		c.Quoted = []telegram.Message{*r}
	}
	return c
}

// Expand only an admitted owner album whose anchor is still present in the
// bounded reference index. Never search other chats, local directories or
// old transcripts. Bot albums and expired references have only the reply.
func (w *worker) quotedAlbum(ctx context.Context, anchor telegram.Message) []telegram.Message {
	one := []telegram.Message{anchor}
	if anchor.MediaGroupID == "" || anchor.From.IsBot || w.b.db == nil {
		return one
	}
	rows, err := w.b.db.DB.QueryContext(ctx, `SELECT r.message_id, i.id, i.raw
	 FROM personal_references r JOIN inbox i ON i.id=r.inbox_id
	 WHERE r.bot=? AND r.chat=? AND r.thread=? AND r.kind IN ('owner_image','owner_file')
	 AND json_valid(CAST(i.raw AS TEXT)) AND json_extract(CAST(i.raw AS TEXT),'$.message.media_group_id')=?
	 ORDER BY r.message_id LIMIT ?`, w.b.bot.ID, w.key.chat, w.key.thread, anchor.MediaGroupID, maxAlbumItems+1)
	if err != nil {
		return one
	}
	defer rows.Close()
	var album []telegram.Message
	found := false
	for rows.Next() {
		var id, update int64
		var raw []byte
		var u telegram.Update
		if rows.Scan(&id, &update, &raw) != nil || json.Unmarshal(raw, &u) != nil || u.UpdateID != update || !w.personalInput(u.Message) {
			return one
		}
		m := u.Message
		if id <= 0 || id != m.MessageID || m.MediaGroupID != anchor.MediaGroupID || m.From.IsBot || m.HasProtectedContent || m.WebAppData != nil || m.ExternalReply != nil || !m.HasAttachment() || m.Voice != nil || !normalizeRecording(m) {
			return one
		}
		if id == anchor.MessageID {
			found = true
			m = &anchor
		}
		album = append(album, *m)
	}
	if !found || rows.Err() != nil || len(album) > maxAlbumItems {
		return one
	}
	return album
}
