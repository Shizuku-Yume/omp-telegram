package bridge

import (
	"encoding/json"
	"slices"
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

func (t *personalTrace) hasParent(id string) bool {
	for _, calls := range [][]traceCall{t.running, t.recent} {
		for _, call := range calls {
			if call.id == id {
				return true
			}
		}
	}
	return false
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
	if s.ID == "" || parent == "" {
		return
	}
	switch s.Status {
	case "started":
		s.Status = "running"
	case "pending", "running", "completed", "failed", "aborted":
	default:
		return
	}
	if t.log != nil && t.log.hasParent(parent) {
		t.log.child("child", parent, s.ID, s.Status, s.DurationMS)
	}
	var child *traceChild
	for i := range t.children {
		if t.children[i].parent == parent && t.children[i].id == s.ID {
			child = &t.children[i]
			break
		}
	}
	if child == nil {
		if !t.hasParent(parent) {
			return
		}
		if len(t.children) == traceLimit {
			t.children = slices.Delete(t.children, 0, 1)
		}
		t.children = append(t.children, traceChild{parent: parent, id: s.ID})
		child = &t.children[len(t.children)-1]
	}
	// A delayed tool snapshot must not undo an observed terminal lifecycle.
	if (child.status == "completed" || child.status == "failed" || child.status == "aborted") && (s.Status == "running" || s.Status == "pending") {
		return
	}
	child.status = s.Status
	if s.DurationMS > 0 {
		child.duration = time.Duration(s.DurationMS) * time.Millisecond
	}
	if s.CurrentToolIntent != "" {
		child.intent = menuText(s.CurrentToolIntent, 64)
	} else if s.LastIntent != "" {
		child.intent = menuText(s.LastIntent, 64)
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
			if len(t.delegations) < traceLimit {
				t.delegations = append(t.delegations, traceChild{id: menuText(d.ID, 32), status: d.Status})
			}
		}
	}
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
	line := "  ↳ " + menuText(child.id, 40) + " · " + phase
	if child.intent != "" {
		line += " · " + child.intent
	}
	if child.duration > 0 {
		line += " · " + traceTime(child.duration)
	}
	return line
}
