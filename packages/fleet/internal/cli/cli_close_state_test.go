package cli

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestClose_StateFinishedDryRun(t *testing.T) {
	t.Parallel()

	mock := newMockHC()
	mock.lsJSON = `{"terminals":[
		{"address":"t1","name":"fl1-coder-1","state":"finished"},
		{"address":"t2","name":"fl1-coder-2","state":"live"},
		{"address":"t3","name":"user-shell","state":"finished"},
		{"address":"t4","name":"fl1-orch-4","state":"finished"},
		{"address":"t5","name":"fl2-child-5","state":"live","parent":"t4"},
		{"address":"t6","name":"fl1-self-6","state":"finished"}
	]}`
	mock.getByID["t1"] = `{"address":"t1","name":"fl1-coder-1","state":"finished","labels":{"fleet":"1","fleet.lineage":"lin-1"}}`
	mock.getByID["t2"] = `{"address":"t2","name":"fl1-coder-2","state":"live","labels":{"fleet":"1","fleet.lineage":"lin-2"}}`
	mock.getByID["t3"] = `{"address":"t3","name":"user-shell","state":"finished","foreground":{"name":"vim","pid":123,"argv":["vim","todo.md"]},"labels":{"owner":"human"}}`
	mock.getByID["t4"] = `{"address":"t4","name":"fl1-orch-4","state":"finished","labels":{"fleet":"1","fleet.lineage":"lin-4"}}`
	mock.getByID["t5"] = `{"address":"t5","name":"fl2-child-5","state":"live","parent":"t4","labels":{"fleet":"1","fleet.lineage":"lin-5","fleet.parent_lineage":"lin-4"}}`
	mock.getByID["t6"] = `{"address":"t6","name":"fl1-self-6","state":"finished","labels":{"fleet":"1","fleet.lineage":"lin-6"}}`

	deps, stdout, stderr := testDeps(mock, map[string]string{
		"XDG_STATE_HOME": t.TempDir(),
		"HC_TERMINAL_ID": "t6",
	}, map[string]bool{"hc": true})

	rc := Run(context.Background(), []string{"close", "--state", "finished", "--dry-run", "--json"}, deps)
	if rc != 0 {
		t.Fatalf("rc=%d, want 0 (stderr=%q)", rc, stderr.String())
	}
	if mock.countCmd("kill") != 0 || mock.countCmd("rm") != 0 {
		t.Fatalf("expected zero kill/rm in --dry-run, calls=%v", mock.calls)
	}

	var report closeBulkReport
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
		t.Fatalf("unmarshal json report %q: %v", stdout.String(), err)
	}
	if !report.DryRun {
		t.Fatalf("report.DryRun=false, want true")
	}
	if report.State != "finished" {
		t.Fatalf("report.State=%q, want finished", report.State)
	}
	if report.Summary.Matched != 4 || report.Summary.Planned != 1 || report.Summary.Refused != 1 || report.Summary.Skipped != 2 || report.Summary.Errors != 0 {
		t.Fatalf("unexpected summary: %+v", report.Summary)
	}

	byAddr := map[string]closeTargetResult{}
	for _, r := range report.Results {
		byAddr[r.Address] = r
	}
	if _, ok := byAddr["t2"]; ok {
		t.Fatalf("live terminal t2 should not match --state finished")
	}
	if got := byAddr["t1"]; got.Action != "would_close" {
		t.Fatalf("t1 action=%q, want would_close", got.Action)
	}
	if got := byAddr["t3"]; got.Action != "refused" || !strings.Contains(got.Command, "vim todo.md") {
		t.Fatalf("t3=%+v, want refused with command vim todo.md", got)
	}
	if got := byAddr["t4"]; got.Action != "skipped" || !strings.Contains(got.Reason, "live children") || len(got.Children) != 1 {
		t.Fatalf("t4=%+v, want skipped due to 1 live child", got)
	}
	if got := byAddr["t6"]; got.Action != "skipped" || !strings.Contains(got.Reason, "calling terminal") {
		t.Fatalf("t6=%+v, want skipped as calling terminal", got)
	}
}

func TestClose_StateFinishedSkipsNonFleetAndChildren(t *testing.T) {
	t.Parallel()

	mock := newMockHC()
	mock.lsJSON = `{"terminals":[
		{"address":"t10","name":"plain-shell","state":"finished"},
		{"address":"t11","name":"fl1-parent","state":"finished"},
		{"address":"t12","name":"fl2-live-child","state":"live","parent":"t11"},
		{"address":"t13","name":"fl1-cmd","state":"finished"},
		{"address":"t14","name":"fl1-worker","state":"finished"}
	]}`
	mock.getByID["t10"] = `{"address":"t10","name":"plain-shell","state":"finished","foreground":{"name":"bash","pid":111},"labels":{}}`
	mock.getByID["t11"] = `{"address":"t11","name":"fl1-parent","state":"finished","labels":{"fleet":"1","fleet.lineage":"lin-p11"}}`
	mock.getByID["t12"] = `{"address":"t12","name":"fl2-live-child","state":"live","parent":"t11","labels":{"fleet":"1","fleet.lineage":"lin-c12"}}`
	mock.getByID["t13"] = `{"address":"t13","name":"fl1-cmd","state":"finished","labels":{"fleet.kind":"cmd","fleet.lineage":"lin-cmd13"}}`
	mock.getByID["t14"] = `{"address":"t14","name":"fl1-worker","state":"finished","labels":{"fleet":"1","fleet.lineage":"lin-w14"}}`

	deps, stdout, stderr := testDeps(mock, map[string]string{
		"XDG_STATE_HOME": t.TempDir(),
	}, map[string]bool{"hc": true})

	rc := Run(context.Background(), []string{"close", "--state=finished"}, deps)
	if rc != 0 {
		t.Fatalf("rc=%d, want 0 (stderr=%q)", rc, stderr.String())
	}
	if mock.countCmd("kill") != 2 || mock.countCmd("rm") != 2 {
		t.Fatalf("expected kill=2 rm=2 (t13, t14), got kill=%d rm=%d calls=%v", mock.countCmd("kill"), mock.countCmd("rm"), mock.calls)
	}
	out := stdout.String()
	for _, want := range []string{
		"refused t10 (plain-shell)",
		"bash",
		"--force",
		"skipped t11 (fl1-parent): has live children",
		"fl2-live-child (t12)",
		"closed t13 (fl1-cmd)",
		"closed t14 (fl1-worker)",
		"summary: matched=4 closed=2 skipped=1 refused=1 errors=0",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("stdout missing %q:\n%s", want, out)
		}
	}
}

func TestClose_StateFinishedForceAndNoMatch(t *testing.T) {
	t.Parallel()

	t.Run("force closes non-fleet finished tab", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		mock.lsJSON = `{"terminals":[
			{"address":"t20","name":"user-shell","state":"finished"},
			{"address":"t21","name":"fl1-done","state":"finished"}
		]}`
		mock.getByID["t20"] = `{"address":"t20","name":"user-shell","state":"finished","labels":{"owner":"human"}}`
		mock.getByID["t21"] = `{"address":"t21","name":"fl1-done","state":"finished","labels":{"fleet":"1","fleet.lineage":"lin-21"}}`
		deps, stdout, stderr := testDeps(mock, map[string]string{
			"XDG_STATE_HOME": t.TempDir(),
		}, map[string]bool{"hc": true})

		rc := Run(context.Background(), []string{"close", "--state", "finished", "--force", "--json"}, deps)
		if rc != 0 {
			t.Fatalf("rc=%d, want 0 (stderr=%q)", rc, stderr.String())
		}
		if mock.countCmd("kill") != 2 || mock.countCmd("rm") != 2 {
			t.Fatalf("expected kill=2 rm=2 with --force, calls=%v", mock.calls)
		}
		var report closeBulkReport
		if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if report.Summary.Closed != 2 || report.Summary.Refused != 0 {
			t.Fatalf("unexpected summary: %+v", report.Summary)
		}
	})

	t.Run("exact state match ignores near-matches", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		mock.lsJSON = `{"terminals":[
			{"address":"t30","name":"fl1-live","state":"live"},
			{"address":"t31","name":"fl1-other","state":"finished_old"}
		]}`
		deps, stdout, stderr := testDeps(mock, map[string]string{
			"XDG_STATE_HOME": t.TempDir(),
		}, map[string]bool{"hc": true})

		rc := Run(context.Background(), []string{"close", "--state", "finished"}, deps)
		if rc != 0 {
			t.Fatalf("rc=%d, want 0 (stderr=%q)", rc, stderr.String())
		}
		if mock.countCmd("kill") != 0 || mock.countCmd("rm") != 0 {
			t.Fatalf("expected no kill/rm, calls=%v", mock.calls)
		}
		if !strings.Contains(stdout.String(), "no terminals matching state=finished") {
			t.Fatalf("unexpected stdout: %q", stdout.String())
		}
	})

	t.Run("rejects combining --state with target name", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		deps, _, stderr := testDeps(mock, map[string]string{
			"XDG_STATE_HOME": t.TempDir(),
		}, map[string]bool{"hc": true})

		rc := Run(context.Background(), []string{"close", "--state", "finished", "t1"}, deps)
		if rc != 2 {
			t.Fatalf("rc=%d, want 2 (stderr=%q)", rc, stderr.String())
		}
	})
}
