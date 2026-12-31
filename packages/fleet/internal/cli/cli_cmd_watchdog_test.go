package cli

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestCmdRun_TimeoutSetsDeadlineLabel(t *testing.T) {
	t.Parallel()

	t.Run("valid positive duration writes fleet.deadline_ms", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		mock.runJSON = `{"address":"c10","name":"build","state":"live"}`
		deps, _, stderr := testDeps(mock, map[string]string{
			"XDG_STATE_HOME": t.TempDir(),
		}, map[string]bool{"hc": true})

		before := time.Now().Add(2 * time.Minute).UnixMilli()
		if rc := Run(context.Background(), []string{"run", "--no-space", "--timeout", "2m", "--", "go", "test", "./..."}, deps); rc != 0 {
			t.Fatalf("rc=%d stderr=%q", rc, stderr.String())
		}
		after := time.Now().Add(2 * time.Minute).UnixMilli()

		args := mock.findCall("run")
		if args == nil {
			t.Fatalf("expected hc run call")
		}
		var got string
		for i := 0; i < len(args)-1; i++ {
			if args[i] == "--label" && strings.HasPrefix(args[i+1], "fleet.deadline_ms=") {
				got = strings.TrimPrefix(args[i+1], "fleet.deadline_ms=")
				break
			}
		}
		if got == "" {
			t.Fatalf("missing fleet.deadline_ms label in %q", strings.Join(args, " "))
		}
		ms, err := strconv.ParseInt(got, 10, 64)
		if err != nil {
			t.Fatalf("fleet.deadline_ms=%q not int64: %v", got, err)
		}
		if ms < before || ms > after {
			t.Fatalf("fleet.deadline_ms=%d out of expected range [%d, %d]", ms, before, after)
		}
	})

	t.Run("invalid or non-positive timeout fails with exit 2", func(t *testing.T) {
		t.Parallel()
		for _, bad := range []string{"0s", "-5s", "nope"} {
			mock := newMockHC()
			deps, _, stderr := testDeps(mock, map[string]string{
				"XDG_STATE_HOME": t.TempDir(),
			}, map[string]bool{"hc": true})
			rc := Run(context.Background(), []string{"run", "--no-space", "--timeout=" + bad, "--", "echo", "hi"}, deps)
			if rc != 2 {
				t.Fatalf("--timeout=%s rc=%d, want 2 (stderr=%q)", bad, rc, stderr.String())
			}
			if !strings.Contains(stderr.String(), "--timeout must be a positive duration") {
				t.Fatalf("--timeout=%s unexpected stderr=%q", bad, stderr.String())
			}
		}
	})
}

func TestCmdReport_CmdTabPrefix(t *testing.T) {
	t.Parallel()

	t.Run("prefixes [<addr>] on lineage fast path for fleet.kind=cmd", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		mock.getByID["tCmd1"] = `{"address":"tCmd1","name":"go-test","state":"live","labels":{"fleet.kind":"cmd","fleet.parent_lineage":"lin-orch"}}`
		mock.lsJSON = `{"terminals":[{"address":"tOrch","name":"fl0-orchestrator-1","state":"live","labels":{"fleet":"1","fleet.lineage":"lin-orch"}}]}`
		mock.getByID["tOrch"] = `{"address":"tOrch","name":"fl0-orchestrator-1","state":"live","labels":{"fleet":"1","fleet.lineage":"lin-orch"}}`

		deps, _, stderr := testDeps(mock, map[string]string{
			"HC_TERMINAL_ID": "tCmd1",
			"XDG_STATE_HOME": t.TempDir(),
		}, map[string]bool{"hc": true})

		if rc := cmdReport(context.Background(), []string{"done", "tests passed"}, deps); rc != 0 {
			t.Fatalf("rc=%d stderr=%q", rc, stderr.String())
		}
		deliverArgs := mock.findCall("send")
		if deliverArgs == nil {
			t.Fatalf("expected direct deliver call, got calls: %+v", mock.calls)
		}
		joined := strings.Join(deliverArgs, " ")
		want := "[tCmd1] [done] tests passed"
		if !strings.Contains(joined, want) {
			t.Fatalf("deliver args = %q, want prefix %q", joined, want)
		}
	})

	t.Run("prefixes [<addr>] on direct parent fallback for fleet.kind=cmd", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		mock.getByID["tCmd2"] = `{"address":"tCmd2","name":"build","state":"live","parent":"tOrch","labels":{"fleet.kind":"cmd"}}`

		deps, _, stderr := testDeps(mock, map[string]string{
			"HC_TERMINAL_ID": "tCmd2",
			"XDG_STATE_HOME": t.TempDir(),
		}, map[string]bool{"hc": true})

		if rc := cmdReport(context.Background(), []string{"done", "build ok"}, deps); rc != 0 {
			t.Fatalf("rc=%d stderr=%q", rc, stderr.String())
		}
		deliverArgs := mock.findCall("send")
		if deliverArgs == nil {
			t.Fatalf("expected direct deliver call, got calls: %+v", mock.calls)
		}
		joined := strings.Join(deliverArgs, " ")
		want := "[tCmd2] [done] build ok"
		if !strings.Contains(joined, want) {
			t.Fatalf("deliver args = %q, want prefix %q", joined, want)
		}
	})

	t.Run("does not prefix non-cmd tabs", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		mock.getByID["tW1"] = `{"address":"tW1","name":"fl1-coder-1","state":"live","labels":{"fleet":"1","fleet.lineage":"lin-w1","fleet.parent_lineage":"lin-orch"}}`
		mock.lsJSON = `{"terminals":[{"address":"tOrch","name":"fl0-orchestrator-1","state":"live","labels":{"fleet":"1","fleet.lineage":"lin-orch"}}]}`
		mock.getByID["tOrch"] = `{"address":"tOrch","name":"fl0-orchestrator-1","state":"live","labels":{"fleet":"1","fleet.lineage":"lin-orch"}}`

		deps, _, stderr := testDeps(mock, map[string]string{
			"HC_TERMINAL_ID": "tW1",
			"XDG_STATE_HOME": t.TempDir(),
		}, map[string]bool{"hc": true})

		if rc := cmdReport(context.Background(), []string{"done", "worker ok"}, deps); rc != 0 {
			t.Fatalf("rc=%d stderr=%q", rc, stderr.String())
		}
		deliverArgs := mock.findCall("send")
		if deliverArgs == nil {
			t.Fatalf("expected direct deliver call, got calls: %+v", mock.calls)
		}
		joined := strings.Join(deliverArgs, " ")
		if strings.Contains(joined, "[tW1]") {
			t.Fatalf("non-cmd tab must not be prefixed: %q", joined)
		}
		if !strings.Contains(joined, "[done] worker ok") {
			t.Fatalf("deliver args = %q, want %q", joined, "[done] worker ok")
		}
	})
}
