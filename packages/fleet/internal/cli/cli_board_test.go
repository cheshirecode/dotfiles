package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/cheshirecode/fleet/internal/board"
)

func TestCmdBoard_JSONRoundTripAndWorkflow(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	env := map[string]string{"XDG_STATE_HOME": stateDir}

	runJSON := func(args ...string) ([]byte, int, string) {
		t.Helper()
		deps, stdout, stderr := testDeps(newMockHC(), env, nil)
		rc := Run(context.Background(), append([]string{"board"}, args...), deps)
		return stdout.Bytes(), rc, stderr.String()
	}

	// 1. add with repeatable and comma-separated --depends and --blocker
	out, rc, errStr := runJSON("add",
		"--id", "b-0001",
		"--title", "Base task",
		"--swimlane", board.SwimlaneBoardPlanning,
		"--column", board.ColumnReady,
		"--priority", board.PriorityP1,
		"--impact", "4",
		"--owner", "fl0-orch-1",
		"--adr", "ADR-0026",
		"--worklog", "board-cli",
		"--blocker", "ext-1,ext-2",
		"--blocker", "ext-3",
		"--json",
	)
	if rc != 0 {
		t.Fatalf("add b-0001 rc=%d, want 0 (stderr=%q)", rc, errStr)
	}
	var addResp boardCardJSON
	if err := json.Unmarshal(out, &addResp); err != nil {
		t.Fatalf("decode add json: %v (raw=%q)", err, string(out))
	}
	if addResp.SchemaVersion != board.SchemaVersion {
		t.Fatalf("add schema_version=%d, want %d", addResp.SchemaVersion, board.SchemaVersion)
	}
	if addResp.Card.ID != "b-0001" || addResp.Card.Column != board.ColumnReady || addResp.Card.Priority != board.PriorityP1 || addResp.Card.Impact != 4 {
		t.Fatalf("unexpected add card: %+v", addResp.Card)
	}
	wantBlockers := []string{"ext-1", "ext-2", "ext-3"}
	if !reflect.DeepEqual(addResp.Card.Blockers, wantBlockers) {
		t.Fatalf("add blockers=%v, want %v", addResp.Card.Blockers, wantBlockers)
	}

	// 2. add dependent card with higher priority
	out, rc, errStr = runJSON("add",
		"--title", "Dependent task",
		"--swimlane", board.SwimlaneBoardPlanning,
		"--column", board.ColumnReady,
		"--priority", board.PriorityP0,
		"--impact", "5",
		"--depends", "b-0001,b-0009",
		"--depends", "b-0010",
		"--json",
	)
	if rc != 0 {
		t.Fatalf("add dependent rc=%d, want 0 (stderr=%q)", rc, errStr)
	}
	var depAdd boardCardJSON
	if err := json.Unmarshal(out, &depAdd); err != nil {
		t.Fatalf("decode dependent add json: %v", err)
	}
	if depAdd.SchemaVersion != board.SchemaVersion {
		t.Fatalf("dep add schema_version=%d, want %d", depAdd.SchemaVersion, board.SchemaVersion)
	}
	wantDeps := []string{"b-0001", "b-0009", "b-0010"}
	if !reflect.DeepEqual(depAdd.Card.DependsOn, wantDeps) {
		t.Fatalf("depends_on=%v, want %v", depAdd.Card.DependsOn, wantDeps)
	}
	depID := depAdd.Card.ID

	// 3. next skips dependent card because deps are not done, picks b-0001
	out, rc, errStr = runJSON("next", "--swimlane", board.SwimlaneBoardPlanning, "--json")
	if rc != 0 {
		t.Fatalf("next rc=%d, want 0 (stderr=%q)", rc, errStr)
	}
	var nextResp boardNextJSON
	if err := json.Unmarshal(out, &nextResp); err != nil {
		t.Fatalf("decode next json: %v (raw=%q)", err, string(out))
	}
	if nextResp.SchemaVersion != board.SchemaVersion || !nextResp.Found || nextResp.Card == nil {
		t.Fatalf("unexpected next resp: %+v", nextResp)
	}
	if nextResp.Card.ID != "b-0001" {
		t.Fatalf("next picked %q, want b-0001", nextResp.Card.ID)
	}

	// 4. ls --json returns both cards ordered by priority/impact
	out, rc, errStr = runJSON("ls", "--swimlane", board.SwimlaneBoardPlanning, "--json")
	if rc != 0 {
		t.Fatalf("ls rc=%d, want 0 (stderr=%q)", rc, errStr)
	}
	var lsResp boardListJSON
	if err := json.Unmarshal(out, &lsResp); err != nil {
		t.Fatalf("decode ls json: %v (raw=%q)", err, string(out))
	}
	if lsResp.SchemaVersion != board.SchemaVersion || lsResp.Count != 2 || len(lsResp.Cards) != 2 {
		t.Fatalf("unexpected ls resp: %+v", lsResp)
	}
	if lsResp.Cards[0].ID != depID || lsResp.Cards[1].ID != "b-0001" {
		t.Fatalf("unexpected ls order: [%s, %s]", lsResp.Cards[0].ID, lsResp.Cards[1].ID)
	}

	// 5. update --json changes depends_on to just b-0001 and clears blockers
	out, rc, errStr = runJSON("update",
		"--id", depID,
		"--title", "Dependent task v2",
		"--depends", "b-0001",
		"--adr", "ADR-0026",
		"--worklog", "dep-slug",
		"--clear-blocker",
		"--json",
	)
	if rc != 0 {
		t.Fatalf("update rc=%d, want 0 (stderr=%q)", rc, errStr)
	}
	var updResp boardCardJSON
	if err := json.Unmarshal(out, &updResp); err != nil {
		t.Fatalf("decode update json: %v (raw=%q)", err, string(out))
	}
	if updResp.SchemaVersion != board.SchemaVersion {
		t.Fatalf("update schema_version=%d, want %d", updResp.SchemaVersion, board.SchemaVersion)
	}
	if updResp.Card.Title != "Dependent task v2" || !reflect.DeepEqual(updResp.Card.DependsOn, []string{"b-0001"}) {
		t.Fatalf("unexpected updated card: %+v", updResp.Card)
	}

	// 6. move b-0001 done using positional args, clearing blockers and updating owner
	out, rc, errStr = runJSON("move", "b-0001", board.ColumnDone, "--owner", "fl1-coder-1", "--clear-blocker", "--json")
	if rc != 0 {
		t.Fatalf("move rc=%d, want 0 (stderr=%q)", rc, errStr)
	}
	var moveResp boardCardJSON
	if err := json.Unmarshal(out, &moveResp); err != nil {
		t.Fatalf("decode move json: %v (raw=%q)", err, string(out))
	}
	if moveResp.SchemaVersion != board.SchemaVersion {
		t.Fatalf("move schema_version=%d, want %d", moveResp.SchemaVersion, board.SchemaVersion)
	}
	if moveResp.Card.Column != board.ColumnDone || moveResp.Card.OwnerLineage != "fl1-coder-1" || len(moveResp.Card.Blockers) != 0 {
		t.Fatalf("unexpected moved card: %+v", moveResp.Card)
	}

	// 7. now next selects depID because b-0001 is done
	out, rc, errStr = runJSON("next", "--swimlane", board.SwimlaneBoardPlanning, "--json")
	if rc != 0 {
		t.Fatalf("next after done rc=%d, want 0 (stderr=%q)", rc, errStr)
	}
	nextResp = boardNextJSON{}
	if err := json.Unmarshal(out, &nextResp); err != nil {
		t.Fatalf("decode next after done json: %v", err)
	}
	if !nextResp.Found || nextResp.Card == nil || nextResp.Card.ID != depID {
		t.Fatalf("expected next to pick %s, got %+v", depID, nextResp)
	}

	// 8. move using --id and --column flags to done, then next returns found=false
	out, rc, errStr = runJSON("move", "--id", depID, "--column", board.ColumnDone, "--json")
	if rc != 0 {
		t.Fatalf("move flag form rc=%d, want 0 (stderr=%q)", rc, errStr)
	}
	out, rc, errStr = runJSON("next", "--json")
	if rc != 0 {
		t.Fatalf("next empty rc=%d, want 0 (stderr=%q)", rc, errStr)
	}
	nextResp = boardNextJSON{}
	if err := json.Unmarshal(out, &nextResp); err != nil {
		t.Fatalf("decode next empty json: %v", err)
	}
	if nextResp.SchemaVersion != board.SchemaVersion || nextResp.Found || nextResp.Card != nil {
		t.Fatalf("expected found=false, got %+v", nextResp)
	}
}

func TestCmdBoard_SeedHintDoesNotAutoSeed(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	env := map[string]string{"XDG_STATE_HOME": stateDir}

	deps, stdout, stderr := testDeps(newMockHC(), env, nil)
	rc := Run(context.Background(), []string{"board", "seed-hint", "--json"}, deps)
	if rc != 0 {
		t.Fatalf("seed-hint rc=%d, want 0 (stderr=%q)", rc, stderr.String())
	}
	var resp boardSeedHintJSON
	if err := json.Unmarshal(stdout.Bytes(), &resp); err != nil {
		t.Fatalf("decode seed-hint json: %v (raw=%q)", err, stdout.String())
	}
	if resp.SchemaVersion != board.SchemaVersion || resp.AutoSeeded {
		t.Fatalf("unexpected seed-hint resp: %+v", resp)
	}
	if !reflect.DeepEqual(resp.Swimlanes, board.Swimlanes) || !reflect.DeepEqual(resp.Columns, board.Columns) {
		t.Fatalf("seed-hint enums mismatch: %+v", resp)
	}
	for _, fn := range []string{board.LogFilename, board.SnapshotFilename} {
		p := filepath.Join(stateDir, "herdr-fleet", fn)
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("seed-hint must not create %s (stat err=%v)", p, err)
		}
	}

	// Text form also succeeds without touching disk.
	deps, stdout, stderr = testDeps(newMockHC(), env, nil)
	rc = Run(context.Background(), []string{"board", "seed-hint"}, deps)
	if rc != 0 || !strings.Contains(stdout.String(), "never auto-seeded") {
		t.Fatalf("seed-hint text rc=%d stdout=%q stderr=%q", rc, stdout.String(), stderr.String())
	}
}

func TestCmdBoard_ValidationErrorsExit2(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	env := map[string]string{"XDG_STATE_HOME": stateDir}

	// Seed one valid card for update/move validation checks.
	deps, _, stderr := testDeps(newMockHC(), env, nil)
	if rc := Run(context.Background(), []string{
		"board", "add", "--id", "b-0001", "--title", "Valid", "--swimlane", board.SwimlaneStationCore, "--impact", "3",
	}, deps); rc != 0 {
		t.Fatalf("seed add failed rc=%d stderr=%q", rc, stderr.String())
	}

	cases := []struct {
		name string
		args []string
	}{
		{"unknown subcommand", []string{"board", "bogus"}},
		{"add invalid swimlane", []string{"board", "add", "--title", "x", "--swimlane", "bad-lane", "--impact", "3"}},
		{"add invalid column", []string{"board", "add", "--title", "x", "--swimlane", "station-core", "--column", "bad-col", "--impact", "3"}},
		{"add invalid priority", []string{"board", "add", "--title", "x", "--swimlane", "station-core", "--priority", "P9", "--impact", "3"}},
		{"add invalid impact low", []string{"board", "add", "--title", "x", "--swimlane", "station-core", "--impact", "0"}},
		{"add invalid impact high", []string{"board", "add", "--title", "x", "--swimlane", "station-core", "--impact", "6"}},
		{"add invalid impact alpha", []string{"board", "add", "--title", "x", "--swimlane", "station-core", "--impact", "high"}},
		{"add duplicate id", []string{"board", "add", "--id", "b-0001", "--title", "dup", "--swimlane", "station-core", "--impact", "3"}},
		{"move missing column", []string{"board", "move", "b-0001"}},
		{"move invalid column", []string{"board", "move", "b-0001", "nope"}},
		{"move unknown id", []string{"board", "move", "b-9999", "ready"}},
		{"update no fields", []string{"board", "update", "b-0001"}},
		{"update invalid swimlane", []string{"board", "update", "b-0001", "--swimlane", "nope"}},
		{"update invalid column", []string{"board", "update", "b-0001", "--column", "nope"}},
		{"update invalid priority", []string{"board", "update", "b-0001", "--priority", "P3"}},
		{"update invalid impact", []string{"board", "update", "b-0001", "--impact", "7"}},
		{"update invalid impact alpha", []string{"board", "update", "b-0001", "--impact", "nope"}},
		{"update unknown id", []string{"board", "update", "b-9999", "--title", "x"}},
		{"ls invalid swimlane", []string{"board", "ls", "--swimlane", "nope"}},
		{"ls invalid column", []string{"board", "ls", "--column", "nope"}},
		{"ls invalid priority", []string{"board", "ls", "--priority", "P9"}},
		{"next invalid swimlane", []string{"board", "next", "--swimlane", "nope"}},
		{"missing flag value", []string{"board", "add", "--title"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			deps, _, stderr := testDeps(newMockHC(), env, nil)
			rc := Run(context.Background(), tc.args, deps)
			if rc != 2 {
				t.Fatalf("%v rc=%d, want 2 (stderr=%q)", tc.args, rc, stderr.String())
			}
		})
	}
}

func TestCmdBoard_RuntimeErrorExit1(t *testing.T) {
	t.Parallel()
	// Point state dir to a regular file so MkdirAll fails with an I/O error.
	blockerFile := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(blockerFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	deps, _, stderr := testDeps(newMockHC(), map[string]string{"XDG_STATE_HOME": blockerFile}, nil)
	rc := Run(context.Background(), []string{"board", "ls"}, deps)
	if rc != 1 {
		t.Fatalf("board ls with file state dir rc=%d, want 1 (stderr=%q)", rc, stderr.String())
	}
}

func TestCmdBoard_Compact(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	env := map[string]string{"XDG_STATE_HOME": stateDir}

	// Default 30d window on an empty board returns 0 removed and schema_version.
	deps, stdout, stderr := testDeps(newMockHC(), env, nil)
	rc := Run(context.Background(), []string{"board", "compact", "--json"}, deps)
	if rc != 0 {
		t.Fatalf("compact default rc=%d, want 0 (stderr=%q)", rc, stderr.String())
	}
	var resp boardCompactJSON
	if err := json.Unmarshal(stdout.Bytes(), &resp); err != nil {
		t.Fatalf("decode compact json: %v (raw=%q)", err, stdout.String())
	}
	if resp.SchemaVersion != board.SchemaVersion || resp.KeepDone != "30d" || resp.Removed != 0 {
		t.Fatalf("unexpected default compact resp: %+v", resp)
	}

	// Invalid and negative durations exit 2.
	for _, args := range [][]string{
		{"board", "compact", "--keep-done", "nope"},
		{"board", "compact", "--keep-done", "-1h"},
		{"board", "compact", "--keep-done", "-5d"},
		{"board", "compact", "--keep-done"},
		{"board", "compact", "--bogus"},
	} {
		deps, _, stderr := testDeps(newMockHC(), env, nil)
		if rc := Run(context.Background(), args, deps); rc != 2 {
			t.Fatalf("%v rc=%d, want 2 (stderr=%q)", args, rc, stderr.String())
		}
	}

	// Text output with explicit Go duration succeeds with rc 0.
	deps, stdout, stderr = testDeps(newMockHC(), env, nil)
	rc = Run(context.Background(), []string{"board", "compact", "--keep-done", "720h"}, deps)
	if rc != 0 || !strings.Contains(stdout.String(), "compacted 0 event(s)") {
		t.Fatalf("compact text rc=%d stdout=%q stderr=%q", rc, stdout.String(), stderr.String())
	}

	// Seed a card, move it to done, and compact with 0s to verify removal count.
	deps, _, stderr = testDeps(newMockHC(), env, nil)
	if rc := Run(context.Background(), []string{
		"board", "add", "--id", "b-0001", "--title", "Done card", "--swimlane", board.SwimlaneBoardPlanning, "--impact", "3",
	}, deps); rc != 0 {
		t.Fatalf("seed add rc=%d stderr=%q", rc, stderr.String())
	}
	deps, _, stderr = testDeps(newMockHC(), env, nil)
	if rc := Run(context.Background(), []string{"board", "move", "b-0001", board.ColumnDone}, deps); rc != 0 {
		t.Fatalf("seed move rc=%d stderr=%q", rc, stderr.String())
	}
	deps, stdout, stderr = testDeps(newMockHC(), env, nil)
	rc = Run(context.Background(), []string{"board", "compact", "--keep-done", "0s", "--json"}, deps)
	if rc != 0 {
		t.Fatalf("compact 0s rc=%d, want 0 (stderr=%q)", rc, stderr.String())
	}
	resp = boardCompactJSON{}
	if err := json.Unmarshal(stdout.Bytes(), &resp); err != nil {
		t.Fatalf("decode compact 0s json: %v (raw=%q)", err, stdout.String())
	}
	if resp.SchemaVersion != board.SchemaVersion || resp.KeepDone != "0s" || resp.Removed != 2 {
		t.Fatalf("unexpected compact 0s resp: %+v", resp)
	}
}

func TestCmdBoard_HelpAndTextOutputs(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	env := map[string]string{"XDG_STATE_HOME": stateDir}

	deps, stdout, stderr := testDeps(newMockHC(), env, nil)
	if rc := Run(context.Background(), []string{"board", "--help"}, deps); rc != 0 || !strings.Contains(stdout.String(), "seed-hint") {
		t.Fatalf("board --help rc=%d stdout=%q stderr=%q", rc, stdout.String(), stderr.String())
	}

	deps, stdout, stderr = testDeps(newMockHC(), env, nil)
	if rc := Run(context.Background(), []string{"board", "add", "--help"}, deps); rc != 0 {
		t.Fatalf("board add --help rc=%d stdout=%q stderr=%q", rc, stdout.String(), stderr.String())
	}
	helpText := stdout.String()
	for _, want := range []string{"required", "--swimlane", "--impact 1..5"} {
		if !strings.Contains(helpText, want) {
			t.Fatalf("board add --help missing %q:\n%s", want, helpText)
		}
	}
	if !strings.Contains(helpText, "requires --swimlane and --impact 1..5") {
		t.Fatalf("board add --help should explicitly state --swimlane and --impact 1..5 are required:\n%s", helpText)
	}

	deps, stdout, stderr = testDeps(newMockHC(), env, nil)
	if rc := Run(context.Background(), []string{"board", "ls"}, deps); rc != 0 || !strings.Contains(stdout.String(), "no cards") {
		t.Fatalf("empty ls rc=%d stdout=%q stderr=%q", rc, stdout.String(), stderr.String())
	}

	deps, stdout, stderr = testDeps(newMockHC(), env, nil)
	if rc := Run(context.Background(), []string{"board", "next"}, deps); rc != 0 || !strings.Contains(stdout.String(), "no ready unblocked cards") {
		t.Fatalf("empty next rc=%d stdout=%q stderr=%q", rc, stdout.String(), stderr.String())
	}
}
