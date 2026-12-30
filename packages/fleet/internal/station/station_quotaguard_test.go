package station

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cheshirecode/fleet/internal/hc"
	"github.com/cheshirecode/fleet/internal/mail"
	"github.com/cheshirecode/fleet/internal/quota"
	"github.com/cheshirecode/fleet/internal/telemetry"
)

// ---- B3: budget-mail cooldown dedup ----------------------------------------

// TestWarnOverBudget_CooldownDedup pins the B3 guard: the WarnedAt latch is
// reset by resetRespawnOnHealthy whenever telemetry swings back to healthy, so
// without the mailbox cooldown a telemetry oscillation (NeedsCycle T->F->T)
// appends a NEW "context budget exceeded" mail on every over-budget tick —
// 42 mails over ~10 minutes observed (incident 2026-12-24). hasRecentBudgetMail
// reads the durable mailbox (not the in-memory latch the oscillation resets)
// so at most one unacked budget mail fires per 5m cooldown.
func TestWarnOverBudget_CooldownDedup(t *testing.T) {
	t.Parallel()

	type snap = BudgetSnapshot
	mkSnap := func() snap {
		return snap{
			Address:   "tW",
			Name:      "fl1-coder-1",
			Lineage:   "lin-w",
			Lifecycle: "independent",
			Status:    "blocked",
			Telemetry: telemetry.Result{NeedsCycle: true, Tokens: 200000, Threshold: 150000},
		}
	}

	t.Run("oscillation yields one mail per cooldown", func(t *testing.T) {
		t.Parallel()
		stateDir := t.TempDir()
		// mail.Append stamps CreatedAt with real time.Now(); anchor the test
		// clock to real time so the cooldown comparison is between the same
		// clock the mail uses, not a fixed past date that makes every mail
		// look "recent" forever.
		now := time.Now().UTC().Truncate(time.Second)
		srv := NewServer(ServerConfig{
			HC:       hc.New(&fakeRunner{terms: []hc.Terminal{{Address: "tW", Name: "fl1-coder-1", State: "live", Status: &hc.Status{State: "blocked"}, Labels: map[string]string{"fleet.lineage": "lin-w", "fleet.lane": "fleet-coder"}}}}),
			StateDir: stateDir,
			Options:  ServerOptions{Now: func() time.Time { return now }, RespawnTokens: 150000},
		})

		// Tick 1: over-budget, NeedsCycle true -> warnOverBudget appends mail #1.
		srv.warnOverBudget(mkSnap(), "lin-w", now)
		inbox1, err := mail.Inbox(stateDir, "lin-w", true)
		if err != nil {
			t.Fatalf("inbox1: %v", err)
		}
		if c := countBudgetMails(inbox1); c != 1 {
			t.Fatalf("after tick 1: %d unacked budget mails, want 1", c)
		}

		// Telemetry oscillates: a healthy tick clears WarnedAt via
		// resetRespawnOnHealthy (the bug). Then a second over-budget tick
		// re-arms WarnedAt and would append mail #2 WITHOUT the cooldown guard.
		srv.resetRespawnOnHealthy("lin-w", now.Add(15*time.Second))
		srv.warnOverBudget(mkSnap(), "lin-w", now.Add(30*time.Second))
		inbox2, _ := mail.Inbox(stateDir, "lin-w", true)
		if c := countBudgetMails(inbox2); c != 1 {
			t.Fatalf("after oscillation tick: %d unacked budget mails, want 1 (cooldown dedup)", c)
		}

		// A third oscillation within the cooldown still yields one mail.
		srv.resetRespawnOnHealthy("lin-w", now.Add(45*time.Second))
		srv.warnOverBudget(mkSnap(), "lin-w", now.Add(60*time.Second))
		inbox3, _ := mail.Inbox(stateDir, "lin-w", true)
		if c := countBudgetMails(inbox3); c != 1 {
			t.Fatalf("after 2nd oscillation: %d unacked budget mails, want 1", c)
		}
	})

	t.Run("after cooldown expires a new over-budget event mails again", func(t *testing.T) {
		t.Parallel()
		stateDir := t.TempDir()
		now := time.Now().UTC().Truncate(time.Second)
		srv := NewServer(ServerConfig{
			HC:       hc.New(&fakeRunner{terms: []hc.Terminal{{Address: "tW", Name: "fl1-coder-1", State: "live", Status: &hc.Status{State: "blocked"}, Labels: map[string]string{"fleet.lineage": "lin-w"}}}}),
			StateDir: stateDir,
			Options:  ServerOptions{Now: func() time.Time { return now }, RespawnTokens: 150000},
		})

		srv.warnOverBudget(mkSnap(), "lin-w", now)
		if c := countBudgetMails(mustInbox(t, stateDir, "lin-w")); c != 1 {
			t.Fatalf("tick 1: %d budget mails, want 1", c)
		}
		// 6 minutes later (> DefaultBudgetMailCooldown 5m) a fresh over-budget
		// event appends a second mail: the cooldown expired.
		srv.resetRespawnOnHealthy("lin-w", now.Add(6*time.Minute))
		srv.warnOverBudget(mkSnap(), "lin-w", now.Add(6*time.Minute+30*time.Second))
		if c := countBudgetMails(mustInbox(t, stateDir, "lin-w")); c != 2 {
			t.Fatalf("after cooldown: %d budget mails, want 2", c)
		}
	})

	t.Run("acknowledged mail does not count toward the cooldown", func(t *testing.T) {
		t.Parallel()
		stateDir := t.TempDir()
		now := time.Now().UTC().Truncate(time.Second)
		srv := NewServer(ServerConfig{
			HC:       hc.New(&fakeRunner{terms: []hc.Terminal{{Address: "tW", Name: "fl1-coder-1", State: "live", Status: &hc.Status{State: "blocked"}, Labels: map[string]string{"fleet.lineage": "lin-w"}}}}),
			StateDir: stateDir,
			Options:  ServerOptions{Now: func() time.Time { return now }, RespawnTokens: 150000},
		})

		srv.warnOverBudget(mkSnap(), "lin-w", now)
		inbox, _ := mail.Inbox(stateDir, "lin-w", false)
		if len(inbox) != 1 {
			t.Fatalf("setup: %d mails, want 1", len(inbox))
		}
		if err := mail.Ack(stateDir, "lin-w", inbox[0].ID); err != nil {
			t.Fatalf("ack: %v", err)
		}
		// Acked mail is not unread, so the cooldown scan ignores it; a new
		// over-budget event within the window still mails (fail open for
		// notification once the prior mail is acknowledged).
		srv.resetRespawnOnHealthy("lin-w", now.Add(30*time.Second))
		srv.warnOverBudget(mkSnap(), "lin-w", now.Add(30*time.Second))
		if c := countBudgetMails(mustInbox(t, stateDir, "lin-w")); c != 1 {
			t.Fatalf("after ack within cooldown: %d unacked budget mails, want 1 (new mail fires)", c)
		}
	})
}

func countBudgetMails(msgs []mail.Message) int {
	n := 0
	for _, m := range msgs {
		if m.From == "station" && strings.HasPrefix(m.Body, "context budget exceeded") {
			n++
		}
	}
	return n
}

func mustInbox(t *testing.T, stateDir, key string) []mail.Message {
	t.Helper()
	msgs, err := mail.Inbox(stateDir, key, true)
	if err != nil {
		t.Fatalf("inbox: %v", err)
	}
	return msgs
}

// ---- A: CheckQuota failover + handback -------------------------------------

func quotaRunner() *fakeRunner {
	return &fakeRunner{
		terms: []hc.Terminal{
			{
				Address: "tOrch", Name: "fl0-orchestrator-1", State: "live",
				Status: &hc.Status{State: "idle"},
				Labels: map[string]string{
					"fleet":         "1",
					"fleet.gen":     "0",
					"fleet.lane":    "fleet-orchestrator",
					"fleet.lineage": "lin-orch",
					"fleet.harness": "agy",
				},
			},
		},
	}
}

func TestCheckQuota_FailoverAndHandback(t *testing.T) {
	t.Parallel()

	t.Run("gemini <= 10% fails agy over to opencode stand-in", func(t *testing.T) {
		t.Parallel()
		runner := quotaRunner()
		var mu sync.Mutex
		var got []quotaCycleCall
		srv := NewServer(ServerConfig{
			HC:       hc.New(runner),
			StateDir: t.TempDir(),
			Options: ServerOptions{
				QuotaFunc: func(ctx context.Context) quota.QuotaSnapshot {
					return quota.QuotaSnapshot{State: quota.StateOK, GeminiMinFraction: 0.05}
				},
				QuotaCycleFunc: func(_ context.Context, addr, harness, model string) error {
					mu.Lock()
					got = append(got, quotaCycleCall{addr, harness, model})
					mu.Unlock()
					return nil
				},
			},
		})
		if err := srv.CheckQuota(context.Background()); err != nil {
			t.Fatalf("CheckQuota: %v", err)
		}
		if len(got) != 1 {
			t.Fatalf("cycles = %v, want 1", got)
		}
		c := got[0]
		if c.addr != "tOrch" {
			t.Fatalf("cycle addr = %q, want tOrch", c.addr)
		}
		if c.harness != QuotaFailoverHarness {
			t.Fatalf("cycle harness = %q, want %q", c.harness, QuotaFailoverHarness)
		}
		if c.model != QuotaFailoverModel {
			t.Fatalf("cycle model = %q, want %q", c.model, QuotaFailoverModel)
		}
		if !srv.quotaFailedOver {
			t.Fatalf("quotaFailedOver latch not set after failover")
		}
	})

	t.Run("gemini > 15% on stand-in hands back to agy after preflight", func(t *testing.T) {
		t.Parallel()
		runner := quotaRunner()
		var mu sync.Mutex
		var got []quotaCycleCall
		preflightCalled := false
		srv := NewServer(ServerConfig{
			HC:       hc.New(runner),
			StateDir: t.TempDir(),
			Options: ServerOptions{
				QuotaFunc: func(ctx context.Context) quota.QuotaSnapshot {
					return quota.QuotaSnapshot{State: quota.StateOK, GeminiMinFraction: 0.50}
				},
				QuotaCycleFunc: func(_ context.Context, addr, harness, model string) error {
					mu.Lock()
					got = append(got, quotaCycleCall{addr, harness, model})
					mu.Unlock()
					return nil
				},
				HandbackPreflight: func(ctx context.Context) error {
					preflightCalled = true
					return nil
				},
			},
		})
		// Arm the latch: the orchestrator is already on the opencode stand-in.
		srv.quotaFailedOver = true
		if err := srv.CheckQuota(context.Background()); err != nil {
			t.Fatalf("CheckQuota: %v", err)
		}
		if !preflightCalled {
			t.Fatalf("handback preflight was not called")
		}
		if len(got) != 1 {
			t.Fatalf("cycles = %v, want 1", got)
		}
		c := got[0]
		if c.harness != QuotaHandbackHarness {
			t.Fatalf("cycle harness = %q, want %q (handback to agy)", c.harness, QuotaHandbackHarness)
		}
		if c.model != "" {
			t.Fatalf("cycle model = %q, want empty (router re-resolves)", c.model)
		}
		if srv.quotaFailedOver {
			t.Fatalf("quotaFailedOver latch not cleared after handback")
		}
	})

	t.Run("preflight failure holds on the stand-in (no handback)", func(t *testing.T) {
		t.Parallel()
		runner := quotaRunner()
		var mu sync.Mutex
		var got []quotaCycleCall
		srv := NewServer(ServerConfig{
			HC:       hc.New(runner),
			StateDir: t.TempDir(),
			Options: ServerOptions{
				QuotaFunc: func(ctx context.Context) quota.QuotaSnapshot {
					return quota.QuotaSnapshot{State: quota.StateOK, GeminiMinFraction: 0.50}
				},
				QuotaCycleFunc: func(_ context.Context, addr, harness, model string) error {
					mu.Lock()
					got = append(got, quotaCycleCall{addr, harness, model})
					mu.Unlock()
					return nil
				},
				HandbackPreflight: func(ctx context.Context) error { return errPreflight },
			},
		})
		srv.quotaFailedOver = true
		if err := srv.CheckQuota(context.Background()); err != nil {
			t.Fatalf("CheckQuota: %v", err)
		}
		if len(got) != 0 {
			t.Fatalf("cycles = %v, want 0 (preflight failed: hold on stand-in)", got)
		}
		if !srv.quotaFailedOver {
			t.Fatalf("latch must stay set when preflight fails")
		}
	})

	t.Run("hysteresis: 10% < min <= 15% holds (no failover, no handback)", func(t *testing.T) {
		t.Parallel()
		runner := quotaRunner()
		var mu sync.Mutex
		var got []quotaCycleCall
		for _, frac := range []float64{0.11, 0.15} {
			srv := NewServer(ServerConfig{
				HC:       hc.New(runner),
				StateDir: t.TempDir(),
				Options: ServerOptions{
					QuotaFunc: func(ctx context.Context) quota.QuotaSnapshot {
						return quota.QuotaSnapshot{State: quota.StateOK, GeminiMinFraction: frac}
					},
					QuotaCycleFunc: func(_ context.Context, addr, harness, model string) error {
						mu.Lock()
						got = append(got, quotaCycleCall{addr, harness, model})
						mu.Unlock()
						return nil
					},
				},
			})
			if err := srv.CheckQuota(context.Background()); err != nil {
				t.Fatalf("CheckQuota frac=%v: %v", frac, err)
			}
		}
		if len(got) != 0 {
			t.Fatalf("cycles = %v, want 0 in the hysteresis gap (0.10, 0.15]", got)
		}
	})

	t.Run("absent/broken/unknown never triggers a failover", func(t *testing.T) {
		t.Parallel()
		runner := quotaRunner()
		var mu sync.Mutex
		var got []quotaCycleCall
		srv := NewServer(ServerConfig{
			HC:       hc.New(runner),
			StateDir: t.TempDir(),
			Options: ServerOptions{
				QuotaFunc: func(ctx context.Context) quota.QuotaSnapshot {
					return quota.QuotaSnapshot{State: quota.StateBroken, GeminiMinFraction: 0.0}
				},
				QuotaCycleFunc: func(_ context.Context, addr, harness, model string) error {
					mu.Lock()
					got = append(got, quotaCycleCall{addr, harness, model})
					mu.Unlock()
					return nil
				},
			},
		})
		if err := srv.CheckQuota(context.Background()); err != nil {
			t.Fatalf("CheckQuota: %v", err)
		}
		if len(got) != 0 {
			t.Fatalf("cycles = %v, want 0 on broken probe (never act on unverifiable quota)", got)
		}
		if srv.quotaFailedOver {
			t.Fatalf("latch must not set on broken probe")
		}
	})

	t.Run("no live orchestrator skips the tick", func(t *testing.T) {
		t.Parallel()
		runner := &fakeRunner{terms: []hc.Terminal{}}
		var mu sync.Mutex
		var got []quotaCycleCall
		srv := NewServer(ServerConfig{
			HC:       hc.New(runner),
			StateDir: t.TempDir(),
			Options: ServerOptions{
				QuotaFunc: func(ctx context.Context) quota.QuotaSnapshot {
					return quota.QuotaSnapshot{State: quota.StateOK, GeminiMinFraction: 0.01}
				},
				QuotaCycleFunc: func(_ context.Context, addr, harness, model string) error {
					mu.Lock()
					got = append(got, quotaCycleCall{addr, harness, model})
					mu.Unlock()
					return nil
				},
			},
		})
		if err := srv.CheckQuota(context.Background()); err != nil {
			t.Fatalf("CheckQuota: %v", err)
		}
		if len(got) != 0 {
			t.Fatalf("cycles = %v, want 0 with no orchestrator", got)
		}
	})
}

type quotaCycleCall struct {
	addr, harness, model string
}

var errPreflight = errors.New("preflight failed")

// TestQuotaFailoverModel_NotRetiredFlashLatest guards against reintroducing
// the unavailable floating alias ~z-ai/glm-flash-latest as the failover model.
// Drift from the router's orchestrator rung is owned by
// TestQuotaFailoverModelMatchesRouter (station_quota_http_test.go).
func TestQuotaFailoverModel_NotRetiredFlashLatest(t *testing.T) {
	if strings.Contains(QuotaFailoverModel, "glm-flash-latest") {
		t.Fatalf("QuotaFailoverModel = %q uses retired alias glm-flash-latest", QuotaFailoverModel)
	}
}

// ---- D-2 council gate: hysteresis table ------------------------------------

// TestCheckQuota_HysteresisTable_014_0155_014 executes the council D-2
// falsifier recipe on one server: the refill sequence 0.14 -> 0.155 -> 0.14
// must produce at most ONE transition (the handback at 0.155 when latched),
// never a flap. Unlatched, the same sequence produces zero cycles: 0.14 sits
// inside the (0.10, 0.15] hysteresis gap and 0.155 without the latch is not a
// failover edge.
func TestCheckQuota_HysteresisTable_014_0155_014(t *testing.T) {
	t.Parallel()
	fractions := []float64{0.14, 0.155, 0.14}

	runSequence := func(t *testing.T, armLatch bool) (cycles int, latchedEnd bool) {
		t.Helper()
		runner := quotaRunner()
		var mu sync.Mutex
		var got []quotaCycleCall
		srv := NewServer(ServerConfig{
			HC:       hc.New(runner),
			StateDir: t.TempDir(),
			Options: ServerOptions{
				QuotaFunc: func() func(ctx context.Context) quota.QuotaSnapshot {
					idx := -1
					return func(context.Context) quota.QuotaSnapshot {
						idx++
						frac := 0.14
						if idx < len(fractions) {
							frac = fractions[idx]
						}
						return quota.QuotaSnapshot{State: quota.StateOK, GeminiMinFraction: frac}
					}
				}(),
				QuotaCycleFunc: func(_ context.Context, addr, harness, model string) error {
					mu.Lock()
					got = append(got, quotaCycleCall{addr, harness, model})
					mu.Unlock()
					return nil
				},
				HandbackPreflight: func(ctx context.Context) error { return nil },
			},
		})
		if armLatch {
			srv.quotaFailedOver = true
		}
		for range fractions {
			if err := srv.CheckQuota(context.Background()); err != nil {
				t.Fatalf("CheckQuota: %v", err)
			}
		}
		mu.Lock()
		defer mu.Unlock()
		return len(got), srv.quotaFailedOver
	}

	t.Run("latched: exactly one handback, no flap", func(t *testing.T) {
		t.Parallel()
		cycles, latchedEnd := runSequence(t, true)
		if cycles != 1 {
			t.Fatalf("cycles = %d, want exactly 1 (the 0.155 handback); more means the hysteresis flaps", cycles)
		}
		if latchedEnd {
			t.Fatalf("latch still set after the 0.155 handback")
		}
	})

	t.Run("unlatched: zero cycles across the table", func(t *testing.T) {
		t.Parallel()
		cycles, latchedEnd := runSequence(t, false)
		if cycles != 0 {
			t.Fatalf("cycles = %d, want 0 (0.14 is inside the gap; 0.155 without the latch is not an edge)", cycles)
		}
		if latchedEnd {
			t.Fatalf("latch must never set from the 0.14/0.155/0.14 sequence")
		}
	})
}

// TestCheckQuota_BudgetAwareEnvPreservesNilOffAndOptIn (council gate D-1,
// station half): BUDGET_AWARE=1 neither enables the unwired default (nil
// QuotaFunc = off, T8/D5) nor disables an operator-wired failover.
func TestCheckQuota_BudgetAwareEnvPreservesNilOffAndOptIn(t *testing.T) {
	t.Run("QuotaFunc nil with BUDGET_AWARE=1 stays off", func(t *testing.T) {
		t.Parallel()
		srv := NewServer(ServerConfig{
			HC:       hc.New(quotaRunner()),
			StateDir: t.TempDir(),
		})
		if err := srv.CheckQuota(context.Background()); err != nil {
			t.Fatalf("CheckQuota with nil QuotaFunc: %v", err)
		}
		if srv.quotaFailedOver {
			t.Fatalf("latch set with nil QuotaFunc (nil must stay off)")
		}
	})

	t.Run("operator-wired exhausted snapshot still fails over with BUDGET_AWARE=1", func(t *testing.T) {
		t.Setenv("BUDGET_AWARE", "1")
		var mu sync.Mutex
		cycles := 0
		srv := NewServer(ServerConfig{
			HC:       hc.New(quotaRunner()),
			StateDir: t.TempDir(),
			Options: ServerOptions{
				QuotaFunc: func(ctx context.Context) quota.QuotaSnapshot {
					return quota.QuotaSnapshot{State: quota.StateOK, GeminiMinFraction: 0.05}
				},
				QuotaCycleFunc: func(_ context.Context, addr, harness, model string) error {
					mu.Lock()
					cycles++
					mu.Unlock()
					return nil
				},
			},
		})
		if err := srv.CheckQuota(context.Background()); err != nil {
			t.Fatalf("CheckQuota: %v", err)
		}
		mu.Lock()
		defer mu.Unlock()
		if cycles != 1 {
			t.Fatalf("cycles = %d, want 1 (BUDGET_AWARE=1 must not silently disable an operator-wired failover)", cycles)
		}
	})
}
>>>>>>> theirs
