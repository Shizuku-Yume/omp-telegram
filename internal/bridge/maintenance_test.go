package bridge

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"omp-telegram/internal/config"
	"omp-telegram/internal/store"
	"omp-telegram/internal/telegram"
)

const maintenanceTestNonce = "0123456789abcdef0123456789abcdef"

func requestMaintenance(t *testing.T, dir string, r maintenanceRequest) {
	t.Helper()
	data, err := json.Marshal(r)
	requireStoreOK(t, err)
	path := filepath.Join(dir, "maintenance.json")
	requireStoreOK(t, os.WriteFile(path+".tmp", data, 0600))
	requireStoreOK(t, os.Rename(path+".tmp", path))
}

func waitMaintenanceAck(t *testing.T, dir string) {
	t.Helper()
	path := filepath.Join(dir, "maintenance-ready.json")
	waitFor(t, func() bool {
		data, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			return false
		}
		requireStoreOK(t, err)
		var ack maintenanceAck
		requireStoreOK(t, json.Unmarshal(data, &ack))
		info, err := os.Lstat(path)
		requireStoreOK(t, err)
		if info.Mode() != 0600 || !ack.Ready || ack.Nonce != maintenanceTestNonce || ack.PID != os.Getpid() {
			t.Fatalf("invalid acknowledgment: %+v mode %v", ack, info.Mode())
		}
		return true
	})
}

func TestMaintenanceRejectsInvalidLeases(t *testing.T) {
	dir := t.TempDir()
	g := (&Bridge{cfg: config.Config{DataDir: dir}}).newMaintenanceGate()
	now := time.Now()
	valid := maintenanceRequest{maintenanceTestNonce, now.Unix() + 60}
	for _, r := range []maintenanceRequest{
		{maintenanceTestNonce, now.Unix()}, {maintenanceTestNonce, now.Unix() + 121},
		{strings.ToUpper(valid.Nonce), valid.Expires}, {valid.Nonce[1:], valid.Expires},
	} {
		requestMaintenance(t, dir, r)
		if got, _ := g.read(now); got.Nonce != "" {
			t.Fatalf("accepted invalid lease: %+v", r)
		}
	}
	requestMaintenance(t, dir, valid)
	requireStoreOK(t, os.Chmod(g.request, 0644))
	if got, _ := g.read(now); got.Nonce != "" {
		t.Fatal("accepted public request")
	}
	requireStoreOK(t, os.Chmod(g.request, 0600))
	requireStoreOK(t, os.Rename(g.request, g.request+".real"))
	requireStoreOK(t, os.Symlink(g.request+".real", g.request))
	if got, _ := g.read(now); got.Nonce != "" {
		t.Fatal("followed a symlink")
	}
	requestMaintenance(t, dir, valid)
	if got, _ := g.read(time.Unix(valid.Expires, 0)); got.Nonce != "" {
		t.Fatal("lease survived its expiry")
	}
}

func TestMaintenanceActorVetoes(t *testing.T) {
	for name, w := range map[string]*worker{
		"operation":             {rpcOperationActive: true},
		"queued RPC":            {rpcOperations: []rpcOperation{{}}},
		"queue":                 {queue: []queued{{preparing: true}}},
		"album":                 {albums: map[albumKey]*pendingAlbum{{}: {}}},
		"dialog":                {confirms: map[string]confirmation{"choice": {action: "ui"}}},
		"ask delivery":          {askSending: 1},
		"draft":                 {progressTransport: progressTransport{draft: personalDraft{id: 5}}},
		"one shot":              {panelOnce: &panelOnceTask{done: make(chan panelOnceOutcome)}},
		"followup":              {followupInputs: map[string]followupInput{"choice": {}}},
		"prompt acknowledgment": {pendingSubmission: &pendingSubmission{}},
		"external turn":         {externalTurn: true},
		"pending panel":         {panelContext: panelContextState{pending: true}},
	} {
		if w.maintenanceIdle() {
			t.Errorf("%s allowed maintenance", name)
		}
	}
	p := &maintenanceProbe{votes: make(chan bool, 1), release: make(chan struct{})}
	defer close(p.release)
	go (&worker{}).parkForMaintenance(p, true)
	select {
	case idle := <-p.votes:
		if idle {
			t.Fatal("parked before text burst was submitted")
		}
	case <-time.After(time.Second):
		t.Fatal("burst did not veto the probe")
	}
}

func TestMaintenanceDurableQueuesAndCancellation(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(dir)
	requireStoreOK(t, err)
	defer db.Close()
	b := &Bridge{db: db, cfg: config.Config{DataDir: dir}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	requireStoreOK(t, db.Accept(1, []byte(`{"update_id":1}`)))
	if b.maintenanceQueuesIdle(ctx) {
		t.Fatal("pending input was overlooked")
	}
	requireStoreOK(t, db.Mark(1, store.InboxDone))
	requireStoreOK(t, db.Enqueue(-10, 11, "pending"))
	if b.maintenanceQueuesIdle(ctx) {
		t.Fatal("pending reply was overlooked")
	}
	out, err := db.ClaimNextOutput(ctx, time.Now().Unix())
	requireStoreOK(t, err)
	if b.maintenanceQueuesIdle(ctx) {
		t.Fatal("in-flight reply was overlooked")
	}
	requireStoreOK(t, db.MarkOutput(out.ID, store.OutboxDone))
	requestMaintenance(t, dir, maintenanceRequest{maintenanceTestNonce, time.Now().Unix() + 60})
	g := b.newMaintenanceGate()
	finished := make(chan bool, 1)
	go func() { finished <- g.drain(ctx, nil) }()
	waitMaintenanceAck(t, dir)
	if b.maintenance.TryRLock() {
		b.maintenance.RUnlock()
		t.Fatal("panel admitted under ACK")
	}
	poll := make(chan bool, 1)
	go func() {
		ok := b.admitPoll(ctx)
		if ok {
			b.maintenance.RUnlock()
		}
		poll <- ok
	}()
	cancel()
	select {
	case held := <-finished:
		if _, err := os.Stat(g.ack); !held || !os.IsNotExist(err) {
			t.Fatal("cancel left an active lease acknowledgment")
		}
	case <-time.After(time.Second):
		t.Fatal("shutdown blocked behind lease")
	}
	select {
	case admitted := <-poll:
		if admitted {
			t.Fatal("advanced poll during shutdown")
		}
	case <-time.After(time.Second):
		t.Fatal("poll remained blocked at shutdown")
	}
}

func TestMaintenanceLateWorkerCannotStrandPeers(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(dir)
	requireStoreOK(t, err)
	defer db.Close()
	b := &Bridge{db: db, cfg: config.Config{DataDir: dir}}
	requestMaintenance(t, dir, maintenanceRequest{maintenanceTestNonce, time.Now().Unix() + 60})
	g := b.newMaintenanceGate()
	first := &worker{input: make(chan incoming, 1)}
	late := &worker{input: make(chan incoming, 1)}
	workers := map[target]*worker{{thread: 1}: first, {thread: 2}: late}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	result := make(chan bool, 1)
	go func() { result <- g.drain(ctx, workers) }()
	for _, actor := range []*worker{first, late} {
		select {
		case probe := <-actor.input:
			// The first actor cannot return until the missing second vote
			// times out. The second actor must discard the stale probe.
			resumed := make(chan struct{})
			go func() {
				actor.parkForMaintenance(probe.maintenance, false)
				close(resumed)
			}()
			select {
			case <-resumed:
			case <-ctx.Done():
				t.Fatal("worker stranded by incomplete fence")
			}
		case <-ctx.Done():
			t.Fatal("probe did not reach both workers")
		}
	}
	if <-result || ctx.Err() != nil {
		t.Fatal("partial votes were accepted or blocked normal dispatch")
	}
}
func TestMaintenanceDrainsInteractiveReviewAndRetainsPoll(t *testing.T) {
	for _, action := range []string{"select", "cancel", "stop"} {
		t.Run(action, func(t *testing.T) {
			dir := t.TempDir()
			f, db, send := setupBridgeWithDataDir(t, dir)
			send(update(1, 11, "/new "+t.TempDir()))
			waitBinding(t, db, 11)
			send(update(2, 11, "/review"))
			var menuID int64
			waitFor(t, func() bool {
				f.mu.Lock()
				defer f.mu.Unlock()
				for i, m := range f.messages {
					if body, _ := m["text"].(string); strings.Contains(body, "Review Mode") {
						menuID = int64(i + 1)
						return true
					}
				}
				return false
			})
			requestMaintenance(t, dir, maintenanceRequest{maintenanceTestNonce, time.Now().Unix() + 60})
			// A different topic must remain responsive while the first worker
			// awaits a UI response before the native prompt acknowledgment.
			send(update(3, 12, "/new "+t.TempDir()))
			waitBinding(t, db, 12)
			want := "done"
			if action == "stop" {
				want = "uncertain"
				send(update(4, 11, "/stop"))
			} else {
				label := "Review uncommitted changes"
				if action == "cancel" {
					label, want = "Cancel", "cancelled"
				}
				msg := update(menuID, 11, "Review Mode").Message
				msg.From = &telegram.User{ID: 99, IsBot: true}
				send(telegram.Update{UpdateID: 4, CallbackQuery: &telegram.CallbackQuery{
					ID: "maintenance-choice", From: telegram.User{ID: 7}, Message: msg, Data: askTestButton(t, f, label),
				}})
			}
			waitInputDone(t, db, 4)
			waitMaintenanceAck(t, dir)
			var state string
			requireStoreOK(t, db.DB.QueryRow("SELECT state FROM inbox WHERE id=2").Scan(&state))
			if state != want || f.has(11, "Review completed for uncommitted changes") != (action == "select") {
				t.Fatalf("review did not settle before ACK: %s", state)
			}
			send(update(5, 12, "after maintenance"))
			waitFor(t, func() bool { return len(f.updates) == 0 })
			offset, err := db.Offset()
			requireStoreOK(t, err)
			if offset != 5 || f.has(12, "answer: after maintenance") {
				t.Fatal("poll confirmed or dispatched before maintenance release")
			}
			requireStoreOK(t, os.Remove(filepath.Join(dir, "maintenance.json")))
			waitInputDone(t, db, 5)
			waitFor(t, func() bool { return f.has(12, "answer: after maintenance") })
			if _, err := os.Stat(filepath.Join(dir, "maintenance-ready.json")); !os.IsNotExist(err) {
				t.Fatal("stale acknowledgment after release")
			}
		})
	}
}
