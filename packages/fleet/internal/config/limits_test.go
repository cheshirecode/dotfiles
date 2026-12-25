package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLimitsAndBudgetsPaths(t *testing.T) {
	t.Parallel()
	env := func(k string) string {
		switch k {
		case "XDG_CONFIG_HOME":
			return "/cfg"
		default:
			return ""
		}
	}
	if got := LimitsFile(env); got != "/cfg/herdr-fleet/limits.toml" {
		t.Errorf("LimitsFile = %q", got)
	}
	if got := BudgetsFile(env); got != "/cfg/herdr-fleet/budgets.toml" {
		t.Errorf("BudgetsFile = %q", got)
	}
	envOverride := func(k string) string {
		switch k {
		case "HERDR_FLEET_LIMITS":
			return "/custom/limits.toml"
		case "HERDR_FLEET_BUDGETS":
			return "/custom/budgets.toml"
		default:
			return ""
		}
	}
	if got := LimitsFile(envOverride); got != "/custom/limits.toml" {
		t.Errorf("LimitsFile override = %q", got)
	}
	if got := BudgetsFile(envOverride); got != "/custom/budgets.toml" {
		t.Errorf("BudgetsFile override = %q", got)
	}
}

func TestNormalizeScope(t *testing.T) {
	t.Parallel()
	valid := []struct{ in, want string }{
		{"", ""},
		{"   ", ""},
		{"///", ""},
		{"/a/b/", "a/b"},
		{"  team-1/sub_2/v1.0  ", "team-1/sub_2/v1.0"},
	}
	for _, tc := range valid {
		got, err := NormalizeScope(tc.in)
		if err != nil {
			t.Errorf("NormalizeScope(%q) unexpected err: %v", tc.in, err)
		}
		if got != tc.want {
			t.Errorf("NormalizeScope(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	invalid := []string{
		".",
		"..",
		"a/../b",
		"a/./b",
		"a//b",
		"a b",
		"a\tb",
		"a\nb",
		"a\x00b",
		"a:b",
		"a\\b",
	}
	for _, in := range invalid {
		if got, err := NormalizeScope(in); err == nil {
			t.Errorf("NormalizeScope(%q) = %q, want error", in, got)
		}
	}
}

func TestLoadLimits_MissingAndTolerant(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	// Missing file returns empty struct, nil warnings, nil error.
	lim, warn, err := LoadLimits(filepath.Join(dir, "missing.toml"))
	if err != nil || warn != nil || lim.Depth != nil || lim.MemoryMB != nil || lim.Money != nil || lim.Children != nil || lim.LocalTabs != nil {
		t.Fatalf("missing limits = (%+v, %v, %v)", lim, warn, err)
	}

	content := strings.Join([]string{
		"# person-owned limits",
		"",
		"depth = 0 # explicit zero cap",
		"memory = 4096",
		"money = 12.50",
		"children = 3",
		"local_tabs = 0",
		"future_key = 999",
		"bad line without equals",
		"depth = -1",
		"money = -0.5",
		"children = nope",
	}, "\n")
	path := filepath.Join(dir, "limits.toml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	lim, warn, err = LoadLimits(path)
	if err != nil {
		t.Fatalf("LoadLimits unexpected err: %v", err)
	}
	// Valid caps preserved and NOT zeroed/reset by unknown or bad lines.
	if lim.Depth == nil || *lim.Depth != 0 {
		t.Errorf("Depth = %v, want 0", lim.Depth)
	}
	if lim.MemoryMB == nil || *lim.MemoryMB != 4096 {
		t.Errorf("MemoryMB = %v, want 4096", lim.MemoryMB)
	}
	if lim.Money == nil || *lim.Money != 12.5 {
		t.Errorf("Money = %v, want 12.5", lim.Money)
	}
	if lim.Children == nil || *lim.Children != 3 {
		t.Errorf("Children = %v, want 3", lim.Children)
	}
	if lim.LocalTabs == nil || *lim.LocalTabs != 0 {
		t.Errorf("LocalTabs = %v, want 0", lim.LocalTabs)
	}
	if len(warn) != 5 {
		t.Fatalf("got %d warnings %v, want 5", len(warn), warn)
	}
	for _, w := range warn {
		if !strings.Contains(w, "limits.toml:") {
			t.Errorf("warning %q missing basename:line", w)
		}
	}
}

func TestLoadBudgets_MissingAndTolerant(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	bud, warn, err := LoadBudgets(filepath.Join(dir, "missing.toml"))
	if err != nil || warn != nil || bud.TotalLocalTabs != nil || len(bud.Scopes) != 0 {
		t.Fatalf("missing budgets = (%+v, %v, %v)", bud, warn, err)
	}

	content := strings.Join([]string{
		"# budgets",
		"total_local_tabs = 6 # inline comment",
		`"scope:team/a" = 2`,
		"scope:team/b = 0",
		"unknown_setting = 1",
		"bad_line",
		"scope:bad/../path = 1",
		`"scope:neg" = -1`,
		"total_local_tabs = abc",
	}, "\n")
	path := filepath.Join(dir, "budgets.toml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	bud, warn, err = LoadBudgets(path)
	if err != nil {
		t.Fatalf("LoadBudgets unexpected err: %v", err)
	}
	if bud.TotalLocalTabs == nil || *bud.TotalLocalTabs != 6 {
		t.Errorf("TotalLocalTabs = %v, want 6", bud.TotalLocalTabs)
	}
	if got, ok := bud.Scopes["team/a"]; !ok || got != 2 {
		t.Errorf("Scopes[team/a] = (%d, %v), want (2, true)", got, ok)
	}
	if got, ok := bud.Scopes["team/b"]; !ok || got != 0 {
		t.Errorf("Scopes[team/b] = (%d, %v), want (0, true)", got, ok)
	}
	if len(bud.Scopes) != 2 {
		t.Errorf("len(Scopes) = %d, want 2 (%v)", len(bud.Scopes), bud.Scopes)
	}
	if len(warn) != 5 {
		t.Fatalf("got %d warnings %v, want 5", len(warn), warn)
	}
	for _, w := range warn {
		if !strings.Contains(w, "budgets.toml:") {
			t.Errorf("warning %q missing basename:line", w)
		}
	}
}
