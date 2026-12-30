package bridge

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const (
	maintenancePoll         = 200 * time.Millisecond
	maintenanceProbeTimeout = 100 * time.Millisecond
	maintenanceLifetime     = 120 * time.Second
)

type maintenanceRequest struct {
	Nonce   string `json:"nonce"`
	Expires int64  `json:"expires"`
}

type maintenanceAck struct {
	Nonce string `json:"nonce"`
	PID   int    `json:"pid"`
	Ready bool   `json:"ready"`
}

// Only Run owns the gate. A lease is an immutable local file, not a setting
// restored from the database or a capability available through the panel.
type maintenanceGate struct {
	b            *Bridge
	request, ack string
	next         time.Time
}

func (b *Bridge) newMaintenanceGate() *maintenanceGate {
	g := &maintenanceGate{b: b}
	if b.cfg.DataDir != "" {
		g.request = filepath.Join(b.cfg.DataDir, "maintenance.json")
		g.ack = filepath.Join(b.cfg.DataDir, "maintenance-ready.json")
	}
	return g
}

func (g *maintenanceGate) read(now time.Time) (maintenanceRequest, error) {
	var empty maintenanceRequest
	f, err := os.OpenFile(g.request, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return empty, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return empty, err
	}
	if info.Mode() != 0600 || info.Size() > 256 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return empty, nil
	}
	var r maintenanceRequest
	d := json.NewDecoder(io.LimitReader(f, 257))
	d.DisallowUnknownFields()
	if d.Decode(&r) != nil || d.Decode(new(any)) != io.EOF || len(r.Nonce) != 32 ||
		strings.Trim(r.Nonce, "0123456789abcdef") != "" || r.Expires <= now.Unix() ||
		r.Expires > now.Add(maintenanceLifetime).Unix() || r.Expires > info.ModTime().Add(maintenanceLifetime).Unix() {
		return empty, nil
	}
	return r, nil
}

func (g *maintenanceGate) publish(r maintenanceRequest) bool {
	f, err := os.CreateTemp(filepath.Dir(g.ack), ".maintenance-ready-*")
	if err != nil {
		return false
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(maintenanceAck{Nonce: r.Nonce, PID: os.Getpid(), Ready: true})
	if f.Close() != nil || err != nil {
		return false
	}
	current, err := g.read(time.Now())
	return err == nil && current == r && os.Rename(f.Name(), g.ack) == nil
}

func (g *maintenanceGate) wait(ctx context.Context, r maintenanceRequest) {
	// Keep a monotonic upper bound even if the wall clock is adjusted.
	deadline := time.NewTimer(min(maintenanceLifetime, time.Until(time.Unix(r.Expires, 0))))
	defer deadline.Stop()
	tick := time.NewTicker(maintenancePoll)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-deadline.C:
			return
		case now := <-tick.C:
			current, err := g.read(now)
			// A transient read error is not proof of release.
			if os.IsNotExist(err) || (err == nil && current != r) {
				return
			}
		}
	}
}

// A replacement process must not start restoring workers under a live lease.
func (b *Bridge) awaitMaintenanceRelease(ctx context.Context) bool {
	g := b.newMaintenanceGate()
	if g.request != "" {
		_ = os.Remove(g.ack)
		if r, err := g.read(time.Now()); err == nil && r.Nonce != "" {
			g.wait(ctx, r)
		}
	}
	return ctx.Err() == nil
}

// Hold a read lock only while persisting a completed poll, never during the
// long poll. While parked, Telegram retains the batch at the old offset. It
// must not enter the local pending set cancelled during shutdown/recovery.
func (b *Bridge) admitPoll(ctx context.Context) bool {
	b.maintenance.RLock()
	if ctx.Err() != nil {
		b.maintenance.RUnlock()
		return false
	}
	return true
}

type maintenanceProbe struct {
	votes   chan bool
	release chan struct{}
}

// This is a FIFO actor input, not a snapshot taken by the dispatcher. A yes
// vote parks the actor in this turn until the entire attempt is released.
func (w *worker) parkForMaintenance(p *maintenanceProbe, burst bool) {
	select {
	case <-p.release:
		return
	default:
	}
	idle := !burst && w.maintenanceIdle() && w.maintenanceRuntimeIdle()
	p.votes <- idle // One buffered slot per actor, even after a timeout.
	if idle {
		<-p.release
	}
}

func (w *worker) maintenanceIdle() bool {
	// A connected idle runtime is fine. Do not close it, abort work, flush a
	// burst, or cancel a dialog just to make a maintenance attempt succeed.
	if w.taskActive() || w.sessionControlBusy() || w.awaitingContinuation || w.restoring || w.runtimeResuming ||
		w.runtime == runtimeStarting || w.startIntent != nil || w.btw.active != nil || w.btw.preview != nil ||
		w.steerFence.active || len(w.deferredSteers) != 0 || len(w.steers) != 0 || w.research.admission != nil {
		return false
	}
	if w.ask != nil || w.askSending != 0 || len(w.confirms) != 0 || len(w.followupInputs) != 0 ||
		w.draft.id != 0 || w.draft.cancel != nil || w.previewBusy || w.progressNative.pending != nil ||
		w.panelCall != nil || w.panelModel != nil || w.panelContext.pending || w.panelStop ||
		w.replyStatus.pending != nil || w.providerUsage.pending != nil || w.sub2api.pending != nil ||
		len(w.previewResult) != 0 || len(w.stopCallbackReplies) != 0 {
		return false
	}
	if len(w.input) != 0 || len(w.queue) != 0 || len(w.albums) != 0 || len(w.albumEvents) != 0 ||
		len(w.mediaResults) != 0 || len(w.sendResults) != 0 || len(w.hostRequests) != 0 ||
		w.hostBatch != nil || len(w.hostDeferred) != 0 || w.rpcOperationActive || len(w.rpcOperations) != 0 ||
		len(w.operations) != 0 || w.rpcExitPendingClientID != 0 || w.busyProbeActive || w.idleProbe.cancel != nil {
		return false
	}
	return w.nativeControl == nil && w.nativeCatalog.cancel == nil && w.nativeHelp.done == nil &&
		w.autoSessionName == nil && !w.autoSessionNameInputPending && !w.topicRenamePending && w.workspaceMove == nil &&
		w.argsApply == nil && !w.argsResuming && w.resumeCancel == nil && w.exportCancel == nil && w.deleteCancel == nil &&
		w.bindingNameCancel == nil && w.doctorCancel == nil && w.updateResult == nil && !w.forgetPending &&
		len(w.forgetRequests) == 0 && len(w.forgetResults) == 0
}

// An idle actor does not prove the native runtime has settled its own async
// work. Match the reader boundary without consuming or reordering events.
func (w *worker) maintenanceRuntimeIdle() bool {
	if w.client == nil {
		return true
	}
	ctx, cancel := context.WithTimeout(w.ctx, maintenanceProbeTimeout)
	defer cancel()
	state, through, err := w.client.CallWithEventBoundary(ctx, "get_state", nil)
	if err != nil || through != w.rpcEventsConsumed {
		return false
	}
	idle, valid := confirmedRuntimeIdle(state)
	return idle && valid
}

func (b *Bridge) maintenanceQueuesIdle(ctx context.Context) bool {
	var busy bool
	err := b.db.DB.QueryRowContext(ctx, `SELECT
		EXISTS(SELECT 1 FROM inbox WHERE state IN ('pending','submitted')) OR
		EXISTS(SELECT 1 FROM outbox WHERE state IN ('pending','sending')) OR
		EXISTS(SELECT 1 FROM outbox WHERE state='done' AND message_id>0 AND header_editable=1 AND header_pending=1) OR
		EXISTS(SELECT 1 FROM outbox WHERE state='done' AND message_id>0 AND actions_pending IN (1,2)) OR
		EXISTS(SELECT 1 FROM followup_requests WHERE expires_at>? AND state IN ('pending','delivered'))`, time.Now().Unix()).Scan(&busy)
	return err == nil && !busy
}

// Run owns both the worker map and dispatch of Telegram, panel and cross-topic
// inputs. A failed attempt must return promptly so Stop and dialog responses
// keep flowing. Only a unanimous, still-current fence can publish readiness.
func (g *maintenanceGate) drain(ctx context.Context, workers map[target]*worker) bool {
	now := time.Now()
	if g.request == "" || now.Before(g.next) {
		return false
	}
	g.next = now.Add(maintenancePoll)
	r, err := g.read(now)
	if err != nil || r.Nonce == "" {
		return false
	}
	b := g.b
	probe, cancel := context.WithTimeout(ctx, maintenanceProbeTimeout)
	defer cancel()
	// Avoid probing any runtime while there are ordinary inputs to service.
	if !b.maintenanceQueuesIdle(probe) {
		return false
	}
	p := &maintenanceProbe{votes: make(chan bool, len(workers)), release: make(chan struct{})}
	defer close(p.release)
	for _, w := range workers {
		if len(w.input) != 0 || !w.tryInput(incoming{maintenance: p}) {
			return false
		}
	}
	for range workers {
		select {
		case idle := <-p.votes:
			if !idle {
				return false
			}
		case <-probe.Done():
			return false
		}
	}
	if !b.maintenance.TryLock() {
		return false
	}
	defer b.maintenance.Unlock()
	if len(b.panelCalls) != 0 || len(b.forgetRequests) != 0 || !b.maintenanceQueuesIdle(probe) {
		return false
	}
	// The votes synchronize these reads; every actor is still parked. Reject
	// an RPC event queued since its actor's idle snapshot.
	for _, w := range workers {
		if c := w.client; c != nil && (c.BufferedOutput() || c.QueuedEventSequence() != w.rpcEventsConsumed) {
			return false
		}
	}
	if probe.Err() != nil || !g.publish(r) {
		return false
	}
	defer os.Remove(g.ack)
	g.wait(ctx, r)
	return true
}
