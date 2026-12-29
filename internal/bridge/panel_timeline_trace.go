package bridge

import (
	"regexp"
	"slices"
	"strings"
	"time"

	"omp-telegram/internal/telegram"
)

const timelineEventLimit = 240

// IDs used for correlating native updates stay inside the actor. No intent,
// argument, transcript, tool output, or native session identifier goes on wire.
type timelineEvent struct {
	Kind       string `json:"kind"`
	At         int64  `json:"at"`
	Name       string `json:"name,omitempty"`
	Status     string `json:"status,omitempty"`
	Duration   int64  `json:"duration,omitempty"`
	Summary    string `json:"summary,omitempty"`
	Done       int    `json:"done,omitempty"`
	Total      int    `json:"total,omitempty"`
	Before     int64  `json:"before,omitempty"`
	parent, id string
}

type timelineLog struct {
	events      []timelineEvent
	omitted     int
	parents     []string
	lastSummary string
	done, total int
}

func (w *worker) timelineLog() *timelineLog {
	t := &w.progress.Trace
	if t.log == nil {
		t.log = &timelineLog{}
	}
	return t.log
}

func (l *timelineLog) add(e timelineEvent) {
	if e.At == 0 {
		e.At = time.Now().UnixMilli()
	}
	if len(l.events) < timelineEventLimit {
		l.events = append(l.events, e)
		return
	}
	l.events[l.omitted%timelineEventLimit] = e
	l.omitted++
}

func (l *timelineLog) ordered() []timelineEvent {
	out := make([]timelineEvent, len(l.events))
	start := l.omitted % timelineEventLimit
	n := copy(out, l.events[start:])
	copy(out[n:], l.events[:start])
	return out
}

var timelineName = regexp.MustCompile(`^[\p{L}\p{N}_-][\p{L}\p{N}_ -]{0,39}$`)

func timelineTool(name, status string, d time.Duration) timelineEvent {
	if !timelineName.MatchString(name) {
		name = "工具"
	}
	return timelineEvent{Kind: "tool", Name: name, Status: status, Duration: max(0, d.Milliseconds())}
}

func (l *timelineLog) rememberParent(parent string) {
	if len(parent) > 256 {
		return
	}
	if len(l.parents) == 64 {
		l.parents = slices.Delete(l.parents, 0, 1)
	}
	l.parents = append(l.parents, parent)
}

func (l *timelineLog) hasParent(parent string) bool { return slices.Contains(l.parents, parent) }

func (l *timelineLog) child(kind, parent, id, status string, duration int64) {
	if len(id) > 160 || len(parent) > 256 {
		return
	}
	for i := len(l.events) - 1; i >= 0; i-- {
		e := &l.events[(l.omitted+i)%timelineEventLimit]
		if e.Kind != kind || e.id != id || e.parent != parent {
			continue
		}
		if e.Status == status {
			e.Duration = max(e.Duration, duration)
			return
		}
		if (status == "running" || status == "pending") && (e.Status == "completed" || e.Status == "failed" || e.Status == "aborted") {
			return
		}
		break
	}
	e := timelineEvent{Kind: kind, parent: parent, id: id, Status: status, Duration: max(0, duration)}
	if timelineName.MatchString(id) {
		e.Name = id
	}
	l.add(e)
}

// Provider-public blocks can still quote a path. Drop such blocks rather
// than retaining a truncated path, URL, or a local file reference.
func timelineSummary(s string) string {
	if strings.ContainsAny(s, `/\`) {
		return ""
	}
	return strings.Clone(telegram.TailForTelegram(strings.TrimSpace(s), 320))
}

func (l *timelineLog) summary(s string) {
	if summary := timelineSummary(s); summary != "" && summary != l.lastSummary {
		l.lastSummary = summary
		l.add(timelineEvent{Kind: "thinking", Summary: summary})
	}
}

func (w *worker) timelineTodo(todo todoProgress) {
	if !w.usesPanelDisplay() || !w.displaySettings().Todo || todo.total == 0 {
		return
	}
	l := w.timelineLog()
	if l.total == todo.total && l.done == todo.closed {
		return
	}
	l.done, l.total = todo.closed, todo.total
	l.add(timelineEvent{Kind: "todo", Done: todo.closed, Total: todo.total})
}
