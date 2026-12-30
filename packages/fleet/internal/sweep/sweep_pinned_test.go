package sweep

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSweep_SparesPinnedOngoingLineages(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	oldTime := now.Add(-45 * 24 * time.Hour)

	for _, name := range []string{"orchestrator.md", "personal-tasks.md", "worklog-orchestrator.md", "old-scratch.md"} {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("# Note\n\nStill here.\n"), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
		if err := os.Chtimes(p, oldTime, oldTime); err != nil {
			t.Fatalf("chtimes %s: %v", name, err)
		}
	}

	rep, err := Run(Options{
		DryRun:    true,
		BridgeDir: dir,
		Now:       func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	byLineage := map[string]NoteFinding{}
	for _, n := range rep.Notes {
		byLineage[n.Lineage] = n
	}

	for _, pinned := range []string{"orchestrator", "personal-tasks", "worklog-orchestrator"} {
		f, ok := byLineage[pinned]
		if !ok {
			t.Fatalf("missing finding for %s", pinned)
		}
		if f.StaleCandidate {
			t.Fatalf("pinned lineage %s was falsely flagged stale_candidate", pinned)
		}
	}

	if !byLineage["old-scratch"].StaleCandidate {
		t.Fatalf("expected non-pinned old-scratch to be flagged stale_candidate")
	}
}
