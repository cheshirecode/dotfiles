package cli

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/cheshirecode/fleet/internal/hc"
)

// labelMockHC wraps mockHC to intercept `hc label` calls without modifying cli_test.go.
type labelMockHC struct {
	*mockHC
	labelCalls [][]string
}

func newLabelMockHC() *labelMockHC {
	return &labelMockHC{mockHC: newMockHC()}
}

func (m *labelMockHC) Run(ctx context.Context, dir string, args ...string) ([]byte, []byte, int, error) {
	return m.RunWithInput(ctx, dir, nil, args...)
}

func (m *labelMockHC) RunWithInput(ctx context.Context, dir string, stdin []byte, args ...string) ([]byte, []byte, int, error) {
	if len(args) > 0 && args[0] == "label" {
		m.mu.Lock()
		m.labelCalls = append(m.labelCalls, append([]string{}, args...))
		m.mu.Unlock()
		return []byte(`{}`), nil, 0, nil
	}
	return m.mockHC.RunWithInput(ctx, dir, stdin, args...)
}

func TestCmdWorkMove_Help(t *testing.T) {
	t.Parallel()

	for _, args := range [][]string{
		{"work", "-h"},
		{"work", "--help"},
		{"work", "move", "-h"},
		{"work", "move", "--help"},
	} {
		t.Run(strings.Join(args, "_"), func(t *testing.T) {
			mock := newLabelMockHC()
			deps, stdout, stderr := testDeps(mock.mockHC, map[string]string{}, map[string]bool{"hc": true})
			deps.Client = hc.New(mock)
			rc := Run(context.Background(), args, deps)
			if rc != 0 {
				t.Fatalf("%v rc = %d, want 0 (stderr=%q)", args, rc, stderr.String())
			}
			if !strings.HasPrefix(stdout.String(), "usage: fleet work move ") {
				t.Fatalf("%v stdout = %q, want usage line", args, stdout.String())
			}
		})
	}
}

func TestCmdWorkMove_Success(t *testing.T) {
	t.Parallel()

	mock := newLabelMockHC()
	workerJSON := `{"address":"t20","name":"fl1-coder-1","state":"live","labels":{"fleet":"1","fleet.lineage":"lin-w1","fleet.parent_lineage":"lin-orch-1","fleet.scope":"a"}}`
	mock.lsJSON = `{"terminals":[` + workerJSON + `]}`
	mock.getByID["t20"] = workerJSON
	mock.getByID["fl1-coder-1"] = workerJSON

	deps, stdout, stderr := testDeps(mock.mockHC, map[string]string{}, map[string]bool{"hc": true})
	deps.Client = hc.New(mock)

	rc := Run(context.Background(), []string{"work", "move", "fl1-coder-1", "--to", "lin-orch-2", "--json"}, deps)
	if rc != 0 {
		t.Fatalf("work move rc = %d, want 0 (stderr=%q)", rc, stderr.String())
	}

	var rec workMoveRecord
	if err := json.Unmarshal(stdout.Bytes(), &rec); err != nil {
		t.Fatalf("unmarshal JSON: %v (stdout=%q)", err, stdout.String())
	}
	if rec.Address != "t20" || rec.Name != "fl1-coder-1" || rec.Lineage != "lin-w1" || rec.OldParent != "lin-orch-1" || rec.NewParent != "lin-orch-2" || rec.Scope != "a" || rec.Status != "moved" || rec.DryRun {
		t.Fatalf("unexpected record: %+v", rec)
	}
	if len(mock.labelCalls) != 1 {
		t.Fatalf("labelCalls len = %d, want 1 (%v)", len(mock.labelCalls), mock.labelCalls)
	}
	want := []string{"label", "t20", "fleet.parent_lineage=lin-orch-2"}
	if strings.Join(mock.labelCalls[0], " ") != strings.Join(want, " ") {
		t.Fatalf("label call = %v, want %v", mock.labelCalls[0], want)
	}
}

func TestCmdWorkMove_DryRun(t *testing.T) {
	t.Parallel()

	mock := newLabelMockHC()
	workerJSON := `{"address":"t21","name":"fl1-coder-2","state":"live","labels":{"fleet":"1","fleet.lineage":"lin-w2","fleet.parent_lineage":"lin-orch-1"}}`
	mock.lsJSON = `{"terminals":[` + workerJSON + `]}`
	mock.getByID["t21"] = workerJSON

	deps, stdout, stderr := testDeps(mock.mockHC, map[string]string{}, map[string]bool{"hc": true})
	deps.Client = hc.New(mock)

	rc := Run(context.Background(), []string{"work", "move", "t21", "--to", "lin-orch-2", "--dry-run"}, deps)
	if rc != 0 {
		t.Fatalf("work move --dry-run rc = %d, want 0 (stderr=%q)", rc, stderr.String())
	}
	if !strings.Contains(stdout.String(), "[dry-run] would move fl1-coder-2 (t21)") {
		t.Fatalf("stdout = %q, want dry-run message", stdout.String())
	}
	if !strings.Contains(stdout.String(), "lin-orch-1 -> lin-orch-2") {
		t.Fatalf("stdout = %q, want parent transition", stdout.String())
	}
	if len(mock.labelCalls) != 0 {
		t.Fatalf("dry-run mutated labels: %v", mock.labelCalls)
	}
}

func TestCmdWorkMove_RefusesLiveChildren(t *testing.T) {
	t.Parallel()

	mock := newLabelMockHC()
	parentJSON := `{"address":"t30","name":"fl1-orchestrator-1","state":"live","labels":{"fleet":"1","fleet.lineage":"lin-p1","fleet.parent_lineage":"lin-root"}}`
	childJSON := `{"address":"t31","name":"fl2-coder-1","state":"live","labels":{"fleet":"1","fleet.lineage":"lin-c1","fleet.parent_lineage":"lin-p1"}}`
	mock.lsJSON = `{"terminals":[` + parentJSON + `,` + childJSON + `]}`
	mock.getByID["t30"] = parentJSON
	mock.getByID["t31"] = childJSON

	deps, _, stderr := testDeps(mock.mockHC, map[string]string{}, map[string]bool{"hc": true})
	deps.Client = hc.New(mock)

	rc := Run(context.Background(), []string{"work", "move", "t30", "--to", "lin-root-2"}, deps)
	if rc != 3 {
		t.Fatalf("work move with child rc = %d, want 3 (stderr=%q)", rc, stderr.String())
	}
	if !strings.Contains(stderr.String(), "live child(ren)") {
		t.Fatalf("stderr = %q, want live child(ren) refusal", stderr.String())
	}
	if len(mock.labelCalls) != 0 {
		t.Fatalf("refused move mutated labels: %v", mock.labelCalls)
	}
}

func TestCmdWorkMove_RefusesNonFleetAndFinished(t *testing.T) {
	t.Parallel()

	t.Run("non-fleet", func(t *testing.T) {
		mock := newLabelMockHC()
		termJSON := `{"address":"t40","name":"shell-1","state":"live","labels":{}}`
		mock.lsJSON = `{"terminals":[` + termJSON + `]}`
		mock.getByID["t40"] = termJSON

		deps, _, stderr := testDeps(mock.mockHC, map[string]string{}, map[string]bool{"hc": true})
		deps.Client = hc.New(mock)

		rc := Run(context.Background(), []string{"work", "move", "t40", "--to", "lin-orch-2"}, deps)
		if rc != 3 {
			t.Fatalf("non-fleet rc = %d, want 3 (stderr=%q)", rc, stderr.String())
		}
		if !strings.Contains(stderr.String(), "not a fleet worker") {
			t.Fatalf("stderr = %q, want non-fleet refusal", stderr.String())
		}
		if len(mock.labelCalls) != 0 {
			t.Fatalf("non-fleet move mutated labels: %v", mock.labelCalls)
		}
	})

	t.Run("finished", func(t *testing.T) {
		mock := newLabelMockHC()
		termJSON := `{"address":"t41","name":"fl1-coder-9","state":"closed","labels":{"fleet":"1","fleet.lineage":"lin-done"}}`
		mock.lsJSON = `{"terminals":[]}`
		mock.getByID["t41"] = termJSON

		deps, _, stderr := testDeps(mock.mockHC, map[string]string{}, map[string]bool{"hc": true})
		deps.Client = hc.New(mock)

		rc := Run(context.Background(), []string{"work", "move", "t41", "--to", "lin-orch-2"}, deps)
		if rc != 3 {
			t.Fatalf("finished rc = %d, want 3 (stderr=%q)", rc, stderr.String())
		}
		if !strings.Contains(stderr.String(), "not live") {
			t.Fatalf("stderr = %q, want not live refusal", stderr.String())
		}
		if len(mock.labelCalls) != 0 {
			t.Fatalf("finished move mutated labels: %v", mock.labelCalls)
		}
	})
}
