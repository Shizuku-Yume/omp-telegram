package bridge

import (
	"context"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"omp-telegram/internal/store"
	"omp-telegram/internal/telegram"
)

// A recent ordinal can select a picture, but never supplies a file ID. Keep
// only the last confirmed photo group per topic, with no captions or paths.
type albumRecall struct {
	sync.Mutex
	byTopic map[target]recentAlbum
}

type recentAlbum struct {
	until      time.Time
	generation int64
	photos     []telegram.Message
}

var pictureOrdinal = regexp.MustCompile(`第\s*([一二三四五六七八九十]|[1-9]|10)\s*张`)

func pictureNumber(text string) int {
	match := pictureOrdinal.FindAllStringSubmatch(text, 2)
	if len(match) != 1 {
		return 0
	}
	if n, err := strconv.Atoi(match[0][1]); err == nil {
		return n
	}
	return 1 + strings.Index("一二三四五六七八九十", match[0][1])/len("一")
}

func recentPictureNumber(text string) int {
	if !strings.Contains(text, "刚才") && !strings.Contains(text, "刚刚") && !strings.Contains(text, "上组") && !strings.Contains(text, "上一组") {
		return 0
	}
	return pictureNumber(text)
}

func (w *worker) rememberOwnerAlbum(q queued) {
	if len(q.referenceIDs) == 0 {
		return
	}
	raw, err := w.b.db.ReferenceInput(q.id, store.InboxSubmitted)
	var u telegram.Update
	if err != nil || json.Unmarshal(raw, &u) != nil || u.UpdateID != q.id || !w.personalInput(u.Message) || u.Message.From.IsBot {
		return
	}
	album := w.quotedAlbum(w.ctx, *u.Message)
	if len(album) == 1+len(q.referenceIDs) {
		w.b.rememberAlbum(w.key, album)
	}
}

func (b *Bridge) rememberAlbum(key target, messages []telegram.Message) {
	if !b.personalChat(key.chat, key.thread) || len(messages) < 2 || len(messages) > maxAlbumItems || b.db == nil {
		return
	}
	first := messages[0]
	if first.MediaGroupID == "" || first.From == nil || first.MessageID <= 0 ||
		first.From.IsBot && first.From.ID != b.bot.ID || !first.From.IsBot && first.From.ID != key.chat {
		return
	}
	binding, err := b.db.Binding(b.bot.ID, key.chat, key.thread)
	if err != nil || !binding.Running {
		return
	}
	now := time.Now()
	const lifetime = 10 * time.Minute
	album := recentAlbum{until: time.Unix(first.Date, 0).Add(lifetime), generation: binding.Generation, photos: make([]telegram.Message, len(messages))}
	if !now.Before(album.until) || album.until.After(now.Add(lifetime+time.Minute)) {
		return
	}
	for i, m := range messages {
		if m.Chat.Type != "private" || m.Chat.ID != key.chat || m.MessageThreadID != key.thread || m.From == nil || m.From.ID != first.From.ID || m.From.IsBot != first.From.IsBot ||
			m.HasProtectedContent || m.WebAppData != nil || m.ExternalReply != nil || m.MediaGroupID != first.MediaGroupID || len(m.Photo) == 0 ||
			i > 0 && (m.MessageID <= messages[i-1].MessageID || !m.From.IsBot && m.MessageID != messages[i-1].MessageID+1) {
			return
		}
		album.photos[i] = telegram.Message{MessageID: m.MessageID, MessageThreadID: m.MessageThreadID, Chat: m.Chat, From: m.From, Photo: m.Photo, MediaGroupID: m.MediaGroupID}
	}
	cache := &b.recentAlbums
	cache.Lock()
	defer cache.Unlock()
	if cache.byTopic == nil {
		cache.byTopic = make(map[target]recentAlbum)
	}
	for k, old := range cache.byTopic {
		if !now.Before(old.until) {
			delete(cache.byTopic, k)
		}
	}
	if _, ok := cache.byTopic[key]; ok || len(cache.byTopic) < 64 {
		cache.byTopic[key] = album
	}
}

func (w *worker) recentPicture(ctx context.Context, m *telegram.Message, n int) *telegram.Message {
	cache := &w.b.recentAlbums
	cache.Lock()
	album := cache.byTopic[w.key]
	cache.Unlock()
	if n < 1 || n > len(album.photos) || !time.Now().Before(album.until) || m.MessageID <= album.photos[len(album.photos)-1].MessageID {
		return nil
	}
	if r := m.ReplyToMessage; r != nil {
		found := false
		for _, photo := range album.photos {
			if r.MessageID == photo.MessageID && r.MediaGroupID == photo.MediaGroupID && r.From != nil && r.From.ID == photo.From.ID && r.From.IsBot == photo.From.IsBot {
				found = true
				break
			}
		}
		if !found {
			return nil
		}
	}
	binding, err := w.b.db.Binding(w.b.bot.ID, w.key.chat, w.key.thread)
	if err != nil || !binding.Running || binding.Generation != album.generation {
		return nil
	}
	// Ambiguous if any reference disappeared or a newer image intervened.
	refs, err := w.b.db.FindReferences(ctx, w.b.bot.ID, w.key.chat, w.key.thread, "image", "")
	if err != nil || len(refs) < len(album.photos) {
		return nil
	}
	for i, photo := range album.photos {
		if refs[len(album.photos)-1-i].MessageID != photo.MessageID {
			return nil
		}
	}
	return &album.photos[n-1]
}
