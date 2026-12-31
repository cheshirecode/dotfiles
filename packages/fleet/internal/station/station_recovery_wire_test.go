package station

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cheshirecode/fleet/internal/hc"
	"github.com/cheshirecode/fleet/internal/quota"
)

func TestServe_LoopSupervisor_RegistersAndRecordsHealthyTicks(t *testing.T) {
	t.Parallel()

	tmpDir, err := os.MkdirTemp("/tmp", "fl-rec-wire-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmpDir) })

	base := time.Date(2026, 12, 31, 14, 0, 0, 0, time.UTC)
	var nowUnixNano atomic.Int64
	nowUnixNano.Store(base.UnixNano())

	var logMu sync.Mutex
	var logs []string

	srv := NewServer(ServerConfig{
		HC:            hc.New(&fakeRunner{}),
		StateDir:      filepath.Join(tmpDir, "state"),
		SocketPath:    filepath.Join(tmpDir, "station.sock"),
		FlushInterval: 10 * time.Millisecond,
		Options: ServerOptions{
			AutoRespawn:    true,
			BudgetInterval: 10 * time.Millisecond,
			QuotaInterval:  10 * time.Millisecond,
			QuotaFunc: func(context.Context) quota.QuotaSnapshot {
				return quota.QuotaSnapshot{State: quota.StateOK}
			},
			Now: func() time.Time {
				return time.Unix(0, nowUnixNano.Load()).UTC()
			},
		},
	})
	srv.loopAdvisoryLog = func(format string, args ...any) {
		logMu.Lock()
		logs = append(logs, fmt.Sprintf(format, args...))
		logMu.Unlock()
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errCh := make(chan error, 1)
	go func() { errCh <- srv.Serve(ctx) }()

	tickTime := base.Add(30 * time.Second)
	nowUnixNano.Store(tickTime.UnixNano())

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		fSnap, fOK := srv.loopSupervisor.Snapshot(loopNameFlush)
		bSnap, bOK := srv.loopSupervisor.Snapshot(loopNameBudget)
		qSnap, qOK := srv.loopSupervisor.Snapshot(loopNameQuota)
		if fOK && bOK && qOK &&
			!fSnap.LastTick.Before(tickTime) &&
			!bSnap.LastTick.Before(tickTime) &&
			!qSnap.LastTick.Before(tickTime) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("Serve: %v", err)
	}

	for _, name := range []string{loopNameFlush, loopNameBudget, loopNameQuota} {
		snap, ok := srv.loopSupervisor.Snapshot(name)
		if !ok {
			t.Fatalf("loop %q was not registered in LoopSupervisor", name)
		}
		if snap.LastTick.Before(tickTime) {
			t.Fatalf("loop %q LastTick = %v, want >= %v", name, snap.LastTick, tickTime)
		}
		if snap.RestartCount != 0 || snap.Capped {
			t.Fatalf("loop %q unexpected recovery state: %+v", name, snap)
		}
	}

	logMu.Lock()
	defer logMu.Unlock()
	if len(logs) != 0 {
		t.Fatalf("healthy live ticks emitted unexpected recovery logs: %v", logs)
	}
}

func TestCheckBudgets_LoopSupervisor_FlagsStallWithBoundedStormCap(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 12, 31, 14, 0, 0, 0, time.UTC)
	now := base

	var logMu sync.Mutex
	var logs []string

	srv := NewServer(ServerConfig{
		HC:         hc.New(&fakeRunner{}),
		StateDir:   t.TempDir(),
		SocketPath: filepath.Join(t.TempDir(), "station.sock"),
		Options: ServerOptions{
			Now: func() time.Time { return now },
		},
	})
	srv.loopAdvisoryLog = func(format string, args ...any) {
		logMu.Lock()
		logs = append(logs, fmt.Sprintf(format, args...))
		logMu.Unlock()
	}

	// Register a stalled loop with a small storm cap and explicit backoff so
	// every transition is deterministic.
	if err := srv.loopSupervisor.Register(LoopSpec{
		Name:          loopNameFlush,
		MaxStall:      30 * time.Second,
		MaxRestarts:   2,
		BaseBackoff:   10 * time.Second,
		MaxBackoff:    1 * time.Minute,
		HealthyWindow: 2 * time.Minute,
	}, base); err != nil {
		t.Fatalf("Register: %v", err)
	}
	srv.registerLoop(loopNameBudget, 10*time.Second, base)

	ctx := context.Background()

	// Within MaxStall: no advisory emitted.
	now = base.Add(20 * time.Second)
	if err := srv.CheckBudgets(ctx); err != nil {
		t.Fatalf("CheckBudgets (healthy): %v", err)
	}
	if len(logs) != 0 {
		t.Fatalf("within MaxStall got logs %v, want 0", logs)
	}

	// First stall edge (31s): restart_count=1, backoff=10s.
	now = base.Add(31 * time.Second)
	if err := srv.CheckBudgets(ctx); err != nil {
		t.Fatalf("CheckBudgets (stall 1): %v", err)
	}
	if len(logs) != 1 || !strings.Contains(logs[0], "loop=flush") || !strings.Contains(logs[0], "action=restarted") || !strings.Contains(logs[0], "restart_count=1") {
		t.Fatalf("stall 1 logs = %v, want single restart_count=1 advisory for flush", logs)
	}

	// During backoff (35s < 41s): suppressed, no busy-loop logging.
	now = base.Add(35 * time.Second)
	if err := srv.CheckBudgets(ctx); err != nil {
		t.Fatalf("CheckBudgets (backoff): %v", err)
	}
	if len(logs) != 1 {
		t.Fatalf("backoff tick emitted extra log: %v", logs)
	}

	// Second stall edge (41s): restart_count=2, backoff=20s.
	now = base.Add(41 * time.Second)
	if err := srv.CheckBudgets(ctx); err != nil {
		t.Fatalf("CheckBudgets (stall 2): %v", err)
	}
	if len(logs) != 2 || !strings.Contains(logs[1], "action=restarted") || !strings.Contains(logs[1], "restart_count=2") {
		t.Fatalf("stall 2 logs = %v, want restart_count=2 advisory", logs)
	}

	// Past MaxRestarts (61s): storm cap triggers and emits ONE capped advisory.
	now = base.Add(61 * time.Second)
	if err := srv.CheckBudgets(ctx); err != nil {
		t.Fatalf("CheckBudgets (capped 1): %v", err)
	}
	if len(logs) != 3 || !strings.Contains(logs[2], "action=capped") || !strings.Contains(logs[2], "restart_count=2") {
		t.Fatalf("capped 1 logs = %v, want single action=capped advisory", logs)
	}

	// Subsequent stalled ticks remain capped and silent (bounded storm cap).
	for _, offset := range []time.Duration{90 * time.Second, 2 * time.Minute, 5 * time.Minute} {
		now = base.Add(offset)
		if err := srv.CheckBudgets(ctx); err != nil {
			t.Fatalf("CheckBudgets (capped repeat %s): %v", offset, err)
		}
	}
	if len(logs) != 3 {
		t.Fatalf("repeated capped ticks emitted extra advisories: %v", logs)
	}

	snap, ok := srv.loopSupervisor.Snapshot(loopNameFlush)
	if !ok {
		t.Fatalf("flush snapshot missing")
	}
	if !snap.Capped || snap.RestartCount != 2 || snap.LastReason != ReasonStall {
		t.Fatalf("unexpected capped flush snapshot: %+v", snap)
	}

	// Sustained healthy ticks past HealthyWindow reset the cap state and warned latch.
	now = base.Add(6 * time.Minute)
	srv.recordLoopTick(loopNameFlush, now)
	now = base.Add(8*time.Minute + 1*time.Second)
	srv.recordLoopTick(loopNameFlush, now)
	snap, ok = srv.loopSupervisor.Snapshot(loopNameFlush)
	if !ok {
		t.Fatalf("flush snapshot missing after recovery")
	}
	if snap.Capped || snap.RestartCount != 0 {
		t.Fatalf("expected flush recovery reset, got %+v", snap)
	}
}
