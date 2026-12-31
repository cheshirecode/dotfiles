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
		writeTestStartQueue(t, dir, "1-item.json", `{"id":"1"}`)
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
	writeTestStartQueue(t, dir, "1-start.json", `{"id":"1"}`)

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
