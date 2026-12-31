package cli

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cheshirecode/fleet/internal/hc"
	"github.com/cheshirecode/fleet/internal/mail"
)

func awaitTestDeps(runner hc.Runner, env map[string]string) (Deps, *bytes.Buffer, *bytes.Buffer) {
	var stdout, stderr bytes.Buffer
	return Deps{
		Client: hc.New(runner),
		Stdout: &stdout,
		Stderr: &stderr,
		Getenv: func(k string) string { return env[k] },
		Getwd:  func() (string, error) { return "", nil },
	}, &stdout, &stderr
}

func TestCmdAwait_IdleSkipsStaleAndCompletesOnTurnAdvance(t *testing.T) {
	t.Parallel()
	var gets atomic.Int32
	runner := fnRunner(func(_ context.Context, _ string, args ...string) ([]byte, []byte, int, error) {
		if len(args) > 0 && args[0] == "get" {
			switch gets.Add(1) {
			case 1:
				// Snapshot: idle at turn 3 => baseline 3.
				return []byte(`{"address":"t1","name":"fl1-coder-1","state":"live","status":{"state":"idle"},"labels":{"fleet":"1"},"turn":3}`), nil, 0, nil
			case 2:
				// Stale idle at baseline turn 3: must be skipped.
				return []byte(`{"address":"t1","name":"fl1-coder-1","state":"live","status":{"state":"idle"},"labels":{"fleet":"1"},"turn":3}`), nil, 0, nil
			case 3:
				// In-flight turn at turn 3: must keep waiting.
				return []byte(`{"address":"t1","name":"fl1-coder-1","state":"live","status":{"state":"working"},"labels":{"fleet":"1"},"turn":3}`), nil, 0, nil
			default:
				// Turn advanced to 4 and settled as done.
				return []byte(`{"address":"t1","name":"fl1-coder-1","state":"live","status":{"state":"done"},"labels":{"fleet":"1"},"turn":4}`), nil, 0, nil
			}
		}
		return nil, nil, 0, nil
	})

	deps, stdout, stderr := awaitTestDeps(runner, nil)
	rc := cmdAwait(context.Background(), []string{"idle:t1", "--timeout", "3s"}, deps)
	if rc != 0 {
		t.Fatalf("cmdAwait idle:t1 rc=%d, want 0 (stderr=%q)", rc, stderr.String())
	}
	if gets.Load() < 5 {
		t.Fatalf("expected >=5 gets (snapshot + stale idle + working + turn advance + confirm), got %d", gets.Load())
	}
	got := stdout.String()
	if !strings.Contains(got, "idle t1 state=done turn=4 baseline=3") {
		t.Fatalf("stdout = %q, want idle t1 state=done turn=4 baseline=3", got)
	}
}

func TestCmdAwait_IdleTimeoutOnStaleIdle(t *testing.T) {
	t.Parallel()
	var gets atomic.Int32
	runner := fnRunner(func(_ context.Context, _ string, args ...string) ([]byte, []byte, int, error) {
		if len(args) > 0 && args[0] == "get" {
			gets.Add(1)
			return []byte(`{"address":"t1","name":"fl1-coder-1","state":"live","status":{"state":"idle"},"labels":{"fleet":"1"},"turn":3}`), nil, 0, nil
		}
		return nil, nil, 0, nil
	})

	deps, _, stderr := awaitTestDeps(runner, nil)
	rc := cmdAwait(context.Background(), []string{"idle:t1", "--timeout", "100ms"}, deps)
	if rc != 1 {
		t.Fatalf("cmdAwait stale idle timeout rc=%d, want 1 (stderr=%q)", rc, stderr.String())
	}
	if !strings.Contains(stderr.String(), "deadline exceeded") {
		t.Fatalf("stderr = %q, want deadline exceeded", stderr.String())
	}
	if gets.Load() < 2 {
		t.Fatalf("expected snapshot + at least one WaitForTurn poll, got %d gets", gets.Load())
	}
}

func TestCmdAwait_IdleWaitsForSettledAfterTurnAdvance(t *testing.T) {
	t.Parallel()
	var gets atomic.Int32
	runner := fnRunner(func(_ context.Context, _ string, args ...string) ([]byte, []byte, int, error) {
		if len(args) > 0 && args[0] == "get" {
			switch gets.Add(1) {
			case 1:
				return []byte(`{"address":"t1","name":"fl1-coder-1","state":"live","status":{"state":"idle"},"labels":{"fleet":"1"},"turn":3}`), nil, 0, nil
			case 2, 3:
				// Turn advanced to 4 but agent is still working.
				return []byte(`{"address":"t1","name":"fl1-coder-1","state":"live","status":{"state":"working"},"labels":{"fleet":"1"},"turn":4}`), nil, 0, nil
			default:
				return []byte(`{"address":"t1","name":"fl1-coder-1","state":"live","status":{"state":"idle"},"labels":{"fleet":"1"},"turn":4}`), nil, 0, nil
			}
		}
		return nil, nil, 0, nil
	})

	deps, stdout, stderr := awaitTestDeps(runner, nil)
	rc := cmdAwait(context.Background(), []string{"idle:t1", "--timeout", "3s"}, deps)
	if rc != 0 {
		t.Fatalf("cmdAwait rc=%d, want 0 (stderr=%q)", rc, stderr.String())
	}
	if !strings.Contains(stdout.String(), "state=idle turn=4 baseline=3") {
		t.Fatalf("stdout = %q, want state=idle turn=4 baseline=3", stdout.String())
	}
}

func TestCmdAwait_ReportConditionMailboxSkipsStale(t *testing.T) {
	t.Parallel()
	xdg := t.TempDir()
	stateDir := filepath.Join(xdg, "herdr-fleet")
	staleMsg, err := mail.Append(stateDir, "parent-lin", mail.Message{
		From: "worker-lin",
		To:   "parent-lin",
		Body: "old report",
		Kind: "done",
	})
	if err != nil {
		t.Fatalf("seed stale mail: %v", err)
	}

	var gets atomic.Int32
	runner := fnRunner(func(_ context.Context, _ string, args ...string) ([]byte, []byte, int, error) {
		if len(args) > 0 && args[0] == "get" {
			gets.Add(1)
			// Stays idle at turn 2 throughout; completion must come from the new mailbox report.
			return []byte(`{"address":"t1","name":"fl1-coder-1","state":"live","status":{"state":"idle"},"labels":{"fleet":"1","fleet.lineage":"worker-lin","fleet.parent_lineage":"parent-lin"},"turn":2}`), nil, 0, nil
		}
		return nil, nil, 0, nil
	})

	deps, stdout, stderr := awaitTestDeps(runner, map[string]string{
		"XDG_STATE_HOME": xdg,
	})

	type result struct{ rc int }
	doneCh := make(chan result, 1)
	go func() {
		doneCh <- result{rc: cmdAwait(context.Background(), []string{"report:t1", "--timeout", "3s"}, deps)}
	}()

	// Wait briefly to prove staleMsg did not trigger immediate completion.
	select {
	case r := <-doneCh:
		t.Fatalf("cmdAwait returned prematurely on stale report (rc=%d stdout=%q stderr=%q)", r.rc, stdout.String(), stderr.String())
	case <-time.After(150 * time.Millisecond):
	}

	newMsg, err := mail.Append(stateDir, "parent-lin", mail.Message{
		From: "worker-lin",
		To:   "parent-lin",
		Body: "fresh report",
		Kind: "done",
	})
	if err != nil {
		t.Fatalf("append new report: %v", err)
	}

	select {
	case r := <-doneCh:
		if r.rc != 0 {
			t.Fatalf("cmdAwait report:t1 rc=%d, want 0 (stderr=%q)", r.rc, stderr.String())
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("cmdAwait report:t1 did not complete after new report")
	}

	out := stdout.String()
	if strings.Contains(out, staleMsg.ID) {
		t.Fatalf("stdout = %q, must not match stale mail ID %s", out, staleMsg.ID)
	}
	if !strings.Contains(out, newMsg.ID) {
		t.Fatalf("stdout = %q, want new mail ID %s", out, newMsg.ID)
	}
}

func TestCmdAwait_ReportConditionTurnGatedDone(t *testing.T) {
	t.Parallel()
	var gets atomic.Int32
	runner := fnRunner(func(_ context.Context, _ string, args ...string) ([]byte, []byte, int, error) {
		if len(args) > 0 && args[0] == "get" {
			switch gets.Add(1) {
			case 1, 2:
				return []byte(`{"address":"t1","name":"fl1-coder-1","state":"live","status":{"state":"idle"},"labels":{"fleet":"1"},"turn":2}`), nil, 0, nil
			default:
				return []byte(`{"address":"t1","name":"fl1-coder-1","state":"live","status":{"state":"done"},"labels":{"fleet":"1"},"turn":3}`), nil, 0, nil
			}
		}
		return nil, nil, 0, nil
	})

	deps, stdout, stderr := awaitTestDeps(runner, nil)
	rc := cmdAwait(context.Background(), []string{"report:t1", "--timeout", "3s"}, deps)
	if rc != 0 {
		t.Fatalf("cmdAwait report:t1 rc=%d, want 0 (stderr=%q)", rc, stderr.String())
	}
	if !strings.Contains(stdout.String(), "report t1 state=done turn=3 baseline=2") {
		t.Fatalf("stdout = %q, want report t1 state=done turn=3 baseline=2", stdout.String())
	}
}

func TestCmdAwait_ThenSendRoutesThroughDeliver(t *testing.T) {
	t.Parallel()
	var gets atomic.Int32
	var sends atomic.Int32
	var sentText string
	var getsBeforeSend int32
	runner := fnRunner(func(_ context.Context, _ string, args ...string) ([]byte, []byte, int, error) {
		if len(args) == 0 {
			return nil, nil, 0, nil
		}
		switch args[0] {
		case "get":
			n := gets.Add(1)
			if n <= 2 {
				return []byte(`{"address":"t1","name":"fl1-coder-1","state":"live","status":{"state":"idle"},"labels":{"fleet":"1"},"turn":3}`), nil, 0, nil
			}
			return []byte(`{"address":"t1","name":"fl1-coder-1","state":"live","status":{"state":"done"},"labels":{"fleet":"1"},"turn":4}`), nil, 0, nil
		case "send":
			getsBeforeSend = gets.Load()
			sends.Add(1)
			if len(args) >= 3 {
				sentText = args[len(args)-1]
			}
			return nil, nil, 0, nil
		}
		return nil, nil, 0, nil
	})

	deps, stdout, stderr := awaitTestDeps(runner, nil)
	rc := cmdAwait(context.Background(), []string{"idle:t1", "--timeout", "3s", "--then-send", "next step"}, deps)
	if rc != 0 {
		t.Fatalf("cmdAwait --then-send rc=%d, want 0 (stderr=%q)", rc, stderr.String())
	}
	if sends.Load() != 1 {
		t.Fatalf("expected 1 send call via Deliver, got %d", sends.Load())
	}
	// Deliver performs its own pre-read get after WaitForTurn + confirm (4 gets before send).
	if getsBeforeSend < 4 {
		t.Fatalf("expected Deliver pre-read get before send, got %d gets before send", getsBeforeSend)
	}
	if sentText != "next step" {
		t.Fatalf("sent text = %q, want %q", sentText, "next step")
	}
	if !strings.Contains(stdout.String(), "idle t1 state=done turn=4 baseline=3") {
		t.Fatalf("stdout = %q, want idle summary", stdout.String())
	}
}

func TestCmdAwait_ThenSendRefusesBlockedTarget(t *testing.T) {
	t.Parallel()
	var gets atomic.Int32
	var sends atomic.Int32
	runner := fnRunner(func(_ context.Context, _ string, args ...string) ([]byte, []byte, int, error) {
		if len(args) == 0 {
			return nil, nil, 0, nil
		}
		switch args[0] {
		case "get":
			if gets.Add(1) == 1 {
				return []byte(`{"address":"t1","name":"fl1-coder-1","state":"live","status":{"state":"idle"},"labels":{"fleet":"1"},"turn":3}`), nil, 0, nil
			}
			// Turn advanced to 4, but target is blocked => Deliver must refuse.
			return []byte(`{"address":"t1","name":"fl1-coder-1","state":"live","status":{"state":"blocked"},"labels":{"fleet":"1"},"turn":4}`), nil, 0, nil
		case "send":
			sends.Add(1)
			return nil, nil, 0, nil
		}
		return nil, nil, 0, nil
	})

	deps, _, stderr := awaitTestDeps(runner, nil)
	rc := cmdAwait(context.Background(), []string{"idle:t1", "--timeout", "3s", "--then-send", "next step"}, deps)
	if rc != 3 {
		t.Fatalf("cmdAwait blocked --then-send rc=%d, want 3 (stderr=%q)", rc, stderr.String())
	}
	if sends.Load() != 0 {
		t.Fatalf("expected 0 sends for blocked target, got %d", sends.Load())
	}
	if !strings.Contains(stderr.String(), "refused") {
		t.Fatalf("stderr = %q, want refused message", stderr.String())
	}
}

func TestCmdAwait_BackwardCompatPassthroughAndErrors(t *testing.T) {
	t.Parallel()
	var gotWaitArgs []string
	runner := fnRunner(func(_ context.Context, _ string, args ...string) ([]byte, []byte, int, error) {
		if len(args) > 0 && args[0] == "wait" {
			gotWaitArgs = append([]string(nil), args...)
			return []byte("waited\n"), nil, 0, nil
		}
		return nil, nil, 0, nil
	})

	deps, stdout, stderr := awaitTestDeps(runner, nil)
	rc := cmdAwait(context.Background(), []string{"--any", "t1", "t2"}, deps)
	if rc != 0 {
		t.Fatalf("passthrough rc=%d, want 0 (stderr=%q)", rc, stderr.String())
	}
	if strings.Join(gotWaitArgs, " ") != "wait --any t1 t2" {
		t.Fatalf("wait args = %q, want %q", strings.Join(gotWaitArgs, " "), "wait --any t1 t2")
	}
	if strings.TrimSpace(stdout.String()) != "waited" {
		t.Fatalf("stdout = %q, want waited", stdout.String())
	}

	cases := []struct {
		name string
		args []string
		want int
	}{
		{"empty args", nil, 2},
		{"then-send without condition", []string{"--then-send", "hi", "t1"}, 2},
		{"pr and run together", []string{"--pr", "1", "--run", "2"}, 2},
		{"pr with condition", []string{"--pr", "1", "idle:t1"}, 2},
		{"invalid timeout", []string{"idle:t1", "--timeout", "bogus"}, 2},
		{"empty idle addr", []string{"idle:"}, 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, _, _ := awaitTestDeps(runner, nil)
			if got := cmdAwait(context.Background(), tc.args, d); got != tc.want {
				t.Fatalf("cmdAwait(%v) = %d, want %d", tc.args, got, tc.want)
			}
		})
	}
}
