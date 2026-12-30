package bridge

import (
	"encoding/json"
	"time"

	"omp-telegram/internal/store"
)

type timelineCompact struct {
	started time.Time
	binding store.Binding
	turn    uint64
	manual  bool
}

func (w *worker) beginTimelineCompact() {
	if w.usesPanelDisplay() || w.qualityEnabled() {
		w.timeline.compact = timelineCompact{started: time.Now(), binding: w.binding, manual: true}
	}
}

func (w *worker) endTimelineCompact(err error, cancelled bool) {
	if !w.timeline.compact.manual {
		return
	}
	status := "completed"
	switch {
	case cancelled:
		status = "cancelled"
	case uncertainOperationOutcome(err, false):
		status = "uncertain"
	case err != nil:
		status = "failed"
	}
	w.recordTimelineCompact(status, 0)
}

func (w *worker) timelineCompactEvent(kind string, raw []byte) {
	if kind != "auto_compaction_start" && kind != "auto_compaction_end" || !w.usesPanelDisplay() && !w.qualityEnabled() {
		return
	}
	c := &w.timeline.compact
	// Manual compactions have their own authoritative RPC result.
	if c.manual && w.sessionOp == sessionOperationCompact {
		return
	}
	if kind == "auto_compaction_start" {
		*c = timelineCompact{started: time.Now(), binding: w.binding, turn: w.turn}
		return
	}
	if c.started.IsZero() || c.manual {
		return
	}
	var end struct {
		Aborted      bool
		ErrorMessage string
		Result       *struct{ TokensBefore int64 }
	}
	status, before := "uncertain", int64(0)
	if json.Unmarshal(raw, &end) == nil {
		switch {
		case end.Aborted:
			status = "aborted"
		case end.ErrorMessage != "":
			status = "failed"
		case end.Result != nil:
			status, before = "completed", max(0, end.Result.TokensBefore)
		}
	}
	w.recordTimelineCompact(status, before)
}

func (w *worker) recordTimelineCompact(status string, before int64) {
	c := w.timeline.compact
	w.timeline.compact = timelineCompact{}
	if c.binding.Generation != w.binding.Generation || c.binding.Session != w.binding.Session {
		return
	}
	now := time.Now()
	if w.qualityEnabled() {
		kind := "autoCompact"
		if c.manual {
			kind = "manualCompact"
		}
		w.b.quality.observe(qualitySample{kind: kind, duration: now.Sub(c.started), failed: status != "completed"})
	}
	if !w.usesPanelDisplay() {
		return
	}
	event := timelineEvent{Kind: "compact", At: now.UnixMilli(), Status: status, Before: before, Duration: max(0, now.Sub(c.started).Milliseconds()), Name: "自动压缩"}
	if c.manual {
		event.Name = "手动压缩"
	} else if w.taskActive() && c.turn == w.turn {
		w.timelineLog().add(event)
		return
	}
	// Automatic compaction can finish after the triggering turn did.
	w.saveTimeline(c.binding, &timelineEntry{Started: c.started.UnixMilli(), Duration: event.Duration, Status: status, Events: []timelineEvent{event}})
}
