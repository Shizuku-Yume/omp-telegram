package bridge

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"
)

// Subscription frames may arrive long after a task tool returned. Match the
// parent call within this turn, never a display name or assignment text.
type traceChild struct {
	parent, id, status, intent string
	duration                   time.Duration
}

// Only these fields from the task snapshots are displayable. In particular,
// task, assignment, currentToolArgs, recentOutput and streaming are private.
type childSnapshot struct {
	ID, Status, CurrentToolIntent, LastIntent string
	DurationMS                                int64
	ExitCode                                  *int
	Aborted                                   bool
}

func terminalChild(status string) bool {
	return status == "completed" || status == "failed" || status == "aborted"
}

func (t *personalTrace) childEvent(kind string, raw []byte) {
	var frame struct {
		Payload struct {
			ParentToolCallID string
			ID, Status       string
			Progress         childSnapshot
		}
	}
	if json.Unmarshal(raw, &frame) != nil {
		return
	}
	p := &frame.Payload
	if kind == "subagent_lifecycle" {
		t.updateChild(p.ParentToolCallID, childSnapshot{ID: p.ID, Status: p.Status})
	} else {
		t.updateChild(p.ParentToolCallID, p.Progress)
	}
}

func (t *personalTrace) taskSnapshot(parent string, raw []byte) {
	type result struct {
		Details struct {
			Progress, Results [64]*childSnapshot
		}
	}
	var frame struct{ PartialResult, Result *result }
	if json.Unmarshal(raw, &frame) != nil {
		return
	}
	for _, r := range [...]*result{frame.PartialResult, frame.Result} {
		if r == nil {
			continue
		}
		for _, child := range r.Details.Progress {
			if child != nil {
				t.updateChild(parent, *child)
			}
		}
		for _, child := range r.Details.Results {
			if child == nil {
				continue
			}
			if child.Aborted {
				child.Status = "aborted"
			} else if child.ExitCode != nil {
				child.Status = "completed"
				if *child.ExitCode != 0 {
					child.Status = "failed"
				}
			}
			t.updateChild(parent, *child)
		}
	}
}

func (t *personalTrace) updateChild(parent string, s childSnapshot) {
	if s.ID == "" || len(s.ID) > 160 || parent == "" || len(parent) > 256 {
		return
	}
	switch s.Status {
	case "started":
		s.Status = "running"
	case "pending", "running", "completed", "failed", "aborted":
	default:
		return
	}
	var child *traceChild
	for i := range t.children {
		if t.children[i].parent == parent && t.children[i].id == s.ID {
			child = &t.children[i]
			break
		}
	}
	if child == nil {
		if t.log == nil || !t.log.hasParent(parent) {
			return
		}
		// Keep the status ledger separate from the much smaller display
		// window. Repeated full snapshots must not evict completed siblings.
		if len(t.children) == timelineEventLimit {
			t.childrenOmitted = true
			return
		}
		t.children = append(t.children, traceChild{parent: parent, id: s.ID})
		child = &t.children[len(t.children)-1]
	}
	// A delayed tool snapshot must not undo an observed terminal lifecycle.
	if terminalChild(child.status) && !terminalChild(s.Status) || child.status == "running" && s.Status == "pending" {
		return
	}
	child.status = s.Status
	if s.DurationMS > 0 && s.DurationMS <= math.MaxInt64/int64(time.Millisecond) {
		child.duration = max(child.duration, time.Duration(s.DurationMS)*time.Millisecond)
	}
	if s.CurrentToolIntent != "" {
		child.intent = traceLabel(s.CurrentToolIntent, 64)
	} else if s.LastIntent != "" {
		child.intent = traceLabel(s.LastIntent, 64)
	}
	if t.log != nil {
		t.log.child("child", parent, s.ID, s.Status, child.duration.Milliseconds())
	}
}

// A task tracker can attach an explicit display projection to its tool
// result. A reply means pending review, not that the assignment succeeded.
func (t *personalTrace) delegationSnapshot(raw []byte) {
	var event struct {
		Result struct {
			Details struct {
				Delegations *[64]struct{ ID, Status string }
			}
		}
	}
	if json.Unmarshal(raw, &event) != nil || event.Result.Details.Delegations == nil {
		return
	}
	t.delegations = t.delegations[:0]
	for _, d := range event.Result.Details.Delegations {
		if d.ID != "" && (d.Status == "waiting" || d.Status == "review" || d.Status == "closed") {
			if t.log != nil {
				t.log.child("dot", "", d.ID, d.Status, 0)
			}
			t.delegations = append(t.delegations, traceChild{id: traceChildName(d.ID), status: d.Status})
		}
	}
}

func traceChildName(id string) string {
	if !timelineName.MatchString(id) || unsafeTraceText.MatchString(id) {
		return ""
	}
	return id
}

func (b *Bridge) delegationProgress(tasks []traceChild) string {
	if len(tasks) == 0 {
		return ""
	}
	var closed, review int
	for _, task := range tasks {
		switch task.status {
		case "closed":
			closed++
		case "review":
			review++
		}
	}
	return fmt.Sprintf(b.local("Delegated: %d closed, %d awaiting review, %d awaiting reply", "协作: %d 已结案, %d 待验收, %d 等待回复"), closed, review, len(tasks)-closed-review)
}

func (b *Bridge) childProgress(t *personalTrace) string {
	if len(t.children) == 0 {
		return ""
	}
	var done, failed, stopped int
	for _, child := range t.children {
		switch child.status {
		case "completed":
			done++
		case "failed":
			failed++
		case "aborted":
			stopped++
		}
	}
	var line strings.Builder
	fmt.Fprintf(&line, b.local("Subtasks %d/%d completed", "子任务已完成 %d/%d"), done, len(t.children))
	if failed > 0 {
		fmt.Fprintf(&line, b.local(", %d failed", ", %d 失败"), failed)
	}
	if stopped > 0 {
		fmt.Fprintf(&line, b.local(", %d stopped", ", %d 已停止"), stopped)
	}
	if t.childrenOmitted {
		line.WriteString(b.local(" (partial)", " (部分)"))
	}
	return line.String()
}

func (b *Bridge) traceChildLine(child traceChild) string {
	var phase string
	switch child.status {
	case "waiting":
		phase = b.local("Awaiting reply", "等待回复")
	case "review":
		phase = b.local("Awaiting review", "待验收")
	case "closed":
		phase = b.local("Closed", "已结案")
	case "pending":
		phase = b.local("Pending", "等待中")
	case "running":
		phase = b.local("Running", "进行中")
	case "completed":
		phase = b.local("Completed", "已完成")
	case "failed":
		phase = b.local("Failed", "失败")
	case "aborted":
		phase = b.local("Stopped", "已停止")
	}
	name := traceChildName(child.id)
	if name == "" {
		name = b.local("Task", "任务")
	}
	line := "  ↳ " + name + " · " + phase
	if child.intent != "" {
		line += " · " + child.intent
	}
	return line + traceDuration(child.duration, false)
}
