package hc

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func terminalJSON(state string, turn int, agent string) []byte {
	return []byte(`{"address":"t1","name":"fl1-coder-1","state":"` + state + `","labels":{"fleet":"1"},"turn":` +
		itoa(turn) + `,"agent":"` + agent + `","first_message":{"sent":true,"reason":""}}`)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	digits := ""
	for n > 0 {
		digits = string(rune('0'+n%10)) + digits
		n /= 10
	}
	return digits
}

func TestTerminal_TurnUnmarshal(t *testing.T) {
	t.Parallel()
	fr := &fakeRunner{
		reply: func(_ []string) ([]byte, []byte, int, error) {
			return []byte(`{"address":"t1","state":"idle","turn":7}`), nil, 0, nil
		},
	}
	term, _, err := New(fr).Get(context.Background(), "t1")
	if err != nil {
		t.Fatalf("Get() unexpected error: %v", err)
	}
	if term.Turn != 7 {
		t.Fatalf("Turn = %d, want 7", term.Turn)
	}
}

func TestDeliver_RefusesBlocked(t *testing.T) {
	t.Parallel()
	fr := &fakeRunner{
		reply: func(args []string) ([]byte, []byte, int, error) {
			if args[0] == "get" {
				return terminalJSON("blocked", 3, "claude"), nil, 0, nil
			}
			return nil, []byte("sent"), 0, nil
		},
	}
	_, err := New(fr).Deliver(context.Background(), "t1", "hello", DeliverOptions{RetryDelay: time.Millisecond})
	if !errors.Is(err, ErrTargetBlocked) {
		t.Fatalf("Deliver() err = %v, want ErrTargetBlocked", err)
	}
	// Blocked is a settled state, so even the refusal reports the turn itself.
	if res, _ := New(fr).Deliver(context.Background(), "t1", "hello", DeliverOptions{RetryDelay: time.Millisecond}); res.BaselineTurn != 3 {
		t.Fatalf("Deliver(blocked) BaselineTurn = %d, want 3", res.BaselineTurn)
	}
	for _, call := range fr.calls {
		if call.args[0] == "send" {
			t.Fatalf("send must not be called for a blocked target, got %v", call.args)
		}
	}
}

func TestDeliver_RefusesNonFleetShell(t *testing.T) {
	t.Parallel()
	fr := &fakeRunner{
		reply: func(args []string) ([]byte, []byte, int, error) {
			if args[0] == "get" {
				return []byte(`{"address":"t1","state":"idle","agent":"bash"}`), nil, 0, nil
			}
			return nil, nil, 0, nil
		},
	}
	_, err := New(fr).Deliver(context.Background(), "t1", "hello", DeliverOptions{})
	if !errors.Is(err, ErrNotAnAgent) {
		t.Fatalf("Deliver() err = %v, want ErrNotAnAgent", err)
	}
	for _, call := range fr.calls {
		if call.args[0] == "send" {
			t.Fatalf("send must not be called for a non-fleet shell, got %v", call.args)
		}
	}

	// AllowNonFleet overrides the shell refusal.
	if _, err := New(fr).Deliver(context.Background(), "t1", "hello", DeliverOptions{AllowNonFleet: true, RetryDelay: time.Millisecond}); err != nil {
		t.Fatalf("Deliver(AllowNonFleet) unexpected error: %v", err)
	}
}

func TestDeliver_StatusSilentFleetTabAllowed(t *testing.T) {
	t.Parallel()
	// fleet=1 tab with empty/unknown state running a known harness must be
	// deliverable (ADR-0003 status-silent TUIs), not refused.
	for _, state := range []string{"", "unknown"} {
		fr := &fakeRunner{
			reply: func(args []string) ([]byte, []byte, int, error) {
				if args[0] == "get" {
					return terminalJSON(state, 1, "opencode"), nil, 0, nil
				}
				return nil, nil, 0, nil
			},
		}
		res, err := New(fr).Deliver(context.Background(), "t1", "hello", DeliverOptions{})
		if err != nil {
			t.Fatalf("Deliver(state=%q) unexpected error: %v", state, err)
		}
		// Empty/unknown state is not a settled state, so baseline is turn+1.
		if res.BaselineTurn != 2 {
			t.Fatalf("Deliver(state=%q) BaselineTurn = %d, want 2", state, res.BaselineTurn)
		}
		sent := false
		for _, call := range fr.calls {
			if call.args[0] == "send" {
				sent = true
			}
		}
		if !sent {
			t.Fatalf("Deliver(state=%q) never called send", state)
		}
	}
}

func TestDeliver_RetriesUnavailable(t *testing.T) {
	t.Parallel()
	fr := &fakeRunner{
		reply: func(args []string) ([]byte, []byte, int, error) {
			if args[0] == "get" {
				return terminalJSON("idle", 4, "claude"), nil, 0, nil
			}
			return nil, []byte("terminal unavailable"), 1, nil
		},
	}
	_, err := New(fr).Deliver(context.Background(), "t1", "hello", DeliverOptions{RetryDelay: time.Millisecond})
	if err == nil {
		t.Fatalf("Deliver() expected error after exhausting retries")
	}
	if !strings.Contains(err.Error(), "unavailable") {
		t.Fatalf("err = %v, want it to mention the transient condition", err)
	}
	sends := 0
	for _, call := range fr.calls {
		if call.args[0] == "send" {
			sends++
		}
	}
	if sends != 3 {
		t.Fatalf("send attempts = %d, want 3", sends)
	}
}

func TestDeliver_UnavailableSucceedsAfterRetries(t *testing.T) {
	t.Parallel()
	attempt := 0
	fr := &fakeRunner{
		reply: func(args []string) ([]byte, []byte, int, error) {
			if args[0] == "get" {
				return terminalJSON("working", 9, "claude"), nil, 0, nil
			}
			attempt++
			if attempt < 3 {
				return nil, []byte("terminal unavailable"), 1, nil
			}
			return nil, nil, 0, nil
		},
	}
	res, err := New(fr).Deliver(context.Background(), "t1", "hello", DeliverOptions{RetryDelay: time.Millisecond})
	if err != nil {
		t.Fatalf("Deliver() unexpected error: %v", err)
	}
	if res.BaselineTurn != 10 {
		t.Fatalf("BaselineTurn = %d, want 10 (working state means turn+1)", res.BaselineTurn)
	}
}

func TestDeliver_BaselineTurnMath(t *testing.T) {
	t.Parallel()
	tests := []struct {
		state string
		turn  int
		want  int
	}{
		{"idle", 5, 5},
		{"done", 5, 5},
		{"error", 5, 5},
		{"working", 5, 6},
		{"live", 5, 6},
		{"", 5, 6},
	}
	for _, tc := range tests {
		fr := &fakeRunner{
			reply: func(args []string) ([]byte, []byte, int, error) {
				if args[0] == "get" {
					return terminalJSON(tc.state, tc.turn, "claude"), nil, 0, nil
				}
				return nil, nil, 0, nil
			},
		}
		res, err := New(fr).Deliver(context.Background(), "t1", "hello", DeliverOptions{})
		if err != nil {
			t.Fatalf("Deliver(state=%q) unexpected error: %v", tc.state, err)
		}
		if res.BaselineTurn != tc.want {
			t.Fatalf("Deliver(state=%q, turn=%d) BaselineTurn = %d, want %d", tc.state, tc.turn, res.BaselineTurn, tc.want)
		}
	}
}

func TestDeliver_RealShapeHCGet(t *testing.T) {
	t.Parallel()
	t.Run("blocked", func(t *testing.T) {
		t.Parallel()
		fr := &fakeRunner{
			reply: func(args []string) ([]byte, []byte, int, error) {
				if args[0] == "get" {
					return []byte(`{"address":"t1","name":"fl1-coder-1","state":"live","status":{"app":"antigravity","state":"blocked"},"labels":{"fleet":"1"},"turn":4}`), nil, 0, nil
				}
				return nil, []byte("sent"), 0, nil
			},
		}
		res, err := New(fr).Deliver(context.Background(), "t1", "hello", DeliverOptions{RetryDelay: time.Millisecond})
		if !errors.Is(err, ErrTargetBlocked) {
			t.Fatalf("Deliver() err = %v, want ErrTargetBlocked", err)
		}
		if res.BaselineTurn != 4 {
			t.Fatalf("Deliver(blocked) BaselineTurn = %d, want 4", res.BaselineTurn)
		}
		for _, call := range fr.calls {
			if call.args[0] == "send" {
				t.Fatalf("send must not be called for a blocked target, got %v", call.args)
			}
		}
	})

	cases := []struct {
		name  string
		state string
		turn  int
		want  int
	}{
		{"done", "done", 7, 7},
		{"idle", "idle", 7, 7},
		{"working", "working", 7, 8},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fr := &fakeRunner{
				reply: func(args []string) ([]byte, []byte, int, error) {
					if args[0] == "get" {
						return []byte(`{"address":"t1","name":"fl1-coder-1","state":"live","status":{"state":"` + tc.state + `"},"labels":{"fleet":"1"},"turn":` + itoa(tc.turn) + `}`), nil, 0, nil
					}
					return nil, nil, 0, nil
				},
			}
			res, err := New(fr).Deliver(context.Background(), "t1", "hello", DeliverOptions{RetryDelay: time.Millisecond})
			if err != nil {
				t.Fatalf("Deliver(status.state=%q) unexpected error: %v", tc.state, err)
			}
			if res.BaselineTurn != tc.want {
				t.Fatalf("Deliver(status.state=%q, turn=%d) BaselineTurn = %d, want %d", tc.state, tc.turn, res.BaselineTurn, tc.want)
			}
		})
	}
}

func TestNoRawHCSendOutsideDeliver(t *testing.T) {
	t.Parallel()
	root := filepath.Join("..")
	var hits []string
	scanned := 0
	sawCLI := false
	sawStation := false
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel := filepath.ToSlash(path)
		if rel == "../hc/deliver.go" || rel == "../hc/client.go" {
			return nil
		}
		scanned++
		if rel == "../cli/cli.go" {
			sawCLI = true
		}
		if rel == "../station/station.go" {
			sawStation = true
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for i, line := range strings.Split(string(data), "\n") {
			if strings.Contains(line, ".Send(") {
				hits = append(hits, rel+":"+itoa(i+1)+": "+strings.TrimSpace(line))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	if scanned == 0 || !sawCLI || !sawStation {
		t.Fatalf("inert guard: scanned=%d sawCLI=%v sawStation=%v", scanned, sawCLI, sawStation)
	}
	if len(hits) > 0 {
		t.Fatalf("found raw .Send( calls outside internal/hc/deliver.go (route through Deliver):\n%s", strings.Join(hits, "\n"))
	}
}

func TestWaitForTurn_ReturnsImmediatelyWhenAdvanced(t *testing.T) {
	t.Parallel()
	polls := 0
	fr := &fakeRunner{
		reply: func(args []string) ([]byte, []byte, int, error) {
			if args[0] == "get" {
				polls++
				return terminalJSON("idle", 6, "claude"), nil, 0, nil
			}
			return nil, nil, 0, nil
		},
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	got, err := WaitForTurn(ctx, New(fr), "t1", 5, 10*time.Second)
	if err != nil {
		t.Fatalf("WaitForTurn() unexpected error: %v", err)
	}
	if got != 6 {
		t.Fatalf("WaitForTurn() turn = %d, want 6", got)
	}
	if polls != 1 {
		t.Fatalf("polls = %d, want 1 (should return immediately without sleeping)", polls)
	}
}

func TestWaitForTurn_DeadlineWhenTurnUnchanged(t *testing.T) {
	t.Parallel()
	polls := 0
	fr := &fakeRunner{
		reply: func(args []string) ([]byte, []byte, int, error) {
			if args[0] == "get" {
				polls++
				return terminalJSON("working", 5, "claude"), nil, 0, nil
			}
			return nil, nil, 0, nil
		},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	got, err := WaitForTurn(ctx, New(fr), "t1", 5, 10*time.Millisecond)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("WaitForTurn() err = %v, want context.DeadlineExceeded", err)
	}
	if got != 5 {
		t.Fatalf("WaitForTurn() last turn = %d, want 5", got)
	}
	if polls == 0 {
		t.Fatalf("expected at least 1 poll, got 0")
	}
}
