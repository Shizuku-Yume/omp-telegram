package bridge

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"omp-telegram/internal/store"
	"omp-telegram/internal/telegram"
)

func privateContextPair() (telegram.Message, telegram.Message) {
	chat := telegram.Chat{ID: 7, Type: "private"}
	return telegram.Message{MessageID: 20, MessageThreadID: 11, From: &telegram.User{ID: 7}, Chat: chat, Text: "这句呢?"},
		telegram.Message{MessageID: 10, MessageThreadID: 11, From: &telegram.User{ID: 21, IsBot: true}, Chat: chat, Date: time.Now().Unix()}
}

func TestPrivateLetterSelectionExcludesGeneratedTraceAndSpoiler(t *testing.T) {
	w := referenceWorker(t)
	m, r := privateContextPair()
	r.RichMessage = json.RawMessage(`{"blocks":[{"type":"paragraph","text":"公开段落"},{"type":"details","summary":"操作","blocks":[{"text":"诊断输出"}]}]}`)
	m.ReplyToMessage = &r
	m.Quote = &telegram.TextQuote{Text: "诊断输出", IsManual: true}
	w.b.normalizeReply(t.Context(), &m)
	if m.Quote != nil || r.Text != "公开段落" || r.RichMessage != nil {
		t.Fatalf("generated trace got through: %+v", m)
	}
	w.b.recordDirectReference(w.key, r, "assistant_text")
	first := "第一次选中" + strings.Repeat("𠮷", 400) + "附言: "
	body := first + "选中这一句\n窗前的猫"
	requireStoreOK(t, w.b.db.SaveLetter(21, 7, 11, 10, body))
	r.RichMessage = json.RawMessage(`{"blocks":[{"type":"spoiler","text":"隐藏的正文"}]}`)
	m.Quote = &telegram.TextQuote{Text: "选中", Position: utf16Length(first), IsManual: true}
	w.b.normalizeReply(t.Context(), &m)
	prompt := preparePromptText(&m, m.Text)
	if !strings.Contains(prompt, "Quote:\n选中\n") || !strings.Contains(prompt, "附言: 选中这一句\n窗前的猫") || strings.Contains(prompt, "第一次") || strings.Contains(prompt, "隐藏") || utf16Length(prompt) > maxReplyContextUnits {
		t.Fatalf("wrong context around selected phrase: %q", prompt)
	}
	m.Quote.Position = 1
	if got := preparePromptText(&m, m.Text); strings.Contains(got, "窗前的猫") || !strings.Contains(got, "Quote:\n选中") {
		t.Fatal("guessed which occurrence the owner picked")
	}
	requireStoreOK(t, w.b.db.SaveLetter(21, 7, 11, 10, ""))
	m.Quote.Text = "隐藏的正文"
	r.Text = m.Quote.Text
	w.b.normalizeReply(t.Context(), &m)
	if strings.Contains(preparePromptText(&m, m.Text), "隐藏") {
		t.Fatal("spoiler-only edit resurrected hidden fallback")
	}
}

func installContextCompanion(t *testing.T, w *worker) {
	t.Helper()
	dir := t.TempDir()
	w.b.cfg.ActivityCommand = filepath.Join(dir, "activity.py")
	w.b.cfg.SpeechCommand = "/bin/false"
	requireStoreOK(t, os.WriteFile(w.b.cfg.ActivityCommand, []byte("#!/bin/false\n"), 0700))
	requireStoreOK(t, os.WriteFile(filepath.Join(dir, "inbound.py"), []byte(`#!/bin/sh
[ "$1" = recording ] && [ "$(cat)" = sample ] || exit 1
printf '%s' '{"events":[{"at":0,"end":1,"speech":"/stop 只是转写"}]}'
`), 0700))
}

type contextDownload struct{ id string }

func (d *contextDownload) Download(_ context.Context, id, destination string, _ int64) error {
	d.id = id
	return os.WriteFile(destination, []byte("sample"), 0600)
}

func TestPrivateBotVoiceReplyTranscribesAsEvidence(t *testing.T) {
	w := referenceWorker(t)
	installContextCompanion(t, w)
	m, r := privateContextPair()
	r.Voice = &telegram.Voice{FileID: "spoken", Duration: 1}
	m.ReplyToMessage = &r
	if !w.quotedMediaPrompt(&m) {
		t.Fatal("bot voice reply bypassed transcription")
	}
	members := []telegram.Message{m}
	companion := w.companionMedia(members)
	d := &contextDownload{}
	input, quoted, err := companion.Prepare(t.Context(), d, t.TempDir(), members, false)
	requireStoreOK(t, err)
	prompt := prepareMediaPrompt(&m, input.Text, quoted)
	if d.id != "spoken" || input.Directory != "" || !strings.Contains(prompt, "[Voice note]") || !strings.Contains(prompt, "/stop 只是转写") || !strings.HasSuffix(prompt, replyContextEnd+"\n\n"+currentMessageTag+"\n"+m.Text) {
		t.Fatalf("voice evidence crossed current-message boundary: %q", prompt)
	}
	r.Voice.Duration = 3601
	if w.quotedMediaPrompt(&m) || len(w.companionMedia(members).Quoted) != 0 {
		t.Fatal("oversize quote was downloadable")
	}
	r.Voice.Duration = 1
	m.ExternalReply = &telegram.ExternalReplyInfo{}
	w.b.normalizeReply(t.Context(), &m)
	if m.ReplyToMessage != nil {
		t.Fatal("external reply survived removal of routing metadata")
	}
}

func TestOwnerAlbumOrdinalFollowsTelegramOrderNotArrival(t *testing.T) {
	w := referenceWorker(t)
	installContextCompanion(t, w)
	requireStoreOK(t, w.b.db.Save(store.Binding{Bot: 21, Chat: 7, Thread: 11, Running: true, Generation: 1}))
	m, item := privateContextPair()
	m.Text = "刚才第二张那个"
	item.From, item.MediaGroupID = m.From, "owner-group"
	for i, file := range []string{"second", "first"} {
		id := int64(i + 1)
		item.MessageID = 12 - id
		item.Photo = []telegram.PhotoSize{{FileID: file}}
		raw, err := json.Marshal(telegram.Update{UpdateID: id, Message: &item})
		requireStoreOK(t, err)
		requireStoreOK(t, w.b.db.Accept(id, raw))
	}
	requireStoreOK(t, w.b.db.Submit(1, 10))
	requireStoreOK(t, w.b.db.Mark(2, store.InboxDone))
	if w.quotedMediaPrompt(&m) {
		t.Fatal("unadmitted inbox data used as media history")
	}
	w.admitReferences(queued{id: 1, user: 7, replyTo: 10, album: true, referenceIDs: []int64{2}})
	if !w.quotedMediaPrompt(&m) || m.ReplyToMessage.Photo[0].FileID != "second" {
		t.Fatal("album used arrival rather than Telegram order")
	}
	_, err := w.b.db.DB.Exec("DELETE FROM personal_references WHERE message_id=10")
	requireStoreOK(t, err)
	m.ReplyToMessage = nil
	if w.quotedMediaPrompt(&m) {
		t.Fatal("partial references silently renumbered album")
	}
}

func TestRecentAlbumOrdinalRequiresCurrentAdmittedGroup(t *testing.T) {
	w := referenceWorker(t)
	installContextCompanion(t, w)
	binding := store.Binding{Bot: 21, Chat: 7, Thread: 11, Running: true, Generation: 1}
	requireStoreOK(t, w.b.db.Save(binding))
	m, first := privateContextPair()
	m.Text = "刚才第二张那个"
	first.MediaGroupID = "group"
	first.Photo = []telegram.PhotoSize{{FileID: "first"}}
	second := first
	second.MessageID++
	second.Photo = []telegram.PhotoSize{{FileID: "second"}}
	for _, item := range []telegram.Message{first, second} {
		w.b.recordDirectReference(w.key, item, "assistant_image")
	}
	w.b.rememberAlbum(w.key, []telegram.Message{first, second})
	current := m
	if !w.quotedMediaPrompt(&current) {
		t.Fatal("recent confirmed ordinal not resolved")
	}
	items, label := w.replyMedia(t.Context(), []telegram.Message{current}, *current.ReplyToMessage)
	if len(items) != 1 || items[0].Photo[0].FileID != "second" || !strings.Contains(label, "第 2 张") {
		t.Fatalf("wrong original: %+v %q", items, label)
	}
	current.ReplyToMessage = &first
	current.Text = "第2张"
	items, _ = w.replyMedia(t.Context(), []telegram.Message{current}, first)
	if len(items) != 1 || items[0].Photo[0].FileID != "second" {
		t.Fatal("reply to the album cover did not select the requested picture")
	}
	for _, text := range []string{"第二张", "刚才第三张", "刚才第一张和第二张", "/stop 刚才第二张"} {
		current = m
		current.Text = text
		if w.quotedMediaPrompt(&current) {
			t.Fatalf("guessed media for %q", text)
		}
	}
	binding.Generation++
	requireStoreOK(t, w.b.db.Save(binding))
	if w.quotedMediaPrompt(&m) {
		t.Fatal("old session album crossed into a replacement worker")
	}
	w.b.rememberAlbum(w.key, []telegram.Message{first, second})
	later := first
	later.MessageID = 15
	later.MediaGroupID = ""
	w.b.recordDirectReference(w.key, later, "assistant_image")
	if w.quotedMediaPrompt(&m) || !strings.Contains(preparePromptText(&m, m.Text), "无法确认") {
		t.Fatal("intervening photo did not invalidate implicit selection")
	}
}
