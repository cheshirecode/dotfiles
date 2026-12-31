package station

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cheshirecode/fleet/internal/hc"
	"github.com/cheshirecode/fleet/internal/mail"
)

func testEnv(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func writeTestMergeQueue(t *testing.T, stateDir, name, content string) {
	t.Helper()
	dir := filepath.Join(stateDir, "merge-queue")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir merge-queue: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
		t.Fatalf("write merge-queue/%s: %v", name, err)
	}
}

func writeTestStartQueue(t *testing.T, stateDir, name, content string) {
	t.Helper()
	dir := filepath.Join(stateDir, "queue")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir queue: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
		t.Fatalf("write queue/%s: %v", name, err)
	}
}

func TestHasPendingQueueWork(t *testing.T) {
	t.Parallel()

	t.Run("empty stateDir", func(t *testing.T) {
		t.Parallel()
		has, reason := hasPendingQueueWork(t.TempDir())
		if has || reason != "" {
			t.Fatalf("got (%v, %q), want (false, \"\")", has, reason)
		}
	})

	t.Run("blank stateDir", func(t *testing.T) {
		t.Parallel()
		has, reason := hasPendingQueueWork("")
		if has || reason != "" {
			t.Fatalf("got (%v, %q), want (false, \"\")", has, reason)
		}
	})

	t.Run("merged-only merge queue is empty", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		writeTestMergeQueue(t, dir, "repo.json", `[{"status":"merged"},{"status":"conflicted"},{"status":"failed"}]`)
		has, reason := hasPendingQueueWork(dir)
		if has || reason != "" {
			t.Fatalf("got (%v, %q), want (false, \"\")", has, reason)
		}
	})

	t.Run("queued merge and start queue combined", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		writeTestMergeQueue(t, dir, "repo.json", `[{"status":"queued"},{"status":"merging"},{"status":"merged"}]`)
		writeTestStartQueue(t, dir, "1-item.json", `{"id":"1","buckets":["default"]}`)
		if err := os.MkdirAll(filepath.Join(dir, "queue", "corrupt"), 0o700); err != nil {
			t.Fatalf("mkdir corrupt: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dir, "queue", "corrupt", "bad.json"), []byte("{"), 0o600); err != nil {
			t.Fatalf("write corrupt file: %v", err)
		}

		has, reason := hasPendingQueueWork(dir)
		if !has {
			t.Fatalf("got has=false, want true")
		}
		if !strings.Contains(reason, "2 queued merge(s)") || !strings.Contains(reason, "1 queued start(s)") {
			t.Fatalf("reason = %q, want both merge and start counts", reason)
		}
	})
}

func TestStationIdleNudge_DefaultOffSilence(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		env  map[string]string
	}{
		{name: "unset", env: map[string]string{}},
		{name: "zero", env: map[string]string{IdleCoordinatorNudgeEnv: "0"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			writeTestMergeQueue(t, dir, "repo.json", `[{"status":"queued"}]`)

			base := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
			srv := NewServer(ServerConfig{
				StateDir: dir,
				Options: ServerOptions{
					Getenv: testEnv(tc.env),
					Now:    func() time.Time { return base },
				},
			})

			snaps := []BudgetSnapshot{{
				Address: "tOrch",
				Name:    "fl1-orch",
				Lineage: "lin-orch",
				Lane:    "fleet-orchestrator",
				State:   "live",
				Status:  "idle",
			}}
			srv.checkIdleCoordinators(snaps, base)
			srv.checkIdleCoordinators(snaps, base.Add(10*time.Minute))

			msgs, err := mail.Inbox(dir, "lin-orch", false)
			if err != nil {
				t.Fatalf("mail.Inbox: %v", err)
			}
			if len(msgs) != 0 {
				t.Fatalf("default-off emitted %d msgs (%+v), want 0", len(msgs), msgs)
			}
		})
	}
}

func TestStationIdleNudge_OptInLiveTickNudgeAndDebounce(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	sock := filepath.Join(t.TempDir(), "station.sock")
	writeTestMergeQueue(t, dir, "repo.json", `[{"status":"queued"}]`)

	coord := hc.Terminal{
		Address: "tOrch",
		Name:    "fl1-orch",
		State:   "live",
		Status:  &hc.Status{State: "idle"},
		Labels: map[string]string{
			"fleet":         "1",
			"fleet.lineage": "lin-orch",
			"fleet.lane":    "fleet-orchestrator",
		},
	}

	var nowUnixNano atomic.Int64
	nowUnixNano.Store(time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC).UnixNano())
	srv := NewServer(ServerConfig{
		HC:         hc.New(&fakeRunner{terms: []hc.Terminal{coord}}),
		StateDir:   dir,
		SocketPath: sock,
		Options: ServerOptions{
			AutoRespawn:    false,
			BudgetInterval: 10 * time.Millisecond,
			Getenv: testEnv(map[string]string{
				IdleCoordinatorNudgeEnv:      "1",
				IdleCoordinatorNudgeAfterEnv: "1ms",
			}),
			Now: func() time.Time { return time.Unix(0, nowUnixNano.Load()).UTC() },
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errCh := make(chan error, 1)
	go func() { errCh <- srv.Serve(ctx) }()

	deadline := time.Now().Add(2 * time.Second)
	var msgs []mail.Message
	for time.Now().Before(deadline) {
		// Advance clock past idleAfter on subsequent polls so Observe emits.
		nowUnixNano.Add(int64(5 * time.Millisecond))
		var err error
		msgs, err = mail.Inbox(dir, "lin-orch", false)
		if err != nil {
			t.Fatalf("mail.Inbox: %v", err)
		}
		if len(msgs) > 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("Serve: %v", err)
	}

	if len(msgs) == 0 {
		t.Fatalf("expected live Serve tick to nudge idle coordinator, got 0 msgs")
	}
	if msgs[0].Kind != systemNoticeKind || msgs[0].PeerRef != "tOrch" {
		t.Fatalf("nudge msg = %+v, want kind=%q peerRef=tOrch", msgs[0], systemNoticeKind)
	}
	if !strings.Contains(msgs[0].Body, "1 queued merge(s)") {
		t.Fatalf("nudge body = %q, want pending work reason", msgs[0].Body)
	}
}

func TestStationIdleNudge_ThresholdAndBusyHoldSuppression(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeTestStartQueue(t, dir, "1-start.json", `{"id":"1","buckets":["default"]}`)

	base := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	srv := NewServer(ServerConfig{
		StateDir: dir,
		Options: ServerOptions{
			Getenv: testEnv(map[string]string{
				IdleCoordinatorNudgeEnv:      "1",
				IdleCoordinatorNudgeAfterEnv: "30s",
			}),
			Now: func() time.Time { return base },
		},
	})

	snaps := []BudgetSnapshot{{
		Address: "tOrch",
		Name:    "fl1-orch",
		Lineage: "lin-orch",
		Lane:    "fleet-orchestrator",
		State:   "live",
		Status:  "idle",
	}}

	// Start idle timer at t=0; no nudge before 30s.
	srv.checkIdleCoordinators(snaps, base)
	srv.checkIdleCoordinators(snaps, base.Add(29*time.Second))
	if msgs, _ := mail.Inbox(dir, "lin-orch", false); len(msgs) != 0 {
		t.Fatalf("before threshold got %d msgs, want 0", len(msgs))
	}

	// Set an active busy hold (like `fleet busy`): suppresses nudge and resets timer.
	busyUntil := base.Add(2 * time.Minute)
	srv.budgetMu.Lock()
	srv.respawnStates["lin-orch"] = RespawnState{BusyUntil: &busyUntil, BusyReason: "waiting"}
	srv.budgetMu.Unlock()

	srv.checkIdleCoordinators(snaps, base.Add(45*time.Second))
	srv.checkIdleCoordinators(snaps, base.Add(90*time.Second))
	if msgs, _ := mail.Inbox(dir, "lin-orch", false); len(msgs) != 0 {
		t.Fatalf("during busy hold got %d msgs, want 0", len(msgs))
	}

	// After busy hold expires, idle timer starts fresh (no immediate nudge).
	srv.checkIdleCoordinators(snaps, busyUntil)
	if msgs, _ := mail.Inbox(dir, "lin-orch", false); len(msgs) != 0 {
		t.Fatalf("at busy expiry got %d msgs, want 0 (timer reset)", len(msgs))
	}
	srv.checkIdleCoordinators(snaps, busyUntil.Add(29*time.Second))
	if msgs, _ := mail.Inbox(dir, "lin-orch", false); len(msgs) != 0 {
		t.Fatalf("29s after busy expiry got %d msgs, want 0", len(msgs))
	}

	// At 30s past busy expiry: emits exactly one debounced nudge naming start queue.
	srv.checkIdleCoordinators(snaps, busyUntil.Add(30*time.Second))
	srv.checkIdleCoordinators(snaps, busyUntil.Add(40*time.Second))
	msgs, err := mail.Inbox(dir, "lin-orch", false)
	if err != nil {
		t.Fatalf("mail.Inbox: %v", err)
	}
	if len(msgs) != 1 {
		t.Fatalf("after busy expiry + threshold got %d msgs (%+v), want 1", len(msgs), msgs)
	}
	if !strings.Contains(msgs[0].Body, "1 queued start(s)") {
		t.Fatalf("nudge body = %q, want '1 queued start(s)'", msgs[0].Body)
	}
}

func TestStationIdleNudge_ConfigOnlyEnablesAndHonorsAfter(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeTestMergeQueue(t, dir, "repo.json", `[{"status":"queued"}]`)
	cfgPath := filepath.Join(dir, "config")
	if err := os.WriteFile(cfgPath, []byte("IDLE_COORDINATOR_NUDGE=1\nIDLE_COORDINATOR_NUDGE_AFTER=30s\n"), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	base := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	srv := NewServer(ServerConfig{
		StateDir: dir,
		Options: ServerOptions{
			Getenv: testEnv(map[string]string{
				"HERDR_FLEET_CONFIG": cfgPath,
			}),
			Now: func() time.Time { return base },
		},
	})

	snaps := []BudgetSnapshot{{
		Address: "tOrch",
		Name:    "fl1-orch",
		Lineage: "lin-orch",
		Lane:    "fleet-orchestrator",
		State:   "live",
		Status:  "idle",
	}}
	srv.checkIdleCoordinators(snaps, base)
	srv.checkIdleCoordinators(snaps, base.Add(29*time.Second))
	if msgs, err := mail.Inbox(dir, "lin-orch", false); err != nil {
		t.Fatalf("mail.Inbox: %v", err)
	} else if len(msgs) != 0 {
		t.Fatalf("before config threshold got %d msgs, want 0", len(msgs))
	}

	srv.checkIdleCoordinators(snaps, base.Add(30*time.Second))
	msgs, err := mail.Inbox(dir, "lin-orch", false)
	if err != nil {
		t.Fatalf("mail.Inbox: %v", err)
	}
	if len(msgs) != 1 {
		t.Fatalf("config-only nudge got %d msgs (%+v), want 1", len(msgs), msgs)
	}
}

func TestStationIdleNudge_EnvOverridesConfig(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeTestMergeQueue(t, dir, "repo.json", `[{"status":"queued"}]`)
	cfgPath := filepath.Join(dir, "config")
	if err := os.WriteFile(cfgPath, []byte("IDLE_COORDINATOR_NUDGE=1\nIDLE_COORDINATOR_NUDGE_AFTER=1s\n"), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	base := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	srv := NewServer(ServerConfig{
		StateDir: dir,
		Options: ServerOptions{
			Getenv: testEnv(map[string]string{
				"HERDR_FLEET_CONFIG":    cfgPath,
				IdleCoordinatorNudgeEnv: "0",
			}),
			Now: func() time.Time { return base },
		},
	})

	snaps := []BudgetSnapshot{{
		Address: "tOrch",
		Name:    "fl1-orch",
		Lineage: "lin-orch",
		Lane:    "fleet-orchestrator",
		State:   "live",
		Status:  "idle",
	}}
	srv.checkIdleCoordinators(snaps, base)
	srv.checkIdleCoordinators(snaps, base.Add(10*time.Minute))

	msgs, err := mail.Inbox(dir, "lin-orch", false)
	if err != nil {
		t.Fatalf("mail.Inbox: %v", err)
	}
	if len(msgs) != 0 {
		t.Fatalf("env=0 override emitted %d msgs (%+v), want 0", len(msgs), msgs)
	}
}

func TestStationIdleNudge_ReloadTogglesLiveWithoutDroppingPeers(t *testing.T) {
	t.Parallel()

	dir, err := os.MkdirTemp("/tmp", "fl-nudge-reload-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	stateDir := filepath.Join(dir, "state")
	writeTestMergeQueue(t, stateDir, "repo.json", `[{"status":"queued"}]`)
	cfgPath := filepath.Join(dir, "config")
	if err := os.WriteFile(cfgPath, []byte("AUTO_RESPAWN=1\nIDLE_COORDINATOR_NUDGE=0\nIDLE_COORDINATOR_NUDGE_AFTER=30s\n"), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	coord := hc.Terminal{
		Address: "tOrch",
		Name:    "fl1-orch",
		State:   "live",
		Status:  &hc.Status{State: "idle"},
		Labels: map[string]string{
			"fleet":         "1",
			"fleet.lineage": "lin-orch",
			"fleet.lane":    "fleet-orchestrator",
		},
	}

	base := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	sockPath := filepath.Join(dir, "station.sock")
	srv := NewServer(ServerConfig{
		HC:         hc.New(&fakeRunner{terms: []hc.Terminal{coord}}),
		StateDir:   stateDir,
		SocketPath: sockPath,
		Options: ServerOptions{
			AutoRespawn:    true,
			BudgetInterval: 10 * time.Second,
			Getenv: testEnv(map[string]string{
				"HERDR_FLEET_CONFIG": cfgPath,
			}),
			Now: func() time.Time { return base },
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errCh := make(chan error, 1)
	go func() { errCh <- srv.Serve(ctx) }()

	client := NewClient(sockPath)
	var h1 HealthResponse
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if h, err := client.Health(ctx); err == nil && h.OK {
			h1 = h
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !h1.OK || h1.Peers != 1 {
		t.Fatalf("station did not become healthy with 1 peer: %+v", h1)
	}

	snaps := []BudgetSnapshot{{
		Address: "tOrch",
		Name:    "fl1-orch",
		Lineage: "lin-orch",
		Lane:    "fleet-orchestrator",
		State:   "live",
		Status:  "idle",
	}}
	srv.checkIdleCoordinators(snaps, base)
	srv.checkIdleCoordinators(snaps, base.Add(10*time.Minute))
	if msgs, _ := mail.Inbox(stateDir, "lin-orch", false); len(msgs) != 0 {
		t.Fatalf("before reload got %d msgs, want 0", len(msgs))
	}

	// Enable via POST /reload.
	if err := os.WriteFile(cfgPath, []byte("AUTO_RESPAWN=1\nIDLE_COORDINATOR_NUDGE=1\nIDLE_COORDINATOR_NUDGE_AFTER=15s\n"), 0o600); err != nil {
		t.Fatalf("write config enable: %v", err)
	}
	resp, err := client.Reload(ctx)
	if err != nil {
		t.Fatalf("Reload enable: %v", err)
	}
	if !resp.IdleCoordinatorNudge || resp.IdleCoordinatorNudgeAfter != "15s" {
		t.Fatalf("Reload enable resp = %+v, want enabled=true after=15s", resp)
	}
	if resp.RestartRequired {
		t.Fatalf("unexpected RestartRequired on live auto-respawn station: %+v", resp)
	}
	if h2, err := client.Health(ctx); err != nil || h2.PID != h1.PID || h2.Peers != 1 {
		t.Fatalf("Health after enable reload = %+v (err=%v), want pid=%d peers=1", h2, err, h1.PID)
	}

	srv.checkIdleCoordinators(snaps, base.Add(11*time.Minute))
	srv.checkIdleCoordinators(snaps, base.Add(11*time.Minute+15*time.Second))
	if msgs, err := mail.Inbox(stateDir, "lin-orch", false); err != nil {
		t.Fatalf("mail.Inbox after enable: %v", err)
	} else if len(msgs) != 1 {
		t.Fatalf("after enable reload got %d msgs (%+v), want 1", len(msgs), msgs)
	}

	// Disable again via POST /reload.
	if err := os.WriteFile(cfgPath, []byte("AUTO_RESPAWN=1\nIDLE_COORDINATOR_NUDGE=0\nIDLE_COORDINATOR_NUDGE_AFTER=15s\n"), 0o600); err != nil {
		t.Fatalf("write config disable: %v", err)
	}
	resp, err = client.Reload(ctx)
	if err != nil {
		t.Fatalf("Reload disable: %v", err)
	}
	if resp.IdleCoordinatorNudge {
		t.Fatalf("Reload disable resp = %+v, want enabled=false", resp)
	}
	if h3, err := client.Health(ctx); err != nil || h3.PID != h1.PID || h3.Peers != 1 {
		t.Fatalf("Health after disable reload = %+v (err=%v), want pid=%d peers=1", h3, err, h1.PID)
	}

	srv.checkIdleCoordinators(snaps, base.Add(20*time.Minute))
	srv.checkIdleCoordinators(snaps, base.Add(21*time.Minute))
	if msgs, err := mail.Inbox(stateDir, "lin-orch", false); err != nil {
		t.Fatalf("mail.Inbox after disable: %v", err)
	} else if len(msgs) != 1 {
		t.Fatalf("after disable reload got %d msgs (%+v), want 1", len(msgs), msgs)
	}

	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("Serve exit: %v", err)
	}
}
