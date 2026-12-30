package cli

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cheshirecode/fleet/internal/quota"
)

// TestDoctor_QuotaRow pins the A doctor `quota:` row: it reuses the same
// ProbeGeminiQuota the station CheckQuota loop consumes (diagnostic-from-
// wrong-vantage: same probe, consumer's vantage) and reports the four-state
// verdict. Absent never reads as ok and never fails doctor by itself; broken
// and unknown fail doctor so a silently-broken probe surfaces. The runner is
// injected via deps.QuotaRunner (thread-safe; no mutable global) so doctor
// never shells out to the real agy from a test.
func TestDoctor_QuotaRow(t *testing.T) {
	t.Parallel()

	doctorEnv := func() map[string]string {
		return map[string]string{
			"HOME":               t.TempDir(),
			"HERDR_FLEET_CONFIG": filepath.Join(t.TempDir(), "empty.cfg"),
			"XDG_STATE_HOME":     t.TempDir(),
			"HERDR_OPENCODE_LOG": filepath.Join(t.TempDir(), "no-opencode.log"),
		}
	}

	quotaDeps := func(runner quota.Runner) (Deps, *strings.Builder) {
		mock := newMockHC()
		var out strings.Builder
		deps, _, _ := testDeps(mock, doctorEnv(), map[string]bool{"hc": true, "claude": true})
		deps.Stdout = &out
		deps.QuotaRunner = runner
		return deps, &out
	}

	t.Run("ok state reports gemini min percent", func(t *testing.T) {
		payload := `{"status":"SUCCESS","command":{"name":"usage","data":{"description":"d","groups":[{"name":"Gemini Models","description":"d","buckets":[{"id":"gemini-weekly","name":"Weekly","description":"d","window":"weekly","remaining_fraction":0.42,"reset_time":"2026-12-30T09:16:04Z"}]}]}}}`
		deps, out := quotaDeps(func(ctx context.Context) ([]byte, []byte, int, error) {
			return []byte(payload), nil, 0, nil
		})
		if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 0 {
			t.Fatalf("doctor rc=%d, want 0 on ok quota (out=%s)", rc, out.String())
		}
		if !strings.Contains(out.String(), "; quota: ok (gemini min 42%)") {
			t.Fatalf("expected quota: ok (gemini min 42%%), got %s", out.String())
		}
	})

	t.Run("absent does not fail doctor", func(t *testing.T) {
		deps, out := quotaDeps(func(ctx context.Context) ([]byte, []byte, int, error) {
			return nil, nil, -1, errAgyMissing
		})
		if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 0 {
			t.Fatalf("doctor rc=%d, want 0 on absent quota (out=%s)", rc, out.String())
		}
		if !strings.Contains(out.String(), "; quota: absent") {
			t.Fatalf("expected quota: absent, got %s", out.String())
		}
	})

	t.Run("broken fails doctor", func(t *testing.T) {
		deps, out := quotaDeps(func(ctx context.Context) ([]byte, []byte, int, error) {
			return []byte("not json"), nil, 1, nil
		})
		if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 1 {
			t.Fatalf("doctor rc=%d, want 1 on broken quota (out=%s)", rc, out.String())
		}
		if !strings.Contains(out.String(), "quota: broken") {
			t.Fatalf("expected quota: broken, got %s", out.String())
		}
	})

	t.Run("unknown fails doctor", func(t *testing.T) {
		deps, out := quotaDeps(func(ctx context.Context) ([]byte, []byte, int, error) {
			return []byte(`{"status":"SUCCESS","command":{"name":"usage","data":{"description":"d","groups":[]}}}`), nil, 0, nil
		})
		if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 1 {
			t.Fatalf("doctor rc=%d, want 1 on unknown quota (out=%s)", rc, out.String())
		}
		if !strings.Contains(out.String(), "quota: unknown") {
			t.Fatalf("expected quota: unknown, got %s", out.String())
		}
	})

	t.Run("budget-mode surfaces off, shadow, and enforce", func(t *testing.T) {
		cases := []struct {
			raw  string
			want string
		}{
			{raw: "", want: "; budget-mode: off"},
			{raw: "0", want: "; budget-mode: off"},
			{raw: "shadow", want: "; budget-mode: shadow"},
			{raw: "1", want: "; budget-mode: enforce"},
		}
		for _, tc := range cases {
			tc := tc
			t.Run(tc.raw, func(t *testing.T) {
				mock := newMockHC()
				var out strings.Builder
				env := doctorEnv()
				env["BUDGET_AWARE_HEURISTIC"] = tc.raw
				deps, _, _ := testDeps(mock, env, map[string]bool{"hc": true, "claude": true})
				deps.Stdout = &out
				deps.QuotaRunner = func(ctx context.Context) ([]byte, []byte, int, error) {
					return nil, nil, -1, errAgyMissing
				}
				if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 0 {
					t.Fatalf("doctor rc=%d, want 0 (out=%s)", rc, out.String())
				}
				if !strings.Contains(out.String(), tc.want) {
					t.Fatalf("BUDGET_AWARE_HEURISTIC=%q: expected %q in output, got %s", tc.raw, tc.want, out.String())
				}
			})
		}
	})
}

var errAgyMissing = errors.New("agy: executable file not found in $PATH")
