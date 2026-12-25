package station

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cheshirecode/fleet/internal/hc"
	"github.com/cheshirecode/fleet/internal/mail"
)

// w9Clock returns an injectable clock backed by a mutable time.Time pointer.
func w9Clock(start time.Time) (func() time.Time, func(time.Duration)) {
	cur := start
	return func() time.Time { return cur }, func(d time.Duration) { cur = cur.Add(d) }
}

// newW9HoldServer builds an auto-respawn Server with an injectable clock and
// optional ServerOptions mutation, backed by a temp state dir.
func newW9HoldServer(t *testing.T, runner *fakeRunner, nowFn func() time.Time, mutate func(*ServerOptions)) *Server {
	t.Helper()
	var mu sync.Mutex
	runner.cycleRecord = &mu
	opts := ServerOptions{
		AutoRespawn:   true,
		RespawnTokens: 150000,
		Now:           nowFn,
		CycleFunc: func(_ context.Context, addr string) error {
			runner.recordCycle(addr)
			return nil
		},
	}
	if mutate != nil {
		mutate(&opts)
	}
	return NewServer(ServerConfig{
		HC:       hc.New(runner),
		StateDir: t.TempDir(),
		Options:  opts,
	})
}

// parentHoldRunner is workHoldRunner's peer plus a parent lineage label.
func parentHoldRunner(parentLineage string) *fakeRunner {
	labels := map[string]string{
		"fleet":         "1",
		"fleet.lineage": "lin-owner",
		"fleet.harness": "opencode",
	}
	if parentLineage != "" {
		labels["fleet.parent_lineage"] = parentLineage
	}
	return &fakeRunner{
		terms: []hc.Terminal{
			{
				Address: "tOwner", Name: "fl1-coder-1", State: "live", PID: 4242,
				Status: &hc.Status{State: "idle"},
				Labels: labels,
			},
		},
		readByID: map[string]string{"tOwner": "160.0K (16%)"},
	}
}

// TestServer_MailInFlightHoldsAutoCycle covers the ADR-0016 item-1
// mail_in_flight hold: a new unread message or a recent ring holds the
// auto-respawn for DefaultMailInFlightWindow; old mail and expired rings do
// not; an unverifiable mailbox holds fail-closed.
func TestServer_MailInFlightHoldsAutoCycle(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	nowFn, advance := w9Clock(now)

	t.Run("new unread mail holds the cycle", func(t *testing.T) {
		runner := parentHoldRunner("")
		srv := newW9HoldServer(t, runner, nowFn, nil)
		if _, err := mail.Append(srv.stateDir, "lin-owner", mail.Message{
			From: "w1", To: "lin-owner", Body: "fresh task",
			CreatedAt: now.Add(-5 * time.Second).Format(time.RFC3339),
		}); err != nil {
			t.Fatalf("append fresh mail: %v", err)
		}
		if err := srv.CheckBudgets(context.Background()); err != nil {
			t.Fatalf("CheckBudgets() error: %v", err)
		}
		if got := runner.cycledList(); len(got) != 0 {
			t.Fatalf("cycled = %v, want none while mail is in flight", got)
		}
		srv.budgetMu.Lock()
		lastErr := srv.respawnStates["lin-owner"].LastError
		srv.budgetMu.Unlock()
		if !strings.Contains(lastErr, "mail_in_flight") {
			t.Fatalf("LastError = %q, want mail_in_flight hold reason", lastErr)
		}
	})

	t.Run("old unread mail does not hold", func(t *testing.T) {
		runner := parentHoldRunner("")
		srv := newW9HoldServer(t, runner, nowFn, nil)
		if _, err := mail.Append(srv.stateDir, "lin-owner", mail.Message{
			From: "w1", To: "lin-owner", Body: "stale task",
			CreatedAt: now.Add(-5 * time.Minute).Format(time.RFC3339),
		}); err != nil {
			t.Fatalf("append stale mail: %v", err)
		}
		if err := srv.CheckBudgets(context.Background()); err != nil {
			t.Fatalf("CheckBudgets() error: %v", err)
		}
		if got := runner.cycledList(); len(got) != 1 || got[0] != "tOwner" {
			t.Fatalf("cycled = %v, want [tOwner] (only mail newer than the window holds)", got)
		}
	})

	t.Run("recent ring holds and expires after the window", func(t *testing.T) {
		runner := parentHoldRunner("")
		srv := newW9HoldServer(t, runner, nowFn, nil)
		srv.noteMailRing("lin-owner", now.Add(-10*time.Second))
		if err := srv.CheckBudgets(context.Background()); err != nil {
			t.Fatalf("CheckBudgets() error: %v", err)
		}
		if got := runner.cycledList(); len(got) != 0 {
			t.Fatalf("cycled = %v, want none while a ring is %s old", got, "10s")
		}
		advance(35 * time.Second)
		if err := srv.CheckBudgets(context.Background()); err != nil {
			t.Fatalf("CheckBudgets() after window error: %v", err)
		}
		if got := runner.cycledList(); len(got) != 1 || got[0] != "tOwner" {
			t.Fatalf("cycled = %v, want [tOwner] after the ring window expired", got)
		}
	})

	t.Run("unverifiable mailbox holds fail-closed", func(t *testing.T) {
		runner := parentHoldRunner("")
		srv := newW9HoldServer(t, runner, nowFn, nil)
		mailDir := filepath.Join(srv.stateDir, "mail")
		if err := os.MkdirAll(filepath.Join(mailDir, "lin-owner.jsonl"), 0o755); err != nil {
			t.Fatalf("plant unreadable mailbox: %v", err)
		}
		if err := srv.CheckBudgets(context.Background()); err != nil {
			t.Fatalf("CheckBudgets() error: %v", err)
		}
		if got := runner.cycledList(); len(got) != 0 {
			t.Fatalf("cycled = %v, want none when the mailbox is unverifiable", got)
		}
		srv.budgetMu.Lock()
		lastErr := srv.respawnStates["lin-owner"].LastError
		srv.budgetMu.Unlock()
		if !strings.Contains(lastErr, "mail_in_flight") {
			t.Fatalf("LastError = %q, want mail_in_flight hold reason", lastErr)
		}
	})
}

// TestServer_StormTripNotice covers the ADR-0016 item-3 parent notice: the
// tick that trips the storm guard sends exactly one notice naming
// 'fleet cycle --clear' to the parent lineage, else the lineage's own
// mailbox.
func TestServer_StormTripNotice(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	nowFn, _ := w9Clock(now)

	noticeFor := func(t *testing.T, stateDir, lineage string) []mail.Message {
		t.Helper()
		msgs, err := mail.Inbox(stateDir, lineage, true)
		if err != nil {
			t.Fatalf("inbox %s: %v", lineage, err)
		}
		return msgs
	}

	t.Run("notice goes to the parent lineage when known", func(t *testing.T) {
		runner := parentHoldRunner("lin-parent")
		srv := newW9HoldServer(t, runner, nowFn, func(o *ServerOptions) {
			o.StormGuard = NewStormGuard(StormGuardOptions{Limit: 1, Window: time.Hour, Now: nowFn})
		})
		if err := srv.CheckBudgets(context.Background()); err != nil {
			t.Fatalf("CheckBudgets() error: %v", err)
		}
		if got := runner.cycledList(); len(got) != 1 {
			t.Fatalf("cycled = %v, want the one allowed cycle", got)
		}
		msgs := noticeFor(t, srv.stateDir, "lin-parent")
		if len(msgs) != 1 {
			t.Fatalf("parent mailbox has %d messages, want exactly the one trip notice", len(msgs))
		}
		if !strings.Contains(msgs[0].Body, "fleet cycle --clear lin-owner") {
			t.Fatalf("notice body %q must name 'fleet cycle --clear lin-owner'", msgs[0].Body)
		}
		if msgs[0].From != "station" || msgs[0].Kind != "system" {
			t.Fatalf("notice From=%q Kind=%q, want station/system", msgs[0].From, msgs[0].Kind)
		}
		// One-shot: the parent mailbox must not grow on later ticks (the
		// stopped lineage is never cycled again).
		if err := srv.CheckBudgets(context.Background()); err != nil {
			t.Fatalf("CheckBudgets() #2 error: %v", err)
		}
		if got := noticeFor(t, srv.stateDir, "lin-parent"); len(got) != 1 {
			t.Fatalf("parent mailbox grew to %d messages; notice must be one-shot", len(got))
		}
	})

	t.Run("notice falls back to the lineage's own mailbox", func(t *testing.T) {
		runner := parentHoldRunner("")
		srv := newW9HoldServer(t, runner, nowFn, func(o *ServerOptions) {
			o.StormGuard = NewStormGuard(StormGuardOptions{Limit: 1, Window: time.Hour, Now: nowFn})
		})
		if err := srv.CheckBudgets(context.Background()); err != nil {
			t.Fatalf("CheckBudgets() error: %v", err)
		}
		msgs := noticeFor(t, srv.stateDir, "lin-owner")
		if len(msgs) != 1 || !strings.Contains(msgs[0].Body, "fleet cycle --clear lin-owner") {
			t.Fatalf("own mailbox = %+v, want exactly one notice naming the clear command", msgs)
		}
	})
}

// TestStormGuard_StoppedLineages covers the doctor-facing enumeration of
// storm-stopped lineages.
func TestStormGuard_StoppedLineages(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	g := NewStormGuard(StormGuardOptions{Limit: 2, Window: time.Hour, Now: func() time.Time { return now }})
	if got := g.StoppedLineages(); len(got) != 0 {
		t.Fatalf("StoppedLineages() = %v, want none before any stop", got)
	}
	g.Record("lin-b", now)
	g.Record("lin-b", now)
	g.Record("lin-a", now)
	g.Record("lin-a", now)
	got := g.StoppedLineages()
	if len(got) != 2 || got[0] != "lin-a" || got[1] != "lin-b" {
		t.Fatalf("StoppedLineages() = %v, want [lin-a lin-b] sorted", got)
	}
	g.ClearStorm("lin-a")
	got = g.StoppedLineages()
	if len(got) != 1 || got[0] != "lin-b" {
		t.Fatalf("StoppedLineages() after ClearStorm = %v, want [lin-b]", got)
	}
}

// TestStops_TraceRoundTrip covers the startup_too_big hold trace: save
// upserts per lineage+reason, load filters and sorts, clear removes, and an
// absent trace reads as empty.
func TestStops_TraceRoundTrip(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()

	stops, err := LoadStops(stateDir, StopReasonStartupTooBig)
	if err != nil || len(stops) != 0 {
		t.Fatalf("LoadStops on absent trace = %v, %v; want empty, nil", stops, err)
	}

	at := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	rec := StopRecord{Lineage: "lin-big", Reason: StopReasonStartupTooBig, Detail: "estimated 90000 tokens", At: at}
	if err := SaveStop(stateDir, rec); err != nil {
		t.Fatalf("SaveStop: %v", err)
	}
	if err := SaveStop(stateDir, StopRecord{Lineage: "lin-big", Reason: StopReasonStartupTooBig, Detail: "updated", At: at.Add(time.Minute)}); err != nil {
		t.Fatalf("SaveStop upsert: %v", err)
	}
	if err := SaveStop(stateDir, StopRecord{Lineage: "lin-other", Reason: StopReasonStorm, At: at}); err != nil {
		t.Fatalf("SaveStop other reason: %v", err)
	}

	if !HasStop(stateDir, "lin-big", StopReasonStartupTooBig) {
		t.Fatalf("HasStop(lin-big, startup_too_big) = false, want true")
	}

	stops, err = LoadStops(stateDir, StopReasonStartupTooBig)
	if err != nil {
		t.Fatalf("LoadStops: %v", err)
	}
	if len(stops) != 1 || stops[0].Lineage != "lin-big" || stops[0].Detail != "updated" || !stops[0].At.Equal(at.Add(time.Minute)) {
		t.Fatalf("LoadStops = %+v, want the upserted lin-big record", stops)
	}

	all, err := LoadStops(stateDir, "")
	if err != nil || len(all) != 2 {
		t.Fatalf("LoadStops(all) = %+v, %v; want both reasons", all, err)
	}

	if err := ClearStop(stateDir, "lin-big", StopReasonStartupTooBig); err != nil {
		t.Fatalf("ClearStop: %v", err)
	}
	if HasStop(stateDir, "lin-big", StopReasonStartupTooBig) {
		t.Fatalf("HasStop after ClearStop = true, want false")
	}
	// Clearing an absent record is not an error.
	if err := ClearStop(stateDir, "lin-big", StopReasonStartupTooBig); err != nil {
		t.Fatalf("ClearStop absent: %v", err)
	}

	if err := SaveStop("", rec); err == nil {
		t.Fatalf("SaveStop with empty state dir must error")
	}
	if err := SaveStop(stateDir, StopRecord{Reason: StopReasonStartupTooBig, At: at}); err == nil {
		t.Fatalf("SaveStop with empty lineage must error")
	}
}
