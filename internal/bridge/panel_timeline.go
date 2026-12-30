package bridge

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"sync/atomic"
	"time"

	"omp-telegram/internal/store"
)

const timelinePageSize = 5

type timelineState struct {
	compact timelineCompact
	tail    chan struct{}
	pending atomic.Int32
	failed  atomic.Bool
}

type timelineEntry struct {
	Started       int64           `json:"started"`
	Duration      int64           `json:"duration"`
	Status        string          `json:"status"`
	Phase         string          `json:"phase,omitempty"`
	Tools         int             `json:"tools,omitempty"`
	Failed        int             `json:"failed,omitempty"`
	Omitted       int             `json:"omitted,omitempty"`
	Events        []timelineEvent `json:"events,omitempty"`
	ArtifactTask  string          `json:"artifactTask,omitempty"`
	ArtifactCount int             `json:"artifactCount,omitempty"`
}

type timelinePage struct {
	Live       *timelineEntry  `json:"live,omitempty"`
	History    []timelineEntry `json:"history,omitempty"`
	Next       string          `json:"next,omitempty"`
	Incomplete bool            `json:"incomplete,omitempty"`
}

func (w *worker) timelinePhase() string {
	switch {
	case w.compacting || w.sessionOp == sessionOperationCompact:
		return "正在整理上下文"
	case w.ask != nil || w.askSending != 0:
		return "等你回复"
	case w.controlOp == controlAbort:
		return "正在停止"
	case w.progress.Retrying:
		return "正在重试"
	case w.awaitingContinuation:
		return "等待继续处理"
	case w.progress.Trace.waiting():
		return "正在等待结果"
	case len(w.progress.ActiveTools) != 0:
		return "正在使用工具"
	case w.progress.Thinking.active && w.displaySettings().Thinking:
		return "正在思考"
	case w.stream.Len() != 0:
		return "正在回复"
	default:
		return "正在处理"
	}
}

func (w *worker) timelineStart() time.Time {
	if w.taskActive() {
		return w.progress.StartedAt
	}
	if w.compacting || w.sessionOp == sessionOperationCompact {
		return w.timeline.compact.started
	}
	return time.Time{}
}

func (w *worker) panelLive() map[string]any {
	started := w.timelineStart()
	if started.IsZero() {
		return nil
	}
	live := map[string]any{"phase": w.timelinePhase(), "elapsed": max(0, int64(time.Since(started).Seconds()))}
	if todo := w.progress.Todo; w.taskActive() && w.displaySettings().Todo && todo.total > 0 {
		live["done"], live["total"] = todo.closed, todo.total
	}
	return live
}

func (e *timelineEntry) filter(d panelDisplay) {
	for i := range e.Events {
		item := &e.Events[i]
		if item.Kind == "child" || item.Kind == "dot" {
			item.Name = traceChildName(item.Name)
		}
	}
	if !d.Thinking || !d.Todo {
		e.Events = slices.DeleteFunc(e.Events, func(event timelineEvent) bool {
			return event.Kind == "thinking" && !d.Thinking || event.Kind == "todo" && !d.Todo
		})
	}
}

func (w *worker) timelineSnapshot(status string) *timelineEntry {
	started := w.timelineStart()
	if started.IsZero() {
		return nil
	}
	now := time.Now()
	e := &timelineEntry{Started: started.UnixMilli(), Duration: max(0, now.Sub(started).Milliseconds()), Status: status}
	if status == "running" {
		e.Phase = w.timelinePhase()
	}
	if !w.taskActive() {
		return e
	}
	e.ArtifactTask = w.artifactTask()
	t := &w.progress.Trace
	e.Tools, e.Failed = t.finished, t.failed
	d := w.displaySettings()
	if t.log != nil {
		e.Events, e.Omitted = t.log.ordered(), t.log.omitted
		e.filter(d)
	}
	if d.Thinking && t.publicSummary != "" {
		if s := timelineSummary(t.publicSummary); s != "" && (t.log == nil || t.log.lastSummary != s) {
			e.Events = append(e.Events, timelineEvent{Kind: "thinking", At: now.UnixMilli(), Summary: s})
		}
	}
	running := sortedProgressTools(w.progress.ActiveTools)
	if len(running) > timelineEventLimit {
		e.Omitted += len(running) - timelineEventLimit
		running = running[:timelineEventLimit]
	}
	for _, tool := range running {
		state := "running"
		if status != "running" {
			state = "uncertain"
		}
		item := timelineTool(traceToolName(tool.Name), state, now.Sub(tool.StartedAt))
		item.At = now.UnixMilli()
		e.Events = append(e.Events, item)
	}
	return e
}

func (w *worker) finishTimeline(status string) {
	if !w.usesPanelDisplay() || !w.taskActive() {
		return
	}
	if e := w.timelineSnapshot(status); e != nil {
		w.saveTimeline(w.binding, e)
	}
}

// Serialize only this worker's writes. The actor never waits on a database
// lock, and an immediate history read fences all previously queued records.
func (w *worker) saveTimeline(binding store.Binding, entry *timelineEntry) {
	if binding.Session == "" || binding.SessionID == "" || w.b.db == nil {
		return
	}
	t := &w.timeline
	if t.pending.Load() >= 32 {
		t.failed.Store(true)
		return
	}
	prev, done := t.tail, make(chan struct{})
	t.tail = done
	t.pending.Add(1)
	w.background.Add(1)
	go func() {
		defer w.background.Done()
		defer t.pending.Add(-1)
		defer close(done)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if prev != nil {
			<-prev
		}
		entry.filter(w.b.panelDisplay())
		data, err := json.Marshal(entry)
		if err != nil || w.b.db.SaveTimeline(ctx, binding, data) != nil {
			t.failed.Store(true)
		}
	}()
}

func (w *worker) panelTimeline(p *panelCall) {
	if p.Generation != 0 && p.Generation != w.binding.Generation {
		p.fail("会话已切换，请刷新。")
		return
	}
	if p.Value == "live" {
		p.ok(timelinePage{Live: w.timelineSnapshot("running")})
		return
	}
	var cursor int64
	if p.Value != "" {
		var err error
		cursor, err = strconv.ParseInt(p.Value, 10, 64)
		if err != nil || cursor <= 0 {
			p.fail("记录位置无效，请刷新。")
			return
		}
	}
	var page timelinePage
	if cursor == 0 {
		page.Live = w.timelineSnapshot("running")
	}
	binding, tail := w.binding, w.timeline.tail
	if binding.Session == "" || binding.SessionID == "" {
		p.ok(page)
		return
	}
	w.background.Add(1)
	go func() {
		defer w.background.Done()
		if tail != nil {
			select {
			case <-tail:
			case <-p.ctx.Done():
				return
			}
		}
		rows, err := w.b.db.Timeline(p.ctx, binding, cursor, timelinePageSize+1)
		page.Incomplete = err != nil || w.timeline.failed.Load()
		display := w.b.panelDisplay()
		if page.Live != nil {
			page.Live.filter(display)
		}
		if len(rows) > timelinePageSize {
			rows = rows[:timelinePageSize]
			page.Next = strconv.FormatInt(rows[len(rows)-1].ID, 10)
		}
		for _, row := range rows {
			var entry timelineEntry
			if json.Unmarshal(row.Entry, &entry) != nil {
				page.Incomplete = true
				continue
			}
			entry.filter(display)
			page.History = append(page.History, entry)
		}
		w.b.fillTimelineArtifacts(p.ctx, binding, &page)
		p.ok(page)
	}()
}
