// TestMain state-leak guard for package cli (t106 cycle-2 report §6).
//
// Incident: fleet test runs wrote fleet state into the repo tree at
// packages/fleet/internal/cli/.local/state/herdr-fleet (lineage lin-w.json,
// .lock files, mail locks, last write 06:21Z 2026-12-30). The mechanism: a
// test's env map carried neither XDG_STATE_HOME nor HOME, so
// config.StateDir(getenv) returned the RELATIVE path
// ".local/state/herdr-fleet" and the test resolved it against the `go test`
// process cwd — the package directory. The offender was
// TestCycle_CarriesRouterModelForOc (cli_tiers2_test.go), isolated by running
// it alone on a pristine tree; the full-suite leak is exactly its lin-w
// evidence.
//
// This guard is a snapshot-diff over the package directory's .local tree,
// taken before and after m.Run():
//   - absent before + present after, or any file added/removed/changed during
//     the run -> FAIL naming the entries (the leak is loud, not silent).
//   - present before and unchanged -> a stale-evidence warning without a
//     failure: the primary checkout deliberately keeps its untracked .local/
//     evidence until the parent cleans it, and a guard that fails there gets
//     deleted instead of fixing anything (absent-state lesson).
//
// The check runs from the consumer's vantage: cwd during `go test` for this
// package IS the directory the leak lands in.
package cli

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"testing"
)

// leakDir is the relative path a relative state-dir resolution creates under
// the package directory.
const leakDir = ".local"

type leakEntry struct {
	size    int64
	modNano int64
}

// snapshotLocalTree maps every file under ./<leakDir> (cwd) to its size and
// mtime. A missing dir yields a nil map and ok=false.
func snapshotLocalTree() (map[string]leakEntry, bool) {
	if _, err := os.Stat(leakDir); err != nil {
		return nil, false
	}
	snap := map[string]leakEntry{}
	walkErr := filepath.WalkDir(leakDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		snap[path] = leakEntry{size: info.Size(), modNano: info.ModTime().UnixNano()}
		return nil
	})
	if walkErr != nil {
		// Unreadable evidence: report it as a diff rather than guessing.
		snap["<unreadable>"] = leakEntry{}
	}
	return snap, true
}

// diffLocalTree reports entries written, removed, or modified during the test
// run, relative to the before snapshot.
func diffLocalTree(before map[string]leakEntry) []string {
	after, existed := snapshotLocalTree()
	if !existed {
		if len(before) == 0 {
			return nil
		}
		paths := make([]string, 0, len(before))
		for p := range before {
			paths = append(paths, p)
		}
		sort.Strings(paths)
		return paths
	}
	var changed []string
	for p, b := range before {
		a, ok := after[p]
		if !ok || a != b {
			changed = append(changed, "changed/removed: "+p)
		}
	}
	for p := range after {
		if _, ok := before[p]; !ok {
			changed = append(changed, "written: "+p)
		}
	}
	sort.Strings(changed)
	return changed
}

func TestMain(m *testing.M) {
	before, existed := snapshotLocalTree()
	code := m.Run()
	if leaked := diffLocalTree(before); len(leaked) > 0 {
		fmt.Fprintf(os.Stderr, "FAIL: fleet state leaked into the repo tree during `go test`: %s/\n", leakDir)
		for _, p := range leaked {
			fmt.Fprintf(os.Stderr, "  %s\n", p)
		}
		fmt.Fprintf(os.Stderr, "  a test env map is missing XDG_STATE_HOME/HOME, so config.StateDir resolved a RELATIVE .local/state/herdr-fleet under the package directory\n")
		if code == 0 {
			code = 1
		}
	} else if existed {
		fmt.Fprintf(os.Stderr, "note: stale pre-existing %s/ evidence present; unchanged by this run (delete it once reviewed)\n", leakDir)
	}
	os.Exit(code)
}
