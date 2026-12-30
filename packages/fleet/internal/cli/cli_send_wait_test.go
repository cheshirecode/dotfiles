package cli

import (
	"bytes"
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cheshirecode/fleet/internal/hc"
)

func sendTestDeps(runner hc.Runner) (Deps, *bytes.Buffer, *bytes.Buffer) {
	var stdout, stderr bytes.Buffer
	return Deps{
		Client: hc.New(runner),
		Stdout: &stdout,
		Stderr: &stderr,
		Getenv: func(string) string { return "" },
	}, &stdout, &stderr
}

func TestCmdSend_WaitTurnAdvances(t *testing.T) {
	t.Parallel()
	var gets atomic.Int32
	runner := fnRunner(func(_ context.Context, _ string, args ...string) ([]byte, []byte, int, error) {
		if len(args) > 0 && args[0] == "get" {
			n := gets.Add(1)
			if n == 1 {
				// Deliver pre-read: idle at turn 3 => BaselineTurn = 3.
				return []byte(`{"address":"t1","name":"fl1-coder-1","state":"live","status":{"state":"idle"},"labels":{"fleet":"1"},"turn":3}`), nil, 0, nil
			}
			// First WaitForTurn poll: turn advanced to 4.
			return []byte(`{"address":"t1","name":"fl1-coder-1","state":"live","status":{"state":"done"},"labels":{"fleet":"1"},"turn":4}`), nil, 0, nil
		}
		return nil, nil, 0, nil
	})
	deps, _, stderr := sendTestDeps(runner)
	rc := cmdSend(context.Background(), []string{"--wait-turn", "--wait-timeout", "2s", "t1", "hello"}, deps)
	if rc != 0 {
		t.Fatalf("cmdSend --wait-turn rc=%d, want 0 (stderr=%q)", rc, stderr.String())
	}
	if gets.Load() < 2 {
		t.Fatalf("expected Deliver get + WaitForTurn get, got %d gets", gets.Load())
	}
}

func TestCmdSend_WaitTurnTimeout(t *testing.T) {
	t.Parallel()
	var gets atomic.Int32
	runner := fnRunner(func(_ context.Context, _ string, args ...string) ([]byte, []byte, int, error) {
		if len(args) > 0 && args[0] == "get" {
			gets.Add(1)
			// Always stays at turn 3 (<= BaselineTurn 3).
			return []byte(`{"address":"t1","name":"fl1-coder-1","state":"live","status":{"state":"idle"},"labels":{"fleet":"1"},"turn":3}`), nil, 0, nil
		}
		return nil, nil, 0, nil
	})
	deps, _, stderr := sendTestDeps(runner)
	rc := cmdSend(context.Background(), []string{"--wait-turn", "--wait-timeout", "50ms", "t1", "hello"}, deps)
	if rc != 1 {
		t.Fatalf("cmdSend --wait-turn timeout rc=%d, want 1 (stderr=%q)", rc, stderr.String())
	}
	if !strings.Contains(stderr.String(), "deadline exceeded") {
		t.Fatalf("stderr = %q, want deadline exceeded", stderr.String())
	}
	if gets.Load() < 2 {
		t.Fatalf("expected Deliver get + WaitForTurn get, got %d gets", gets.Load())
	}
}

func TestCmdSend_WaitTurnInvalidTimeout(t *testing.T) {
	t.Parallel()
	deps, _, stderr := testDeps(newMockHC(), map[string]string{}, nil)
	rc := cmdSend(context.Background(), []string{"--wait-turn", "--wait-timeout", "notaduration", "t1", "hello"}, deps)
	if rc != 2 {
		t.Fatalf("cmdSend invalid --wait-timeout rc=%d, want 2 (stderr=%q)", rc, stderr.String())
	}
	if !strings.Contains(stderr.String(), "invalid --wait-timeout") {
		t.Fatalf("stderr = %q, want invalid --wait-timeout message", stderr.String())
	}
}
