package station

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cheshirecode/fleet/internal/hc"
	"github.com/cheshirecode/fleet/internal/mail"
)

func TestStormGuard_CrossProcessReloadAndFlock(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "storm.json")

	stationGuard := NewStormGuard(StormGuardOptions{
		Limit:     2,
		Window:    time.Hour,
		StatePath: path,
		Now:       func() time.Time { return now },
	})
	cliGuard := NewStormGuard(StormGuardOptions{
		Limit:     2,
		Window:    time.Hour,
		StatePath: path,
		Now:       func() time.Time { return now },
	})

	// Station records 2 events and latches lin-x.
	stationGuard.Record("lin-x", now)
	stationGuard.Record("lin-x", now)
	if stationGuard.Allow("lin-x") {
		t.Fatalf("expected lin-x to be storm-stopped after 2 records")
	}

	// External CLI process runs ClearStorm (fleet cycle --clear lin-x).
	cliGuard.ClearStorm("lin-x")

	// Running station instance must immediately see the waiver on reload.
	if !stationGuard.Allow("lin-x") {
		t.Fatalf("stationGuard did not reload ClearStorm waiver from disk")
	}
	if got := stationGuard.StoppedLineages(); len(got) != 0 {
		t.Fatalf("StoppedLineages() = %v, want empty after external ClearStorm", got)
	}

	// Separate guard instances recording different lineages must not clobber
	// each other's updates on disk.
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		stationGuard.Record("lin-a", now)
		stationGuard.Record("lin-a", now)
	}()
	go func() {
		defer wg.Done()
		cliGuard.Record("lin-b", now)
		cliGuard.Record("lin-b", now)
	}()
	wg.Wait()

	fresh := NewStormGuard(StormGuardOptions{
		Limit:     2,
		Window:    time.Hour,
		StatePath: path,
		Now:       func() time.Time { return now },
	})
	if fresh.Allow("lin-a") || fresh.Allow("lin-b") {
		t.Fatalf("expected both lin-a and lin-b stopped; stopped=%v", fresh.StoppedLineages())
	}
}

func TestStormGuard_CorruptFileFailsClosed(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "storm.json")
	const corrupt = "{not valid json\n"
	if err := os.WriteFile(path, []byte(corrupt), 0o600); err != nil {
		t.Fatalf("write corrupt storm.json: %v", err)
	}

	g := NewStormGuard(StormGuardOptions{
		Limit:     4,
		Window:    time.Hour,
		StatePath: path,
		Now:       func() time.Time { return now },
	})
	if g.Allow("lin-any") {
		t.Fatalf("Allow() must fail closed (return false) on corrupt storm.json")
	}
	if !g.Stopped("lin-any") {
		t.Fatalf("Stopped() must return true on corrupt storm.json")
	}
	if g.Err() == nil {
		t.Fatalf("Err() must report parse failure on corrupt storm.json")
	}
	if _, err := LoadStoppedLineages(path); err == nil {
		t.Fatalf("LoadStoppedLineages() must return error on corrupt storm.json")
	}

	// Mutating methods must not silently overwrite a corrupt storm.json.
	g.Record("lin-any", now)
	g.ClearStorm("lin-any")
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("re-read corrupt storm.json: %v", err)
	}
	if string(after) != corrupt {
		t.Fatalf("corrupt storm.json was overwritten: got %q, want %q", string(after), corrupt)
	}
}

func TestEvaluateIdleClose_ClearsWarnedAtOnLeaseExpiry(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	nowFn := func() time.Time { return now }

	runner := &fakeRunner{
		terms: []hc.Terminal{
			{
				Address: "tLease", Name: "fl1-coder-1", State: "live", PID: 1234,
				Status: &hc.Status{State: "working"},
				Labels: map[string]string{
					"fleet":         "1",
					"fleet.lineage": "lin-lease",
					"fleet.harness": "opencode",
					"fleet.gen":     "1",
				},
			},
		},
		readByID: map[string]string{"tLease": "160.0K (16%)"},
	}

	srv := NewServer(ServerConfig{
		HC:       hc.New(runner),
		StateDir: t.TempDir(),
		Options: ServerOptions{
			AutoRespawn:   true,
			RespawnTokens: 150000,
			Now:           nowFn,
			CycleFunc: func(_ context.Context, _ string) error {
				return nil
			},
		},
	})

	expired := now.Add(-time.Minute)
	warned := now.Add(-15 * time.Minute)
	closeWarned := now.Add(-15 * time.Minute)
	srv.budgetMu.Lock()
	srv.respawnStates["lin-lease"] = RespawnState{
		BusyUntil:     &expired,
		BusyReason:    "in-flight edit",
		WarnedAt:      &warned,
		CloseWarnedAt: &closeWarned,
	}
	srv.budgetMu.Unlock()

	if err := srv.CheckBudgets(context.Background()); err != nil {
		t.Fatalf("CheckBudgets() error: %v", err)
	}

	// Because WarnedAt was re-armed when evaluateIdleClose cleared the expired
	// BusyUntil, the respawn loop must append a follow-up warning mail.
	msgs, err := mail.Inbox(srv.stateDir, "lin-lease", true)
	if err != nil {
		t.Fatalf("Inbox() error: %v", err)
	}
	if len(msgs) != 1 {
		t.Fatalf("expected 1 re-armed over-budget warning mail after lease expiry, got %d", len(msgs))
	}
	if !strings.Contains(msgs[0].Body, "context budget exceeded") {
		t.Fatalf("unexpected mail body: %q", msgs[0].Body)
	}
}

func TestSaveRespawnStatesLocked_ReturnsError(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	// Plant a regular file where the "respawn" directory must be created so
	// saveRespawnStatesLocked fails deterministically even as root.
	if err := os.WriteFile(filepath.Join(stateDir, "respawn"), []byte("blocker"), 0o600); err != nil {
		t.Fatalf("plant blocker file: %v", err)
	}

	srv := NewServer(ServerConfig{
		StateDir: stateDir,
	})

	srv.budgetMu.Lock()
	err := srv.saveRespawnStatesLocked()
	srv.budgetMu.Unlock()
	if err == nil {
		t.Fatalf("saveRespawnStatesLocked() must return error when persistence fails")
	}

	// HTTP endpoints must fail with 500 rather than returning 200 ok.
	reqBusy := httptest.NewRequest(http.MethodPost, "/respawn/busy", bytes.NewBufferString(`{"lineage":"lin-err","ttl":"5m"}`))
	recBusy := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recBusy, reqBusy)
	if recBusy.Code != http.StatusInternalServerError {
		t.Fatalf("POST /respawn/busy status = %d, want 500", recBusy.Code)
	}

	reqReady := httptest.NewRequest(http.MethodPost, "/respawn/ready", bytes.NewBufferString(`{"lineage":"lin-err"}`))
	recReady := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recReady, reqReady)
	if recReady.Code != http.StatusInternalServerError {
		t.Fatalf("POST /respawn/ready status = %d, want 500", recReady.Code)
	}
}

func TestFlushPending_SkipsBlockedErrorUnknown(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		addr   string
		status string
		want   bool
	}{
		{"tBlocked", "blocked", false},
		{"tError", "error", false},
		{"tUnknown", "unknown", false},
		{"tEmpty", "", false},
		{"tWorking", "working", false},
		{"tIdle", "idle", true},
	}

	terms := make([]hc.Terminal, 0, len(cases))
	for _, tc := range cases {
		var st *hc.Status
		if tc.status != "" {
			st = &hc.Status{State: tc.status}
		}
		terms = append(terms, hc.Terminal{
			Address: tc.addr,
			Name:    "fl1-" + tc.addr,
			State:   "live",
			Status:  st,
			Labels: map[string]string{
				"fleet":         "1",
				"fleet.lineage": "lin-" + tc.addr,
			},
		})
	}

	runner := &fakeRunner{terms: terms}
	stateDir := t.TempDir()
	for _, tc := range cases {
		if _, err := mail.Append(stateDir, "lin-"+tc.addr, mail.Message{
			From: "lin-parent",
			To:   "lin-" + tc.addr,
			Kind: "ask",
			Body: "ping " + tc.addr,
		}); err != nil {
			t.Fatalf("append mail for %s: %v", tc.addr, err)
		}
	}

	srv := NewServer(ServerConfig{
		HC:       hc.New(runner),
		StateDir: stateDir,
		Options:  ServerOptions{Now: func() time.Time { return now }},
	})
	if err := srv.FlushPending(context.Background()); err != nil {
		t.Fatalf("FlushPending() error: %v", err)
	}

	sent := runner.sentMessages()
	if len(sent) != 1 || sent[0][0] != "tIdle" {
		t.Fatalf("FlushPending delivered to %+v, want only [tIdle]", sent)
	}
}

func TestResolveFleetBinaryWith(t *testing.T) {
	t.Parallel()

	t.Run("prefers PATH", func(t *testing.T) {
		got, err := resolveFleetBinaryWith(
			func(name string) (string, error) {
				if name != "fleet" {
					t.Fatalf("unexpected lookup name %q", name)
				}
				return "/usr/local/bin/fleet", nil
			},
			func() (string, error) {
				return "/old/fleet (deleted)", nil
			},
		)
		if err != nil || got != "/usr/local/bin/fleet" {
			t.Fatalf("got (%q, %v), want (/usr/local/bin/fleet, nil)", got, err)
		}
	})

	t.Run("falls back to os.Executable when not on PATH", func(t *testing.T) {
		got, err := resolveFleetBinaryWith(
			func(string) (string, error) { return "", errors.New("not found") },
			func() (string, error) { return "/opt/bin/fleet", nil },
		)
		if err != nil || got != "/opt/bin/fleet" {
			t.Fatalf("got (%q, %v), want (/opt/bin/fleet, nil)", got, err)
		}
	})

	t.Run("refuses deleted fallback binary", func(t *testing.T) {
		if _, err := resolveFleetBinaryWith(
			func(string) (string, error) { return "", errors.New("not found") },
			func() (string, error) { return "/home/user/.local/bin/fleet (deleted)", nil },
		); err == nil {
			t.Fatalf("expected error for deleted fallback executable")
		}
	})
}

func TestServer_WakeDebounce(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	nowFn, advance := w9Clock(now)

	runner := &fakeRunner{
		terms: []hc.Terminal{
			{
				Address: "tChild", Name: "fl1-coder-1", State: "live", PID: 99,
				Status: &hc.Status{State: "blocked"},
				Labels: map[string]string{
					"fleet":                "1",
					"fleet.lineage":        "lin-child",
					"fleet.parent_lineage": "lin-parent",
					"fleet.harness":        "opencode",
				},
			},
		},
		readByID: map[string]string{"tChild": "10.0K (1%)"},
	}

	srv := NewServer(ServerConfig{
		HC:       hc.New(runner),
		StateDir: t.TempDir(),
		Options: ServerOptions{
			AutoRespawn:        true,
			RespawnTokens:      150000,
			Now:                nowFn,
			WakeDebounceWindow: 2 * time.Minute,
		},
	})

	checkCount := func(want int) {
		t.Helper()
		msgs, err := mail.Inbox(srv.stateDir, "lin-parent", true)
		if err != nil {
			t.Fatalf("Inbox(lin-parent): %v", err)
		}
		if len(msgs) != want {
			t.Fatalf("parent wake notices = %d, want %d (msgs=%+v)", len(msgs), want, msgs)
		}
	}

	// Initial blocked edge wakes parent.
	if err := srv.CheckBudgets(context.Background()); err != nil {
		t.Fatalf("CheckBudgets #1: %v", err)
	}
	checkCount(1)

	// Repeated ticks inside debounce window must not spam parent.
	advance(10 * time.Second)
	_ = srv.CheckBudgets(context.Background())
	advance(30 * time.Second)
	_ = srv.CheckBudgets(context.Background())
	checkCount(1)

	// State edge blocked -> error wakes immediately.
	runner.setStatus("tChild", "error")
	advance(10 * time.Second)
	_ = srv.CheckBudgets(context.Background())
	checkCount(2)

	// Same error state inside window is suppressed.
	advance(30 * time.Second)
	_ = srv.CheckBudgets(context.Background())
	checkCount(2)

	// After debounce window elapses, same error state wakes again.
	advance(2 * time.Minute)
	_ = srv.CheckBudgets(context.Background())
	checkCount(3)

	// Clearing via non-alert state ("working") re-arms immediate edge wake.
	runner.setStatus("tChild", "working")
	advance(5 * time.Second)
	_ = srv.CheckBudgets(context.Background())
	checkCount(3)

	runner.setStatus("tChild", "blocked")
	advance(5 * time.Second)
	_ = srv.CheckBudgets(context.Background())
	checkCount(4)
}
