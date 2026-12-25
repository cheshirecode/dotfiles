package station

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cheshirecode/fleet/internal/bridge"
	"github.com/cheshirecode/fleet/internal/hc"
	"github.com/cheshirecode/fleet/internal/mail"
)

type countingRunner struct {
	fakeRunner
	lsCalls  atomic.Int64
	getCalls atomic.Int64
}

func (c *countingRunner) Run(ctx context.Context, cwd string, args ...string) ([]byte, []byte, int, error) {
	if len(args) > 0 {
		switch args[0] {
		case "ls":
			c.lsCalls.Add(1)
		case "get":
			c.getCalls.Add(1)
		}
	}
	return c.fakeRunner.Run(ctx, cwd, args...)
}

func (c *countingRunner) resetCounts() {
	c.lsCalls.Store(0)
	c.getCalls.Store(0)
}

func TestCheckBudgets_TickSnapshotAvoidsON2HcGet(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	stateDir := t.TempDir()

	// Create 5 live fleet peers with empty ls labels so every naive hc get
	// pass would fork an hc get per peer. All are idle and over budget, and
	// have bridge notes so idle-close gates also run.
	const n = 5
	fullTerms := make([]hc.Terminal, 0, n)
	readByID := make(map[string]string, n)

	for i := 0; i < n; i++ {
		addr := "tPeer" + string(rune('A'+i))
		lin := "lin-peer-" + string(rune('a'+i))
		fullTerms = append(fullTerms, hc.Terminal{
			Address: addr,
			Name:    "fl1-coder-" + string(rune('1'+i)),
			State:   "live",
			PID:     2000 + i,
			Cwd:     stateDir,
			Status:  &hc.Status{State: "idle"},
			Labels: map[string]string{
				"fleet":         "1",
				"fleet.lineage": lin,
				"fleet.harness": "opencode",
				"fleet.gen":     "1",
			},
		})
		readByID[addr] = "160.0K (16%)"
		if _, err := bridge.Write(stateDir, lin, "", "", "# Done\nAll tasks complete.\n"); err != nil {
			t.Fatalf("bridge.Write(%s): %v", lin, err)
		}
	}

	runner := &countingRunner{
		fakeRunner: fakeRunner{
			terms:    fullTerms,
			readByID: readByID,
		},
	}

	srv := NewServer(ServerConfig{
		HC:       hc.New(runner),
		StateDir: stateDir,
		Options: ServerOptions{
			AutoRespawn:    true,
			RespawnTokens:  150000,
			IdleCloseGrace: time.Minute,
			Now:            func() time.Time { return now },
			WorktreeDirty:  func(string) (bool, error) { return false, nil },
			CycleFunc:      func(context.Context, string) error { return nil },
			CloseFunc:      func(context.Context, string) error { return nil },
		},
	})

	// Seed close_warned_at and past idle dwell so every peer enters both
	// idleCloseGate (hasLiveChildren) and tryAutoCycle (hasLiveBoundChildren).
	old := now.Add(-10 * time.Minute)
	srv.budgetMu.Lock()
	for i := 0; i < n; i++ {
		lin := "lin-peer-" + string(rune('a'+i))
		srv.closeIdleSince[lin] = old
		srv.respawnStates[lin] = RespawnState{CloseWarnedAt: &old}
	}
	srv.budgetMu.Unlock()

	if err := srv.CheckBudgets(context.Background()); err != nil {
		t.Fatalf("CheckBudgets() error: %v", err)
	}

	gotGet := runner.getCalls.Load()
	gotLs := runner.lsCalls.Load()
	if gotGet > n {
		t.Fatalf("CheckBudgets issued %d hc get calls for %d peers (want <= %d; O(N^2) fan-out regression)", gotGet, n, n)
	}
	if gotLs > 2 {
		t.Fatalf("CheckBudgets issued %d hc ls calls for %d peers (want <= 2)", gotLs, n)
	}

	// FlushPending should also do at most N hc get calls.
	runner.resetCounts()
	if err := srv.FlushPending(context.Background()); err != nil {
		t.Fatalf("FlushPending() error: %v", err)
	}
	if flushGet := runner.getCalls.Load(); flushGet > n {
		t.Fatalf("FlushPending issued %d hc get calls for %d peers (want <= %d)", flushGet, n, n)
	}
}

func TestRespawnReady_AsyncAndInFlightDedup(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

	runner := &fakeRunner{
		terms: []hc.Terminal{
			{
				Address: "tAsync",
				Name:    "fl1-async-1",
				State:   "live",
				PID:     4242,
				Status:  &hc.Status{State: "idle"},
				Labels: map[string]string{
					"fleet":         "1",
					"fleet.lineage": "lin-async",
					"fleet.harness": "opencode",
				},
			},
			{
				Address: "tOwnerWithChild",
				Name:    "fl1-owner-1",
				State:   "live",
				PID:     4343,
				Status:  &hc.Status{State: "idle"},
				Labels: map[string]string{
					"fleet":         "1",
					"fleet.lineage": "lin-owner",
					"fleet.harness": "opencode",
				},
			},
			{
				Address: "tBoundChild",
				Name:    "fl2-sub-1",
				Parent:  "tOwnerWithChild",
				State:   "live",
				Status:  &hc.Status{State: "working"},
				Labels: map[string]string{
					"fleet":           "1",
					"fleet.lineage":   "lin-sub",
					"fleet.lifecycle": "bound",
				},
			},
		},
		readByID: map[string]string{
			"tAsync":          "160.0K (16%)",
			"tOwnerWithChild": "160.0K (16%)",
		},
	}

	release := make(chan struct{})
	started := make(chan struct{}, 4)
	done := make(chan struct{}, 4)
	var calls atomic.Int64

	sockPath := filepath.Join(t.TempDir(), "station.sock")
	srv := NewServer(ServerConfig{
		HC:         hc.New(runner),
		StateDir:   t.TempDir(),
		SocketPath: sockPath,
		Options: ServerOptions{
			AutoRespawn:   true,
			RespawnTokens: 150000,
			Now:           func() time.Time { return now },
			CycleFunc: func(_ context.Context, _ string) error {
				calls.Add(1)
				started <- struct{}{}
				<-release
				done <- struct{}{}
				return nil
			},
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srvErr := make(chan error, 1)
	go func() {
		srvErr <- srv.Serve(ctx)
	}()

	client := NewClient(sockPath)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := client.Health(ctx); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	// First POST /respawn/ready must return immediately even though CycleFunc blocks.
	start := time.Now()
	resp1, err := client.ReadyToCycle(ctx, ReadyRequest{
		Lineage: "lin-async",
		Address: "tAsync",
		Force:   true,
	})
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("first ReadyToCycle() error: %v", err)
	}
	if elapsed > time.Second {
		t.Fatalf("POST /respawn/ready blocked for %s (must return asynchronously)", elapsed)
	}
	if !resp1.OK || !resp1.ReadyFlag || !resp1.CycleTriggered || resp1.InFlight {
		t.Fatalf("first ReadyToCycle resp = %+v, want ok=true ready_flag=true cycle_triggered=true in_flight=false", resp1)
	}

	// Wait until the background goroutine actually enters CycleFunc.
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("background CycleFunc never started")
	}

	// Second POST /respawn/ready for the same lineage must dedup with cycle_triggered=false and in_flight=true.
	resp2, err := client.ReadyToCycle(ctx, ReadyRequest{
		Lineage: "lin-async",
		Address: "tAsync",
		Force:   true,
	})
	if err != nil {
		t.Fatalf("second ReadyToCycle() error: %v", err)
	}
	if !resp2.OK || !resp2.ReadyFlag || resp2.CycleTriggered || !resp2.InFlight {
		t.Fatalf("second ReadyToCycle resp = %+v, want ok=true ready_flag=true cycle_triggered=false in_flight=true", resp2)
	}

	// Held peer (live bound child) must return cycle_triggered=false with a clear reason.
	respHeld, err := client.ReadyToCycle(ctx, ReadyRequest{
		Lineage: "lin-owner",
		Address: "tOwnerWithChild",
		Force:   true,
	})
	if err != nil {
		t.Fatalf("held ReadyToCycle() error: %v", err)
	}
	if !respHeld.OK || respHeld.CycleTriggered || respHeld.InFlight || respHeld.Reason == "" {
		t.Fatalf("held ReadyToCycle resp = %+v, want cycle_triggered=false in_flight=false with non-empty reason", respHeld)
	}

	// Release the in-flight cycle and confirm it ran exactly once.
	close(release)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("background CycleFunc did not finish after release")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("CycleFunc called %d times, want 1", got)
	}

	cancel()
	if err := <-srvErr; err != nil {
		t.Fatalf("Serve() error: %v", err)
	}
}

func TestLifecyclePreservedOnHcGetError(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

	t.Run("ListPeers marks unknown instead of independent on get error", func(t *testing.T) {
		t.Parallel()
		runner := &fakeRunner{
			terms: []hc.Terminal{
				{Address: "tErr", Name: "fl2-sub-1", State: "live"},
			},
			failGet: map[string]bool{"tErr": true},
		}
		peers, err := ListPeers(context.Background(), hc.New(runner))
		if err != nil {
			t.Fatalf("ListPeers() error: %v", err)
		}
		if len(peers) != 1 {
			t.Fatalf("got %d peers, want 1", len(peers))
		}
		if peers[0].Lifecycle != "unknown" {
			t.Fatalf("Lifecycle = %q, want %q (must never silently default to independent on hc get error)", peers[0].Lifecycle, "unknown")
		}
	})

	t.Run("Server preserves last known bound lifecycle and skips auto-cycle on get error", func(t *testing.T) {
		t.Parallel()
		var mu sync.Mutex
		var cycled []string
		runner := &fakeRunner{
			terms: []hc.Terminal{
				{
					Address: "tBound",
					Name:    "fl2-bound-1",
					State:   "live",
					Status:  &hc.Status{State: "idle"},
					Labels: map[string]string{
						"fleet":           "1",
						"fleet.lineage":   "lin-bound",
						"fleet.lifecycle": "bound",
						"fleet.harness":   "opencode",
					},
				},
			},
			readByID: map[string]string{"tBound": "160.0K (16%)"},
		}
		stateDir := t.TempDir()
		srv := NewServer(ServerConfig{
			HC:       hc.New(runner),
			StateDir: stateDir,
			Options: ServerOptions{
				AutoRespawn:   true,
				RespawnTokens: 150000,
				Now:           func() time.Time { return now },
				CycleFunc: func(_ context.Context, addr string) error {
					mu.Lock()
					cycled = append(cycled, addr)
					mu.Unlock()
					return nil
				},
			},
		})

		// Tick 1 succeeds: server caches tBound -> "bound".
		if err := srv.CheckBudgets(context.Background()); err != nil {
			t.Fatalf("tick 1 CheckBudgets() error: %v", err)
		}

		// Tick 2: hc get fails for tBound and ls entry has empty labels.
		runner.mu.Lock()
		runner.terms[0].Labels = nil
		runner.failGet = map[string]bool{"tBound": true}
		runner.mu.Unlock()

		ts, err := srv.captureTickSnapshot(context.Background())
		if err != nil {
			t.Fatalf("captureTickSnapshot() error: %v", err)
		}
		if got := ts.lifecycles["tBound"]; got != "bound" {
			t.Fatalf("preserved lifecycle = %q, want %q", got, "bound")
		}

		if err := srv.CheckBudgets(context.Background()); err != nil {
			t.Fatalf("tick 2 CheckBudgets() error: %v", err)
		}
		mu.Lock()
		gotCycled := append([]string(nil), cycled...)
		mu.Unlock()
		if len(gotCycled) != 0 {
			t.Fatalf("cycled bound peer on hc get error: %v", gotCycled)
		}
		// Ensure FlushPending does not crash or error with preserved lifecycle.
		_, _ = mail.Append(stateDir, "lin-bound", mail.Message{From: "p", To: "lin-bound", Body: "hi"})
		if err := srv.FlushPending(context.Background()); err != nil {
			t.Fatalf("FlushPending() error: %v", err)
		}
	})

	t.Run("Server skips unknown lifecycle peer when hc get fails on first tick", func(t *testing.T) {
		t.Parallel()
		var cycled atomic.Int64
		runner := &fakeRunner{
			terms: []hc.Terminal{
				{
					Address: "tFreshErr",
					Name:    "fl2-fresh-1",
					State:   "live",
					Status:  &hc.Status{State: "idle"},
				},
			},
			readByID: map[string]string{"tFreshErr": "160.0K (16%)"},
			failGet:  map[string]bool{"tFreshErr": true},
		}
		srv := NewServer(ServerConfig{
			HC:       hc.New(runner),
			StateDir: t.TempDir(),
			Options: ServerOptions{
				AutoRespawn:   true,
				RespawnTokens: 150000,
				Now:           func() time.Time { return now },
				CycleFunc: func(context.Context, string) error {
					cycled.Add(1)
					return nil
				},
			},
		})
		if err := srv.CheckBudgets(context.Background()); err != nil {
			t.Fatalf("CheckBudgets() error: %v", err)
		}
		if cycled.Load() != 0 {
			t.Fatalf("cycled peer with unknown lifecycle on hc get error")
		}
	})
}

func TestHealth_ExposesBuildID(t *testing.T) {
	// Not parallel because it mutates package var BuildID.
	if BuildID != "dev" {
		t.Fatalf("default BuildID = %q, want %q", BuildID, "dev")
	}
	orig := BuildID
	t.Cleanup(func() { BuildID = orig })
	BuildID = "abc1234-test"

	srv := NewServer(ServerConfig{
		SocketPath: "/tmp/test.sock",
	})
	req := httptest.NewRequest(http.MethodGet, "/health", bytes.NewReader(nil))
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /health status = %d, want 200", rec.Code)
	}
	var raw map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode /health JSON: %v", err)
	}
	if got, ok := raw["build_id"].(string); !ok || got != "abc1234-test" {
		t.Fatalf("GET /health build_id = %#v, want %q (body=%s)", raw["build_id"], "abc1234-test", rec.Body.String())
	}
}
