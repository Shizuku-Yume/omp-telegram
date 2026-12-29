package bridge

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"omp-telegram/internal/telegram"
)

func topicPersonalInput(t *testing.T, w *worker, id int64, text string) incoming {
	t.Helper()
	in := burstInput(id, text)
	in.msg.MessageThreadID = w.key.thread
	raw, err := json.Marshal(telegram.Update{UpdateID: id, Message: in.msg})
	requireStoreOK(t, err)
	requireStoreOK(t, w.b.db.Accept(id, raw))
	return in
}

func TestPersonalTopicFollowupAndSteer(t *testing.T) {
	w, _, _ := privateAskTestWorker(t)
	w.b.cfg.PersonalChat = true
	w.b.cfg.AllowedUsers, w.b.cfg.AllowedChats = []int64{7}, []int64{7}
	root := w.active
	w.handle(topicPersonalInput(t, w, 101, "/followup"))
	result := waitOperation(t, w)
	w.operationReturned(result)
	r, err := w.b.db.FollowupRequest(result.meta.(followupPromptResult).token)
	requireStoreOK(t, err)
	if r.Thread != w.key.thread || r.Thread == 0 || r.State != "delivered" || r.TaskID != root {
		t.Fatal("bare /followup did not open a reply prompt on the active topic")
	}
	foreign := followupTestIncoming(t, w, r, 102, "wrong topic")
	foreign.msg.MessageThreadID++
	w.handle(foreign)
	if queueState(t, w, 102) != "cancelled" {
		t.Fatal("a reply in a different topic claimed the prompt")
	}
	w.handle(followupTestIncoming(t, w, r, 103, "later"))
	w.handle(topicPersonalInput(t, w, 104, "change direction"))
	if len(w.queue) != 1 || w.queue[0].text != "later" || w.queue[0].id != 103 || w.active != root || !w.steerFence.active || queueState(t, w, 104) != "submitted" {
		t.Fatal("reply must queue separately while ordinary text still steers the active task")
	}
}

func TestPersonalTopicPanelAndActivity(t *testing.T) {
	w, f, _ := setupWorkspaceWorker(t)
	w.key.chat = 7
	w.b.cfg.PersonalChat = true
	w.b.cfg.AllowedUsers, w.b.cfg.AllowedChats = []int64{7}, []int64{7}
	w.b.cfg.PanelURL = "https://example.org/panel/"
	w.b.cfg.ActivityCommand = filepath.Join(t.TempDir(), "activity")
	script := `#!/bin/sh
case "$1:$2" in
  reminders:) echo '{"text":"Tomorrow","rows":[[{"text":"Next","callback_data":"pa:list:2"}]]}' ;;
  list:2) echo '{"text":"Friday","rows":[[{"text":"Back","callback_data":"pa:list:1"}]]}' ;;
  *) exit 1 ;;
esac
`
	requireStoreOK(t, os.WriteFile(w.b.cfg.ActivityCommand, []byte(script), 0700))
	w.handle(topicPersonalInput(t, w, 1, "/panel"))
	for _, id := range []int64{2, 3} {
		in := topicPersonalInput(t, w, id, "")
		in.msg.WebAppData = &telegram.WebAppData{Data: "reminders"}
		if id == 2 {
			in.msg.MessageThreadID++
		}
		w.handle(in)
	}
	if queueState(t, w, 2) != "ignored" || queueState(t, w, 3) != "ignored" {
		t.Fatal("retired keyboard data still dispatched a command")
	}
	w.handle(topicPersonalInput(t, w, 8, "/reminders"))
	f.mu.Lock()
	if len(f.messages) != 2 {
		f.mu.Unlock()
		t.Fatal("expected a panel and an activity page")
	}
	panel, page := f.messages[0], f.messages[1]
	f.mu.Unlock()
	if panel["message_thread_id"] != float64(w.key.thread) || page["message_thread_id"] != float64(w.key.thread) || page["text"] != "Tomorrow" {
		t.Fatal("panel or activity page delivered outside its topic")
	}
	markup, err := json.Marshal(page["reply_markup"])
	requireStoreOK(t, err)
	var keyboard telegram.Keyboard
	requireStoreOK(t, json.Unmarshal(markup, &keyboard))
	button := keyboard.InlineKeyboard[0][0].CallbackData
	for i, data := range []string{"pa:list:2", "pa:list:2:t12", button, button} {
		id := int64(i + 4)
		requireStoreOK(t, w.b.db.Accept(id, []byte(`{}`)))
		m := &telegram.Message{MessageID: 2, Chat: telegram.Chat{ID: 7, Type: "private"}, From: &w.b.bot, MessageThreadID: w.key.thread}
		if i == 2 {
			m.MessageThreadID++
		}
		q := &telegram.CallbackQuery{ID: "activity", From: telegram.User{ID: 7}, Data: data, Message: m}
		w.handle(incoming{id: id, msg: m, callback: q})
		if i < 3 && queueState(t, w, id) != "ignored" {
			t.Fatal("accepted activity callback from another topic")
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.messages) != 3 || f.messages[2]["text"] != "Friday" || f.messages[2]["message_id"] != float64(2) || f.messages[2]["chat_id"] != float64(7) {
		t.Fatal("topic button did not update its original reminder page in place")
	}
}
