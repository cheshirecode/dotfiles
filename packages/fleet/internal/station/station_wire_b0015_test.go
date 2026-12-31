package station

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cheshirecode/fleet/internal/hc"
	"github.com/cheshirecode/fleet/internal/mail"
)

func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	orig := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	os.Stderr = w
	defer func() { os.Stderr = orig }()

	fn()
	_ = w.Close()
	var buf bytes.Buffer
	_, _ = io.Copy(&buf, r)
	_ = r.Close()
	return buf.String()
}

func TestCheckBudgets_CoordinatorMechAdvisories(t *testing.T) {
	stateDir := t.TempDir()
	now := time.Date(2026, 12, 31, 14, 0, 0, 0, time.UTC)

	msg, err := mail.Append(stateDir, "lin-orch-1", mail.Message{
		From:    "lin-orch-1",
		To:      "lin-orch-1",
		Kind:    "ask",
		Body:    "check status",
		PeerRef: "t99-gone",
	})
	if err != nil {
		t.Fatalf("mail.Append: %v", err)
	}

	closed := 0
	runner := &fakeRunner{
		terms: []hc.Terminal{
			{
				Address: "t1",
				Name:    "fl2-orch-1",
				State:   "live",
				Status:  &hc.Status{State: "idle"},
				Labels: map[string]string{
					"fleet.lane":    "fleet-orchestrator",
					"fleet.lineage": "lin-orch-1",
				},
			},
			{
				Address: "t2",
				Name:    "fl2-worker-done",
				State:   "exited",
				Status:  &hc.Status{State: "done"},
				Labels: map[string]string{
					"fleet.lane":           "fleet-coder",
					"fleet.lineage":        "lin-worker-done",
					"fleet.parent_lineage": "lin-orch-1",
				},
			},
		},
	}

	srv := NewServer(ServerConfig{
		SocketPath: filepath.Join(t.TempDir(), "station.sock"),
		StateDir:   stateDir,
		HC:         hc.New(runner),
		Options: ServerOptions{
			Now: func() time.Time { return now },
			CloseFunc: func(context.Context, string) error {
				closed++
				return nil
			},
		},
	})

	stderr := captureStderr(t, func() {
		if err := srv.CheckBudgets(context.Background()); err != nil {
			t.Fatalf("CheckBudgets() error: %v", err)
		}
	})

	if closed != 0 {
		t.Fatalf("advisory check must not close terminals, got closed=%d", closed)
	}
	if !strings.Contains(stderr, "advisory auto-close eligible t2 (fl2-worker-done)") {
		t.Fatalf("stderr missing auto-close advisory:\n%s", stderr)
	}
	if !strings.Contains(stderr, "advisory orphaned ask "+msg.ID+" target=t99-gone") {
		t.Fatalf("stderr missing orphaned ask advisory:\n%s", stderr)
	}

	// Verify orphaned ask was not acked or removed.
	unread, err := mail.Inbox(stateDir, "lin-orch-1", true)
	if err != nil {
		t.Fatalf("mail.Inbox: %v", err)
	}
	if len(unread) != 1 || unread[0].ID != msg.ID {
		t.Fatalf("expected ask %s to remain unread, got %+v", msg.ID, unread)
	}
}

func TestCanStartAutoCycle_SendInFlightHold(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 31, 14, 10, 0, 0, time.UTC)
	srv := NewServer(ServerConfig{
		SocketPath: filepath.Join(t.TempDir(), "station.sock"),
		StateDir:   t.TempDir(),
		HC:         hc.New(&fakeRunner{}),
		Options: ServerOptions{
			Now: func() time.Time { return now },
		},
	})

	const key = "lin-send-hold"
	srv.noteSendInFlight(key, now.Add(-5*time.Second))

	ok, _, reason := srv.canStartAutoCycle(context.Background(), "t1", key, now, 0, nil)
	if ok {
		t.Fatalf("canStartAutoCycle() = true during send_in_flight window, want false")
	}
	if !strings.Contains(reason, "send_in_flight") {
		t.Fatalf("reason = %q, want send_in_flight", reason)
	}

	srv.budgetMu.Lock()
	st := srv.respawnStates[key]
	srv.budgetMu.Unlock()
	if st.BackoffStep != 0 {
		t.Fatalf("BackoffStep = %d, want 0 during hold", st.BackoffStep)
	}
	if !strings.Contains(st.LastError, "send_in_flight") {
		t.Fatalf("LastError = %q, want send_in_flight", st.LastError)
	}

	// After DefaultSendInFlightWindow elapses, auto-cycle is allowed.
	ok, _, reason = srv.canStartAutoCycle(context.Background(), "t1", key, now.Add(DefaultSendInFlightWindow), 0, nil)
	if !ok {
		t.Fatalf("canStartAutoCycle() after send window = false (%q), want true", reason)
	}
}

func TestCheckBudgets_LongTurnHold(t *testing.T) {
	t.Parallel()

	t0 := time.Date(2026, 12, 31, 14, 0, 0, 0, time.UTC)
	now := t0
	cycled := 0
	runner := &fakeRunner{
		terms: []hc.Terminal{
			{
				Address: "t1",
				Name:    "fl2-worker-1",
				State:   "live",
				Status:  &hc.Status{State: "working"},
				Labels: map[string]string{
					"fleet.lane":    "fleet-coder",
					"fleet.lineage": "lin-long-turn",
				},
			},
		},
	}

	srv := NewServer(ServerConfig{
		SocketPath: filepath.Join(t.TempDir(), "station.sock"),
		StateDir:   t.TempDir(),
		HC:         hc.New(runner),
		Options: ServerOptions{
			AutoRespawn: true,
			Now:         func() time.Time { return now },
			CycleFunc: func(context.Context, string) error {
				cycled++
				return nil
			},
		},
	})
	if err := srv.CheckBudgets(context.Background()); err != nil {
		t.Fatalf("CheckBudgets() #1 error: %v", err)
	}
	now = t0.Add(DefaultLongTurnThreshold)
	if err := srv.CheckBudgets(context.Background()); err != nil {
		t.Fatalf("CheckBudgets() #2 error: %v", err)
	}

	ok, _, reason := srv.canStartAutoCycle(context.Background(), "t1", "lin-long-turn", now, 0, nil)
	if ok {
		t.Fatalf("canStartAutoCycle() = true during long_turn hold, want false")
	}
	if !strings.Contains(reason, "long_turn") {
		t.Fatalf("reason = %q, want long_turn", reason)
	}
	if cycled != 0 {
		t.Fatalf("cycled = %d, want 0", cycled)
	}

	// Leaving "working" clears the tracked start.
	runner.mu.Lock()
	runner.terms[0].Status = &hc.Status{State: "idle"}
	runner.mu.Unlock()
	now = now.Add(time.Minute)
	if err := srv.CheckBudgets(context.Background()); err != nil {
		t.Fatalf("CheckBudgets() #3 error: %v", err)
	}
	ok, _, reason = srv.canStartAutoCycle(context.Background(), "t1", "lin-long-turn", now, 0, nil)
	if !ok {
		t.Fatalf("canStartAutoCycle() after leaving working = false (%q), want true", reason)
	}
}
