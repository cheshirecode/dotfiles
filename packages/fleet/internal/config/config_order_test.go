package config

import (
	"path/filepath"
	"slices"
	"testing"
)

// TestDefaultHarnessOrder_Canonical pins config.DefaultHarnessOrder to the
// canonical ADR-0023/ADR-0025 order so cli.go, agent.go, and router.go never
// diverge into a split-brain fallback order.
func TestDefaultHarnessOrder_Canonical(t *testing.T) {
	t.Parallel()

	want := []string{"opencode", "agy", "claude", "codex", "gemini"}
	if !slices.Equal(DefaultHarnessOrder, want) {
		t.Fatalf("DefaultHarnessOrder = %v, want %v", DefaultHarnessOrder, want)
	}

	seen := make(map[string]bool, len(DefaultHarnessOrder))
	for _, h := range DefaultHarnessOrder {
		if h == "" {
			t.Fatalf("DefaultHarnessOrder contains empty entry: %v", DefaultHarnessOrder)
		}
		if seen[h] {
			t.Fatalf("DefaultHarnessOrder contains duplicate entry %q: %v", h, DefaultHarnessOrder)
		}
		seen[h] = true
	}
}

// TestDefaultHarnessOrder_MatchesConfigExample verifies that config.example
// carries the exact same HARNESS_ORDER as config.DefaultHarnessOrder.
func TestDefaultHarnessOrder_MatchesConfigExample(t *testing.T) {
	t.Parallel()

	examplePath := filepath.Join("..", "..", "config.example")
	cfg, err := Load(examplePath)
	if err != nil {
		t.Fatalf("Load(%s): %v", examplePath, err)
	}
	got := cfg.HarnessOrder()
	if len(got) == 0 {
		t.Fatalf("%s missing HARNESS_ORDER entry", examplePath)
	}
	if !slices.Equal(got, DefaultHarnessOrder) {
		t.Fatalf("config.example HARNESS_ORDER = %v, want %v (config.DefaultHarnessOrder)", got, DefaultHarnessOrder)
	}
}
