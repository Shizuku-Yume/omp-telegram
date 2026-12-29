package bridge

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
)

type panelPending struct {
	ID   string `json:"id"`
	Text string `json:"text,omitempty"`
}

type panelQueueSnapshot struct {
	Once     bool           `json:"once,omitempty"`
	Active   string         `json:"active"`
	Items    []string       `json:"items"`
	Pending  []panelPending `json:"pending"`
	Revision string         `json:"revision"`
}

// Never edit a prepared prompt, a command, or an input already involved in
// admission. All of these also act as barriers for adjacent moves.
func (w *worker) panelEditable(q *queued) bool {
	if q.kind != queuedPrompt || q.text != q.displayText || q.reply != nil || q.finalAction != nil || q.bridgeReview || q.strictCommand || q.nativeName != "" || q.commandAlias != "" ||
		q.preparing || q.album || q.directory != "" || q.cancel != nil || len(q.images) != 0 || q.mediaAttempt != 0 || q.busyRetries != 0 || q.id == w.busyRetryID {
		return false
	}
	if probe := w.research.admission; probe != nil && probe.inbox == q.id {
		return false
	}
	if c := w.research.control; c != nil && c.inbox == q.id {
		return false
	}
	return panelPlainText(q.displayText)
}

func (w *worker) panelQueueRevision() string {
	h := sha256.New()
	for i := range w.queue {
		q := &w.queue[i]
		fmt.Fprintf(h, "%d:%d:%t:%t:%d:%s", q.id, q.kind, q.preparing, w.panelEditable(q), len(q.displayText), q.displayText)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (w *worker) panelQueueView(p *panelCall) {
	s := panelQueueSnapshot{Items: make([]string, len(w.queue)), Pending: make([]panelPending, len(w.queue)), Revision: w.panelQueueRevision()}
	for i := range w.queue {
		q := &w.queue[i]
		s.Items[i] = panelQueuePreview(*q)
		s.Pending[i].ID = fmt.Sprint(q.id)
		if w.panelEditable(q) {
			s.Pending[i].Text = q.displayText
		}
	}
	if w.taskActive() {
		s.Active = w.panelPreview
		if s.Active == "" {
			s.Active = "正在执行任务"
		}
	}
	s.Once = w.panelOnceRunning()
	p.ok(s)
}

func (w *worker) panelQueueChange(p *panelCall) {
	var change struct {
		ID, Revision, Text string
		Delta              int
	}
	const stale = "队列已变化，请刷新后再操作。"
	if json.Unmarshal([]byte(p.Value), &change) != nil || change.Revision != w.panelQueueRevision() {
		p.fail(stale)
		return
	}
	for i := range w.queue {
		q := &w.queue[i]
		if fmt.Sprint(q.id) != change.ID {
			continue
		}
		if p.Action == "queueCancel" {
			if !w.cancelQueuedTask(q.id) {
				p.fail(stale)
				return
			}
			p.ok(map[string]string{"message": "已取消这项任务。"})
			return
		}
		if !w.panelEditable(q) {
			p.fail("这项任务只能取消。")
			return
		}
		if p.Action == "queueMove" {
			j := i + change.Delta
			if (change.Delta != -1 && change.Delta != 1) || j < 0 || j >= len(w.queue) || !w.panelEditable(&w.queue[j]) {
				p.fail("只能与相邻的普通文本任务交换位置。")
				return
			}
			w.queue[i], w.queue[j] = w.queue[j], w.queue[i]
		} else {
			text := strings.TrimSpace(change.Text)
			if !panelPlainText(text) {
				p.fail("请输入不超过 4096 字的普通文本，不能以 / 或 ! 开头。")
				return
			}
			client, ok := w.runtimeClient()
			if !ok {
				p.fail("会话不可用，请刷新后重试。")
				return
			}
			if _, fits := promptInlineCount(text, nil, client.FrameLimit()); !fits {
				p.fail("文本过长，请缩短后重试。")
				return
			}
			q.text, q.displayText = text, text
		}
		p.ok(map[string]string{"message": "队列已更新。"})
		return
	}
	p.fail(stale)
}
