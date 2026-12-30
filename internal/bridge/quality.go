package bridge

import (
	"encoding/json"
	"regexp"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"omp-telegram/internal/store"
	"omp-telegram/internal/telegram"
)

// No arbitrary tags, frames, tool names, error strings or per-request records.
// The last histogram bucket is open-ended. The report reads these bounds too.
var qualityBounds = [...]int64{50, 100, 200, 350, 500, 750, 1000, 1500, 2000, 3000, 5000, 8000, 12000, 20000, 30000, 60000, 120000, 300000}
var qualityZone = time.FixedZone("UTC+8", 8*3600)
var qualityLabel = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.+:/-]{0,95}$`)

type qualityMetric struct {
	Count     int64                         `json:"count"`
	Failed    int64                         `json:"failed,omitempty"`
	Uncertain int64                         `json:"uncertain,omitempty"`
	Buckets   [len(qualityBounds) + 1]int64 `json:"buckets"`
}

type qualityModel struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
	qualityMetric
	Cancelled int64   `json:"cancelled,omitempty"`
	Tokens    int64   `json:"tokens,omitempty"`
	Millis    float64 `json:"millis,omitempty"`
}

type qualityDay struct {
	Bounds  []int64                   `json:"bounds"`
	Metrics map[string]*qualityMetric `json:"metrics"`
	Models  map[string]*qualityModel  `json:"models"`
	Dropped int64                     `json:"dropped,omitempty"`
}

type qualitySample struct {
	kind                         string
	duration                     time.Duration
	failed, uncertain, cancelled bool
	provider, model              string
	tokens                       int64
	millis                       float64
}

func (d *qualityDay) add(s qualitySample) {
	var m *qualityMetric
	if s.kind == "model" {
		key := s.provider + "|" + s.model
		if d.Models[key] == nil && len(d.Models) >= 24 {
			key, s.provider, s.model = "other", "other", "other"
		}
		model := d.Models[key]
		if model == nil {
			model = &qualityModel{Provider: s.provider, Model: s.model}
			d.Models[key] = model
		}
		if s.cancelled {
			model.Cancelled++
		}
		model.Tokens += s.tokens
		model.Millis += s.millis
		m = &model.qualityMetric
	} else {
		m = d.Metrics[s.kind]
		if m == nil {
			m = &qualityMetric{}
			d.Metrics[s.kind] = m
		}
	}
	m.Count++
	if s.failed {
		m.Failed++
	}
	if s.uncertain {
		m.Uncertain++
	}
	if s.duration >= 0 && s.kind != "delivery" && s.kind != "tool" {
		bucket := sort.Search(len(qualityBounds), func(i int) bool { return s.duration <= time.Duration(qualityBounds[i])*time.Millisecond })
		m.Buckets[bucket]++
	}
}

type qualityRecorder struct {
	samples chan qualitySample
	done    chan struct{}
	dropped atomic.Int64
	// Only the pending handoff from poll to dispatch needs an in-memory ID.
	// A collision or restart omits a timing rather than guessing from message dates.
	mu       sync.Mutex
	receipts [1024]struct {
		id int64
		at time.Time
	}
}

func (b *Bridge) qualityReceived(id int64) {
	if q := b.quality; q != nil {
		q.mu.Lock()
		r := &q.receipts[uint64(id)%uint64(len(q.receipts))]
		r.id, r.at = id, time.Now()
		q.mu.Unlock()
	}
}

func (b *Bridge) qualityReceipt(id int64) time.Time {
	if q := b.quality; q != nil {
		q.mu.Lock()
		r := q.receipts[uint64(id)%uint64(len(q.receipts))]
		q.mu.Unlock()
		if r.id == id {
			return r.at
		}
	}
	return time.Time{}
}

func (q *qualityRecorder) observe(s qualitySample) {
	select {
	case q.samples <- s:
	default:
		q.dropped.Add(1)
	}
}

func (b *Bridge) startQuality() {
	b.startQualityWithClock(time.Now)
}

func (b *Bridge) startQualityWithClock(clock func() time.Time) {
	if err := b.db.InitQuality(); err != nil {
		b.storeLog.Warn("personal quality statistics unavailable")
		return
	}
	b.quality = &qualityRecorder{samples: make(chan qualitySample, 512), done: make(chan struct{})}
	go b.runQuality(clock)
}

// Called only after poll, delivery and all worker goroutines have joined.
func (b *Bridge) stopQuality() {
	if q := b.quality; q != nil {
		close(q.samples)
		<-q.done
	}
}

func (b *Bridge) runQuality(clock func() time.Time) {
	q := b.quality
	defer close(q.done)
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	var day string
	var midnight time.Time
	var summary qualityDay
	var dirty bool
	flush := func() bool {
		if !dirty {
			return true
		}
		summary.Dropped += q.dropped.Swap(0)
		data, err := json.Marshal(summary)
		if err != nil || b.db.SaveQualityDay(day, data) != nil {
			b.storeLog.Warn("personal quality statistics not saved")
			return false
		}
		dirty = false
		return true
	}
	// The sole writer loads today's counters once, batches writes and also
	// ages out old days during quiet periods. No database work on an actor.
	rotate := func(now time.Time) bool {
		if now.Before(midnight) && !now.Before(midnight.Add(-24*time.Hour)) {
			return true
		}
		now = now.In(qualityZone)
		next := now.Format(time.DateOnly)
		if !flush() {
			return false
		}
		data, err := b.db.QualityDay(next, now.AddDate(0, 0, -13).Format(time.DateOnly))
		d := qualityDay{Metrics: make(map[string]*qualityMetric), Models: make(map[string]*qualityModel)}
		if err != nil || json.Unmarshal(data, &d) != nil || d.Models == nil || d.Metrics == nil || d.Bounds != nil && !slices.Equal(d.Bounds, qualityBounds[:]) {
			b.storeLog.Warn("personal quality statistics unavailable")
			return false
		}
		d.Bounds = qualityBounds[:]
		midnight = time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, qualityZone)
		day, summary = next, d
		return true
	}
	ready := rotate(clock())
	for {
		select {
		case s, ok := <-q.samples:
			if !ok {
				flush()
				return
			}
			ready = ready && rotate(clock())
			if !ready {
				q.dropped.Add(1)
				continue
			}
			summary.add(s)
			dirty = true
		case <-tick.C:
			ready = rotate(clock())
			if ready {
				flush()
			}
		}
	}
}

type qualityTurn struct {
	received, started, call time.Time
	first, callFirst        bool
	firstLatency            time.Duration
}

func (w *worker) qualityEnabled() bool {
	return w.b != nil && w.b.quality != nil && w.personal()
}

func (w *worker) qualityEvent(e rpcEvent) {
	if !w.taskActive() || !w.qualityEnabled() {
		return
	}
	t := &w.qualityTurn
	switch e.Type {
	case "agent_start":
		now := time.Now()
		if t.started.IsZero() {
			t.started = now
			if !t.received.IsZero() && !now.Before(t.received) {
				w.b.quality.observe(qualitySample{kind: "wait", duration: now.Sub(t.received)})
			}
		}
		t.call, t.callFirst = now, false
	case "turn_start":
		t.call, t.callFirst = time.Now(), false
	case "message_update":
		if !t.callFirst && e.AssistantMessageEvent.Type == "text_delta" && e.AssistantMessageEvent.Delta != "" {
			w.qualityFirstText()
		}
	case "tool_execution_end":
		w.b.quality.observe(qualitySample{kind: "tool", failed: e.IsError})
	}
}

func (w *worker) qualityFirstText() {
	t := &w.qualityTurn
	now := time.Now()
	if !t.first && !t.started.IsZero() {
		w.b.quality.observe(qualitySample{kind: "first", duration: now.Sub(t.started)})
		t.first = true
	}
	if !t.call.IsZero() && !t.callFirst {
		t.firstLatency, t.callFirst = now.Sub(t.call), true
	}
}

// acceptAssistantMessage already reconciles message_end with agent_end.
// Attribute only to the actual assistant, never a configured/default model.
func (w *worker) qualityAssistant(m message, hasText bool) {
	if !w.qualityEnabled() || m.Role != "assistant" {
		return
	}
	t := &w.qualityTurn
	if !t.callFirst && hasText {
		w.qualityFirstText()
	}
	s := qualitySample{kind: "model", duration: -1, provider: m.Provider, model: m.ModelID}
	if !qualityLabel.MatchString(s.provider) || !qualityLabel.MatchString(s.model) {
		s.provider, s.model = "unknown", "unknown"
	}
	if t.callFirst {
		s.duration = t.firstLatency
	}
	t.call, t.callFirst = time.Time{}, false
	switch assistantTerminalState(m) {
	case terminalCancelled:
		s.cancelled = true
	case terminalUncertain:
		s.failed = true
	}
	if m.Usage != nil && m.Usage.Output != nil && *m.Usage.Output > 0 && *m.Usage.Output <= 1<<31 && m.Duration != nil && *m.Duration >= 100 && *m.Duration <= 86400000 {
		s.tokens, s.millis = *m.Usage.Output, *m.Duration
	}
	w.b.quality.observe(s)
}

func (b *Bridge) qualitySpeech(key target, kind string, elapsed time.Duration, err error) {
	if b.quality != nil && b.personalChat(key.chat, key.thread) && (kind == "asr" || kind == "tts") {
		b.quality.observe(qualitySample{kind: kind, duration: elapsed, failed: err != nil})
	}
}

func (b *Bridge) qualityDirect(key target, err error) {
	state := store.OutboxDone
	if err != nil {
		state = store.OutboxFailed
		if telegram.DeliveryUncertain(err) {
			state = store.OutboxUncertain
		}
	}
	b.qualityDelivery(key, state)
}

func (b *Bridge) qualityDelivery(key target, state store.OutboxState) {
	if b.quality != nil && b.personalChat(key.chat, key.thread) {
		b.quality.observe(qualitySample{kind: "delivery", failed: state == store.OutboxFailed, uncertain: state == store.OutboxUncertain})
	}
}
