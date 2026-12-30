package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cheshirecode/fleet/internal/station"
)

func TestCmdCycle_RefusesStormLatchedLineage(t *testing.T) {
	t.Parallel()

	stateHome := t.TempDir()
	stormPath := filepath.Join(stateHome, "herdr-fleet", "storm.json")
	cfgPath := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(cfgPath, []byte("DEFAULT_HARNESS=opencode\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	g := station.NewStormGuard(station.StormGuardOptions{StatePath: stormPath})
	for i := 0; i < station.DefaultStormLimit; i++ {
		g.Record("lin-storm", now)
	}
	if !g.Stopped("lin-storm") {
		t.Fatal("expected lin-storm latched stopped")
	}

	cwd := t.TempDir()
	termJSON := `{"address":"t100","name":"fl1-coder-1","template":"fleet-coder","state":"live","status":"idle","cwd":"` + cwd + `","labels":{"fleet.lane":"fleet-coder","fleet.lineage":"lin-storm","fleet.gen":"1","fleet.harness":"opencode","fleet.lifecycle":"independent"}}`
	mock := newMockHC()
	mock.getByID["fl1-coder-1"] = termJSON
	mock.getByID["t100"] = termJSON
	mock.lsJSON = `{"terminals":[` + termJSON + `]}`

	env := map[string]string{
		"HERDR_FLEET_CONFIG": cfgPath,
		"XDG_STATE_HOME":     stateHome,
	}

	t.Run("plain cycle refuses with exit 3", func(t *testing.T) {
		deps, _, stderr := testDeps(mock, env, map[string]bool{"hc": true})
		rc := Run(context.Background(), []string{"cycle", "fl1-coder-1"}, deps)
		if rc != 3 {
			t.Fatalf("cycle rc = %d, want 3 (stderr=%q)", rc, stderr.String())
		}
		if !strings.Contains(stderr.String(), "storm-stopped") {
			t.Fatalf("stderr = %q, want storm-stopped refusal", stderr.String())
		}
		if !strings.Contains(stderr.String(), "fleet cycle --clear lin-storm") {
			t.Fatalf("stderr = %q, want clear command hint", stderr.String())
		}
	})

	t.Run("--force bypasses storm latch", func(t *testing.T) {
		deps, _, stderr := testDeps(mock, env, map[string]bool{"hc": true})
		_ = Run(context.Background(), []string{"cycle", "fl1-coder-1", "--force", "--dry-run"}, deps)
		if strings.Contains(stderr.String(), "storm-stopped") {
			t.Fatalf("--force must bypass storm latch, got stderr=%q", stderr.String())
		}
	})

	t.Run("--clear waives latch so cycle is no longer storm-refused", func(t *testing.T) {
		deps, _, stderr := testDeps(mock, env, map[string]bool{"hc": true})
		if rc := Run(context.Background(), []string{"cycle", "--clear", "lin-storm"}, deps); rc != 0 {
			t.Fatalf("cycle --clear rc = %d, stderr=%q", rc, stderr.String())
		}
		deps, _, stderr = testDeps(mock, env, map[string]bool{"hc": true})
		_ = Run(context.Background(), []string{"cycle", "fl1-coder-1"}, deps)
		if strings.Contains(stderr.String(), "storm-stopped") {
			t.Fatalf("after --clear, cycle must not be refused for storm-stopped, got stderr=%q", stderr.String())
		}
	})
}
