package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cheshirecode/fleet/internal/lineage"
)

func TestCmdRevive_Help(t *testing.T) {
	t.Parallel()

	for _, flag := range []string{"-h", "--help"} {
		t.Run(flag, func(t *testing.T) {
			deps, stdout, stderr := testDeps(newMockHC(), map[string]string{}, map[string]bool{"hc": true})
			rc := Run(context.Background(), []string{"revive", flag}, deps)
			if rc != 0 {
				t.Fatalf("revive %s rc = %d, want 0 (stderr=%q)", flag, rc, stderr.String())
			}
			if !strings.HasPrefix(stdout.String(), "usage: fleet revive ") {
				t.Fatalf("stdout = %q, want usage line", stdout.String())
			}
		})
	}
}

func TestCmdRevive_RefusesLiveLineage(t *testing.T) {
	t.Parallel()

	stateHome := t.TempDir()
	cfgPath := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(cfgPath, []byte("DEFAULT_HARNESS=opencode\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	mock := newMockHC()
	termJSON := `{"address":"t10","name":"fl1-coder-1","template":"fleet-coder","state":"live","status":"idle","labels":{"fleet.lane":"fleet-coder","fleet.lineage":"lin-live","fleet.gen":"1","fleet.harness":"opencode"}}`
	mock.lsJSON = `{"terminals":[` + termJSON + `]}`
	mock.getByID["t10"] = termJSON

	env := map[string]string{
		"HERDR_FLEET_CONFIG": cfgPath,
		"XDG_STATE_HOME":     stateHome,
	}
	deps, _, stderr := testDeps(mock, env, map[string]bool{"hc": true})
	rc := Run(context.Background(), []string{"revive", "lin-live"}, deps)
	if rc != 3 {
		t.Fatalf("revive live rc = %d, want 3 (stderr=%q)", rc, stderr.String())
	}
	if !strings.Contains(stderr.String(), "already live") {
		t.Fatalf("stderr = %q, want already live refusal", stderr.String())
	}
}

func TestCmdRevive_AbsentLineageError(t *testing.T) {
	t.Parallel()

	stateHome := t.TempDir()
	cfgPath := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(cfgPath, []byte("DEFAULT_HARNESS=opencode\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	mock := newMockHC()
	mock.lsJSON = `{"terminals":[]}`

	env := map[string]string{
		"HERDR_FLEET_CONFIG": cfgPath,
		"XDG_STATE_HOME":     stateHome,
	}
	deps, _, stderr := testDeps(mock, env, map[string]bool{"hc": true})
	rc := Run(context.Background(), []string{"revive", "lin-missing"}, deps)
	if rc != 3 {
		t.Fatalf("revive absent rc = %d, want 3 (stderr=%q)", rc, stderr.String())
	}
	if !strings.Contains(stderr.String(), "absent") {
		t.Fatalf("stderr = %q, want absent refusal", stderr.String())
	}
}

func TestCmdRevive_DryRun(t *testing.T) {
	t.Parallel()

	stateHome := t.TempDir()
	stateDir := filepath.Join(stateHome, "herdr-fleet")
	cfgPath := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(cfgPath, []byte("DEFAULT_HARNESS=opencode\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cwd := t.TempDir()

	if err := lineage.RecordCycle(stateDir, "lin-dry", lineage.CycleEntry{
		OldAddress: "t1",
		NewAddress: "t2",
		Reason:     "threshold",
		Timestamp:  time.Now().UTC().Format(time.RFC3339),
		Worktree:   cwd,
	}); err != nil {
		t.Fatal(err)
	}

	mock := newMockHC()
	mock.lsJSON = `{"terminals":[]}`
	mock.getByID["t2"] = `{"address":"t2","name":"fl1-coder-1","template":"fleet-coder","state":"closed","cwd":"` + cwd + `","labels":{"fleet.lane":"fleet-coder","fleet.lineage":"lin-dry","fleet.gen":"1","fleet.harness":"agy","fleet.model":"gemini-2.5-pro","fleet.worktree":"` + cwd + `"}}`

	env := map[string]string{
		"HERDR_FLEET_CONFIG": cfgPath,
		"XDG_STATE_HOME":     stateHome,
	}
	deps, stdout, stderr := testDeps(mock, env, map[string]bool{"hc": true})
	rc := Run(context.Background(), []string{"revive", "lin-dry", "--dry-run", "--json"}, deps)
	if rc != 0 {
		t.Fatalf("revive --dry-run rc = %d, want 0 (stderr=%q)", rc, stderr.String())
	}

	var rec reviveRecord
	if err := json.Unmarshal(stdout.Bytes(), &rec); err != nil {
		t.Fatalf("unmarshal dry-run JSON: %v (stdout=%q)", err, stdout.String())
	}
	if !rec.DryRun {
		t.Fatalf("expected dry_run=true, got %+v", rec)
	}
	if rec.Lineage != "lin-dry" || rec.Gen != 2 || rec.Harness != "agy" || rec.Model != "gemini-2.5-pro" || rec.Cwd != cwd {
		t.Fatalf("unexpected dry-run record: %+v", rec)
	}

	// Verify no history entry was appended and no terminal was spawned.
	entries, err := lineage.ReadHistory(stateDir, "lin-dry")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("dry-run mutated lineage history: got %d entries, want 1", len(entries))
	}
	for _, call := range mock.calls {
		if len(call) > 0 && call[0] == "run" {
			t.Fatalf("dry-run called hc run: %v", call)
		}
	}
}

func TestCmdRevive_SuccessIncrementsGeneration(t *testing.T) {
	t.Parallel()

	stateHome := t.TempDir()
	stateDir := filepath.Join(stateHome, "herdr-fleet")
	cfgPath := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(cfgPath, []byte("DEFAULT_HARNESS=opencode\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cwd := t.TempDir()

	if err := lineage.RecordCycle(stateDir, "lin-closed", lineage.CycleEntry{
		OldAddress: "t1",
		NewAddress: "t2",
		Reason:     "threshold",
		Timestamp:  time.Now().UTC().Format(time.RFC3339),
		Worktree:   cwd,
	}); err != nil {
		t.Fatal(err)
	}

	mock := newMockHC()
	mock.lsJSON = `{"terminals":[]}`
	mock.getByID["t2"] = `{"address":"t2","name":"fl1-coder-1","template":"fleet-coder","state":"closed","cwd":"` + cwd + `","labels":{"fleet.lane":"fleet-reviewer","fleet.lineage":"lin-closed","fleet.gen":"1","fleet.harness":"claude","fleet.model":"sonnet","fleet.worktree":"` + cwd + `","fleet.parent_lineage":"lin-orch","herdr.space":"sp1"}}`
	mock.runJSON = `{"address":"t99","name":"fl2-reviewer-1","first_message":{"sent":true}}`

	env := map[string]string{
		"HERDR_FLEET_CONFIG": cfgPath,
		"XDG_STATE_HOME":     stateHome,
	}
	deps, stdout, stderr := testDeps(mock, env, map[string]bool{"hc": true})
	deps.WorktreeAttach = func(_ context.Context, path string) (string, error) {
		return path, nil
	}

	rc := Run(context.Background(), []string{"revive", "lin-closed", "--json"}, deps)
	if rc != 0 {
		t.Fatalf("revive rc = %d, want 0 (stderr=%q)", rc, stderr.String())
	}

	var rec reviveRecord
	if err := json.Unmarshal(stdout.Bytes(), &rec); err != nil {
		t.Fatalf("unmarshal revive JSON: %v (stdout=%q)", err, stdout.String())
	}
	if rec.NewAddress != "t99" || rec.PrevAddress != "t2" || rec.Gen != 2 || rec.Lane != "fleet-reviewer" || rec.Harness != "claude" || rec.Model != "sonnet" || rec.Worktree != cwd || rec.Parent != "lin-orch" || rec.Space != "sp1" || rec.Status != "ok" {
		t.Fatalf("unexpected revive record: %+v", rec)
	}

	entries, err := lineage.ReadHistory(stateDir, "lin-closed")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("history len = %d, want 2", len(entries))
	}
	if entries[1].OldAddress != "t2" || entries[1].NewAddress != "t99" || entries[1].Reason != "revive" || entries[1].Worktree != cwd {
		t.Fatalf("unexpected recorded cycle entry: %+v", entries[1])
	}
}
