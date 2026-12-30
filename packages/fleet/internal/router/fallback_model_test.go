package router

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/cheshirecode/fleet/internal/config"
)

func TestResolve_Level6FallbackDoesNotLeakAgyModel(t *testing.T) {
	t.Parallel()

	if !slices.Equal(DefaultHarnessOrder, config.DefaultHarnessOrder) {
		t.Fatalf("DefaultHarnessOrder = %v, want %v (config.DefaultHarnessOrder)", DefaultHarnessOrder, config.DefaultHarnessOrder)
	}

	cases := []struct {
		name      string
		order     string
		available string
		wantModel string
	}{
		{
			name:      "claude fallback clears agy model",
			order:     "claude codex gemini",
			available: "claude",
			wantModel: "",
		},
		{
			name:      "codex fallback clears agy model",
			order:     "codex claude gemini",
			available: "codex",
			wantModel: "",
		},
		{
			name:      "gemini fallback clears agy model",
			order:     "gemini claude codex",
			available: "gemini",
			wantModel: "",
		},
		{
			name:      "opencode fallback resolves opencode lane model",
			order:     "opencode claude codex",
			available: "opencode",
			wantModel: OpenCodeModelForLane("orchestrator", ""),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := Env{
				Config: &config.Config{},
				Getenv: func(k string) string {
					if k == "HERDR_HARNESS_ORDER" {
						return tc.order
					}
					return ""
				},
				LookPath: func(file string) (string, error) {
					if file == tc.available {
						return "/usr/bin/" + file, nil
					}
					return "", errors.New("not found")
				},
			}
			res, err := Resolve(context.Background(), Request{Lane: "orchestrator"}, env)
			if err != nil {
				t.Fatalf("Resolve: %v", err)
			}
			if res.Source != SourceFallback {
				t.Fatalf("source = %q, want %q", res.Source, SourceFallback)
			}
			if res.Harness != tc.available {
				t.Fatalf("harness = %q, want %q", res.Harness, tc.available)
			}
			if strings.Contains(res.Model, "Gemini") {
				t.Fatalf("leaked Gemini model %q onto fallback harness %q", res.Model, res.Harness)
			}
			if res.Model != tc.wantModel {
				t.Fatalf("model = %q, want %q", res.Model, tc.wantModel)
			}
		})
	}
}
