package station

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cheshirecode/fleet/internal/hc"
	"github.com/cheshirecode/fleet/internal/mail"
	"github.com/cheshirecode/fleet/internal/telemetry"
)

func waitForStationHealth(t *testing.T, ctx context.Context, client *Client) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if h, err := client.Health(ctx); err == nil && h.OK {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("station server did not become healthy within 2s")
}

func TestServe_CoalesceLoneAskUsesAskWindow(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	sockPath := filepath.Join(dir, "station.sock")
	stateDir := filepath.Join(dir, "state")

	runner := &fakeRunner{
		terms: []hc.Terminal{
			{
				Address: "tCoord",
				Name:    "fl0-coord-1",
				State:   "live",
				Status:  &hc.Status{State: "idle"},
				Labels:  map[string]string{"fleet": "1", "fleet.lineage": "lin-coord"},
			},
		},
	}

	srv := NewServer(ServerConfig{
		HC:            hc.New(runner),
		StateDir:      stateDir,
		SocketPath:    sockPath,
		FlushInterval: 30 * time.Second,
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx) }()

	client := NewClient(sockPath)
	waitForStationHealth(t, ctx, client)

	if _, err := mail.Append(stateDir, "lin-coord", mail.Message{
		From: "lin-w1",
		To:   "lin-coord",
		Kind: "ask",
		Body: "need decision",
	}); err != nil {
		t.Fatalf("mail.Append(ask): %v", err)
	}

	start := time.Now()
	if err := client.NotifyMail(ctx); err != nil {
		t.Fatalf("NotifyMail(): %v", err)
	}

	deadline := time.Now().Add(1 * time.Second)
	for time.Now().Before(deadline) {
		if msgs := runner.sentMessages(); len(msgs) > 0 {
			elapsed := time.Since(start)
			if elapsed < 150*time.Millisecond {
				t.Fatalf("lone ask flushed too early after %v, want debounce near DefaultAskCoalesce (%v)", elapsed, mail.DefaultAskCoalesce)
			}
			if elapsed >= time.Second {
				t.Fatalf("lone ask flushed too late after %v, want < 1s", elapsed)
			}
			cancel()
			if err := <-done; err != nil {
				t.Fatalf("Serve() error: %v", err)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("lone ask was not delivered within 1s; sent=%v", runner.sentMessages())
}

func TestServe_CoalesceBurstIntoSingleDigestAndMaxHold(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	sockPath := filepath.Join(dir, "station.sock")
	stateDir := filepath.Join(dir, "state")

	runner := &fakeRunner{
		terms: []hc.Terminal{
			{
				Address: "tCoord",
				Name:    "fl0-coord-1",
				State:   "live",
				Status:  &hc.Status{State: "idle"},
				Labels:  map[string]string{"fleet": "1", "fleet.lineage": "lin-coord"},
			},
		},
	}

	srv := NewServer(ServerConfig{
		HC:            hc.New(runner),
		StateDir:      stateDir,
		SocketPath:    sockPath,
		FlushInterval: 30 * time.Second,
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx) }()

	client := NewClient(sockPath)
	waitForStationHealth(t, ctx, client)

	// Send continuous status/done burst every 400ms across 2.4s.
	// Without coalescing, message #1 flushes immediately before message #2 arrives.
	// Without the 3000ms max-hold cap, continuous 400ms arrivals would starve past 4.5s.
	start := time.Now()
	for i := 0; i < 6; i++ {
		kind := "status"
		body := "progress update"
		if i == 5 {
			kind = "done"
			body = "slice complete"
		}
		if _, err := mail.Append(stateDir, "lin-coord", mail.Message{
			From: "lin-w1",
			To:   "lin-coord",
			Kind: kind,
			Body: body,
		}); err != nil {
			t.Fatalf("mail.Append(%d): %v", i, err)
		}
		if err := client.NotifyMail(ctx); err != nil {
			t.Fatalf("NotifyMail(%d): %v", i, err)
		}
		if i == 0 {
			time.Sleep(150 * time.Millisecond)
			if got := len(runner.sentMessages()); got != 0 {
				t.Fatalf("status message flushed after 150ms (Deliver count=%d), want held for DefaultBurstCoalesce (%v)", got, mail.DefaultBurstCoalesce)
			}
			time.Sleep(250 * time.Millisecond)
			continue
		}
		if i < 5 {
			time.Sleep(400 * time.Millisecond)
		}
	}

	// Delivery must happen by max-hold (~3000ms from first message), well before 2.0s + 2.5s = 4.5s.
	waitDeadline := start.Add(3900 * time.Millisecond)
	for time.Now().Before(waitDeadline) {
		if msgs := runner.sentMessages(); len(msgs) > 0 {
			elapsed := time.Since(start)
			if len(msgs) != 1 {
				t.Fatalf("Deliver called %d times for coalesced burst, want 1: %+v", len(msgs), msgs)
			}
			if !strings.Contains(msgs[0][1], "[fleet-mail digest:") {
				t.Fatalf("burst payload = %q, want coalesced [fleet-mail digest: ...]", msgs[0][1])
			}
			if !strings.Contains(msgs[0][1], "6 unread") {
				t.Fatalf("burst digest = %q, want all 6 unread messages coalesced", msgs[0][1])
			}
			if elapsed > 3800*time.Millisecond {
				t.Fatalf("burst flush took %v, exceeded 3000ms max hold", elapsed)
			}
			cancel()
			if err := <-done; err != nil {
				t.Fatalf("Serve() error: %v", err)
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("burst did not flush within max hold (3000ms); elapsed=%v sent=%v", time.Since(start), runner.sentMessages())
}

func TestInternalStationAlerts_TriggerMailNotify(t *testing.T) {
	t.Parallel()

	drainNotify := func(ch chan struct{}) {
		for {
			select {
			case <-ch:
			default:
				return
			}
		}
	}
	assertNotified := func(t *testing.T, ch chan struct{}, caller string) {
		t.Helper()
		select {
		case <-ch:
		default:
			t.Fatalf("%s did not signal notifyCh after mail.Append", caller)
		}
	}

	now := time.Date(2026, 12, 30, 15, 0, 0, 0, time.UTC)

	t.Run("maybeNotifyPeerState", func(t *testing.T) {
		t.Parallel()
		srv := NewServer(ServerConfig{
			StateDir: t.TempDir(),
			Options:  ServerOptions{Now: func() time.Time { return now }},
		})
		drainNotify(srv.notifyCh)
		srv.maybeNotifyPeerState(BudgetSnapshot{
			Address:       "tW1",
			Name:          "fl2-coder-1",
			Lineage:       "lin-w1",
			ParentLineage: "lin-orch",
			State:         "live",
			Status:        "blocked",
		}, "lin-w1", now)
		assertNotified(t, srv.notifyCh, "maybeNotifyPeerState")
	})

	t.Run("notifyStormTripped", func(t *testing.T) {
		t.Parallel()
		srv := NewServer(ServerConfig{
			StateDir: t.TempDir(),
			Options:  ServerOptions{Now: func() time.Time { return now }},
		})
		drainNotify(srv.notifyCh)
		srv.notifyStormTripped("lin-w1", "lin-orch")
		assertNotified(t, srv.notifyCh, "notifyStormTripped")
	})

	t.Run("warnOverBudget", func(t *testing.T) {
		t.Parallel()
		srv := NewServer(ServerConfig{
			StateDir: t.TempDir(),
			Options:  ServerOptions{Now: func() time.Time { return now }},
		})
		drainNotify(srv.notifyCh)
		srv.warnOverBudget(BudgetSnapshot{
			Address: "tW1",
			Name:    "fl2-coder-1",
			Lineage: "lin-w1",
			Telemetry: telemetry.Result{
				Tokens:    200000,
				Threshold: 150000,
				Reason:    telemetry.ReasonTokens,
			},
		}, "lin-w1", now)
		assertNotified(t, srv.notifyCh, "warnOverBudget")
	})

	t.Run("sendIdleCloseAdvisory", func(t *testing.T) {
		t.Parallel()
		srv := NewServer(ServerConfig{
			StateDir: t.TempDir(),
			Options:  ServerOptions{Now: func() time.Time { return now }},
		})
		drainNotify(srv.notifyCh)
		if err := srv.sendIdleCloseAdvisory("lin-w1"); err != nil {
			t.Fatalf("sendIdleCloseAdvisory() error: %v", err)
		}
		assertNotified(t, srv.notifyCh, "sendIdleCloseAdvisory")
	})
}
