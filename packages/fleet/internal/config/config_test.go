package config

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestXDGPaths(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		env      map[string]string
		wantCfg  string
		wantFile string
		wantSt   string
		wantTpl  string
	}{
		{
			name:     "defaults under HOME",
			env:      map[string]string{"HOME": "/u"},
			wantCfg:  "/u/.config/herdr-fleet",
			wantFile: "/u/.config/herdr-fleet/config",
			wantSt:   "/u/.local/state/herdr-fleet",
			wantTpl:  "/u/.config/herdr-core/templates",
		},
		{
			name: "honors XDG overrides",
			env: map[string]string{
				"HOME":            "/u",
				"XDG_CONFIG_HOME": "/xc",
				"XDG_STATE_HOME":  "/xs",
			},
			wantCfg:  "/xc/herdr-fleet",
			wantFile: "/xc/herdr-fleet/config",
			wantSt:   "/xs/herdr-fleet",
			wantTpl:  "/xc/herdr-core/templates",
		},
		{
			name: "explicit env vars win",
			env: map[string]string{
				"HOME":               "/u",
				"XDG_CONFIG_HOME":    "/xc",
				"HERDR_FLEET_CONFIG": "/custom/fleet.cfg",
				"HERDR_TEMPLATE_DIR": "/custom/tpl",
			},
			wantCfg:  "/xc/herdr-fleet",
			wantFile: "/custom/fleet.cfg",
			wantSt:   "/u/.local/state/herdr-fleet",
			wantTpl:  "/custom/tpl",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			getenv := func(k string) string { return tc.env[k] }
			if got := ConfigDir(getenv); got != tc.wantCfg {
				t.Errorf("ConfigDir() = %q, want %q", got, tc.wantCfg)
			}
			if got := ConfigFile(getenv); got != tc.wantFile {
				t.Errorf("ConfigFile() = %q, want %q", got, tc.wantFile)
			}
			if got := StateDir(getenv); got != tc.wantSt {
				t.Errorf("StateDir() = %q, want %q", got, tc.wantSt)
			}
			if got := TemplateDir(getenv); got != tc.wantTpl {
				t.Errorf("TemplateDir() = %q, want %q", got, tc.wantTpl)
			}
		})
	}
}

func TestLoad_CRLFCommentsQuotesAndMissing(t *testing.T) {
	t.Parallel()

	missing, err := Load(filepath.Join(t.TempDir(), "absent"))
	if err != nil {
		t.Fatalf("missing config returned error: %v", err)
	}
	if missing.DefaultHarness() != "" {
		t.Fatalf("expected empty default harness, got %q", missing.DefaultHarness())
	}

	path := filepath.Join(t.TempDir(), "config")
	body := "# leading comment\r\n" +
		"DEFAULT_HARNESS = \"claude\" # inline comment\r\n" +
		"DEFAULT_MODEL='model # keep'\r\n" +
		"LANE_REVIEWER_HARNESS=gemini\r\n" +
		"LANE_REVIEWER_MODEL=gemini-2.5-pro\r\n" +
		"HARNESS_ORDER=gemini claude codex\r\n" +
		"MAX_TABS=4\r\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}
	if got := cfg.DefaultHarness(); got != "claude" {
		t.Errorf("DefaultHarness() = %q, want claude", got)
	}
	if got := cfg.DefaultModel(); got != "model # keep" {
		t.Errorf("DefaultModel() = %q, want 'model # keep'", got)
	}
	if got := cfg.LaneHarness("fleet-reviewer"); got != "gemini" {
		t.Errorf("LaneHarness(fleet-reviewer) = %q, want gemini", got)
	}
	if got := cfg.LaneModel("reviewer"); got != "gemini-2.5-pro" {
		t.Errorf("LaneModel(reviewer) = %q, want gemini-2.5-pro", got)
	}
	wantOrder := []string{"gemini", "claude", "codex"}
	if got := cfg.HarnessOrder(); !reflect.DeepEqual(got, wantOrder) {
		t.Errorf("HarnessOrder() = %v, want %v", got, wantOrder)
	}
	if got := cfg.MaxTabs(); got != 4 {
		t.Errorf("MaxTabs() = %d, want 4", got)
	}
	if got := cfg.RespawnTokens(); got != DefaultRespawnTokens {
		t.Errorf("RespawnTokens() = %d, want %d", got, DefaultRespawnTokens)
	}
}

func TestHarnessProfilesAndRespawnTokens(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "config")
	body := "RESPAWN_TOKENS=120000\n" +
		"HARNESS_OPENCODE_SETTLE=5\n" +
		"HARNESS_AGY_SETTLE=14\n" +
		"HARNESS_AGY_ARGS=--mode auto --effort medium\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}
	if got := cfg.RespawnTokens(); got != 120000 {
		t.Errorf("RespawnTokens() = %d, want 120000", got)
	}
	if n, ok := cfg.HarnessSettle("oc"); !ok || n != 5 {
		t.Errorf("HarnessSettle(oc) = (%d, %v), want (5, true)", n, ok)
	}
	if n, ok := cfg.HarnessSettle("agy"); !ok || n != 14 {
		t.Errorf("HarnessSettle(agy) = (%d, %v), want (14, true)", n, ok)
	}
	if _, ok := cfg.HarnessSettle("claude"); ok {
		t.Errorf("expected HarnessSettle(claude) unset")
	}
	wantArgs := []string{"--mode", "auto", "--effort", "medium"}
	if got := cfg.HarnessArgs("agy"); !reflect.DeepEqual(got, wantArgs) {
		t.Errorf("HarnessArgs(agy) = %v, want %v", got, wantArgs)
	}
}

func TestHarnessModel(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "config")
	body := "HARNESS_OPENCODE_MODEL=openrouter/qwen/qwen3.7-flash\n" +
		"HARNESS_AGY_MODEL=gemini-helium-medium\n" +
		"LANE_ORCHESTRATOR_MODEL=gemini-pro-orchestrator-neon\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}

	tests := []struct {
		name    string
		harness string
		want    string
	}{
		{name: "agy harness model", harness: "agy", want: "gemini-helium-medium"},
		{name: "oc alias maps to OPENCODE", harness: "oc", want: "openrouter/qwen/qwen3.7-flash"},
		{name: "opencode canonical", harness: "opencode", want: "openrouter/qwen/qwen3.7-flash"},
		{name: "unset harness returns empty", harness: "claude", want: ""},
		{name: "empty harness returns empty", harness: "", want: ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := cfg.HarnessModel(tc.harness); got != tc.want {
				t.Errorf("HarnessModel(%q) = %q, want %q", tc.harness, got, tc.want)
			}
		})
	}
	if got := cfg.LaneModel("fleet-orchestrator"); got != "gemini-pro-orchestrator-neon" {
		t.Errorf("LaneModel(fleet-orchestrator) = %q, want gemini-pro-orchestrator-neon", got)
	}
}

func TestAutoRespawnAndInterval(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name         string
		body         string
		wantRespawn  bool
		wantInterval time.Duration
	}{
		{
			name:         "defaults when unset",
			body:         "",
			wantRespawn:  true,
			wantInterval: 15 * time.Second,
		},
		{
			name:         "disabled by 0",
			body:         "AUTO_RESPAWN=0\nRESPAWN_CHECK_INTERVAL=30s\n",
			wantRespawn:  false,
			wantInterval: 30 * time.Second,
		},
		{
			name:         "disabled by FALSE",
			body:         "AUTO_RESPAWN=FALSE\nRESPAWN_CHECK_INTERVAL=45\n",
			wantRespawn:  false,
			wantInterval: 45 * time.Second,
		},
		{
			name:         "disabled by Off",
			body:         "AUTO_RESPAWN=Off\nRESPAWN_CHECK_INTERVAL=2m\n",
			wantRespawn:  false,
			wantInterval: 2 * time.Minute,
		},
		{
			name:         "enabled explicitly and invalid interval falls back",
			body:         "AUTO_RESPAWN=true\nRESPAWN_CHECK_INTERVAL=bad\n",
			wantRespawn:  true,
			wantInterval: 15 * time.Second,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "config")
			if err := os.WriteFile(path, []byte(tc.body), 0o600); err != nil {
				t.Fatalf("write config: %v", err)
			}
			cfg, err := Load(path)
			if err != nil {
				t.Fatalf("Load() error: %v", err)
			}
			if got := cfg.AutoRespawn(); got != tc.wantRespawn {
				t.Errorf("AutoRespawn() = %v, want %v", got, tc.wantRespawn)
			}
			if got := cfg.RespawnCheckInterval(); got != tc.wantInterval {
				t.Errorf("RespawnCheckInterval() = %v, want %v", got, tc.wantInterval)
			}
		})
	}
}

func TestHarnessMemoryFiles(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	path := filepath.Join(t.TempDir(), "config")
	body := "HARNESS_MEMORY_FILES= ~/a.md : : /abs/b.md :   \n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}

	want := []string{filepath.Join(home, "a.md"), "/abs/b.md"}
	if got := cfg.HarnessMemoryFiles(); !reflect.DeepEqual(got, want) {
		t.Errorf("HarnessMemoryFiles() = %v, want %v", got, want)
	}

	empty := NewEmpty()
	if got := empty.HarnessMemoryFiles(); len(got) != 0 {
		t.Errorf("empty HarnessMemoryFiles() = %v, want empty", got)
	}
}

func TestIdleCloseGrace(t *testing.T) {
	t.Parallel()
	write := func(t *testing.T, body string) *Config {
		t.Helper()
		p := filepath.Join(t.TempDir(), "cfg")
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(p)
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		return cfg
	}

	if got := NewEmpty().IdleCloseGrace(); got != DefaultIdleCloseGrace {
		t.Errorf("empty IdleCloseGrace() = %s, want %s", got, DefaultIdleCloseGrace)
	}
	tests := []struct {
		name string
		body string
		want time.Duration
	}{
		{"duration-seconds", "IDLE_CLOSE_GRACE=90s\n", 90 * time.Second},
		{"duration-minutes", "IDLE_CLOSE_GRACE=15m\n", 15 * time.Minute},
		{"integer-seconds", "IDLE_CLOSE_GRACE=600\n", 10 * time.Minute},
		{"invalid", "IDLE_CLOSE_GRACE=bogus\n", DefaultIdleCloseGrace},
		{"zero", "IDLE_CLOSE_GRACE=0\n", DefaultIdleCloseGrace},
		{"negative", "IDLE_CLOSE_GRACE=-5m\n", DefaultIdleCloseGrace},
		{"unset", "RESPAWN_TOKENS=1\n", DefaultIdleCloseGrace},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := write(t, tc.body).IdleCloseGrace(); got != tc.want {
				t.Errorf("IdleCloseGrace() = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestRespawnIdleGrace(t *testing.T) {
	t.Parallel()
	write := func(t *testing.T, body string) *Config {
		t.Helper()
		p := filepath.Join(t.TempDir(), "cfg")
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(p)
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		return cfg
	}

	if got := NewEmpty().RespawnIdleGrace(); got != DefaultRespawnIdleGrace {
		t.Errorf("empty RespawnIdleGrace() = %s, want %s", got, DefaultRespawnIdleGrace)
	}
	tests := []struct {
		name string
		body string
		want time.Duration
	}{
		{"duration-seconds", "RESPAWN_IDLE_GRACE=15s\n", 15 * time.Second},
		{"duration-zero", "RESPAWN_IDLE_GRACE=0s\n", 0},
		{"integer-zero", "RESPAWN_IDLE_GRACE=0\n", 0},
		{"integer-seconds", "RESPAWN_IDLE_GRACE=20\n", 20 * time.Second},
		{"invalid", "RESPAWN_IDLE_GRACE=bogus\n", DefaultRespawnIdleGrace},
		{"negative", "RESPAWN_IDLE_GRACE=-5s\n", DefaultRespawnIdleGrace},
		{"unset", "RESPAWN_TOKENS=1\n", DefaultRespawnIdleGrace},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := write(t, tc.body).RespawnIdleGrace(); got != tc.want {
				t.Errorf("RespawnIdleGrace() = %s, want %s", got, tc.want)
			}
		})
	}
}

// TestRespawnSecondaryCaps pins RESPAWN_TURNS and RESPAWN_STEPS as secondary
// OR-caps: unset uses the documented defaults, explicit values win, a literal 0
// disables one cap without disturbing RESPAWN_TOKENS, and invalid values fall
// back to the defaults instead of silently turning a cap off.
func TestRespawnSecondaryCaps(t *testing.T) {
	t.Parallel()
	write := func(t *testing.T, body string) *Config {
		t.Helper()
		p := filepath.Join(t.TempDir(), "cfg")
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(p)
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		return cfg
	}

	if got := NewEmpty().RespawnTurns(); got != DefaultRespawnTurns {
		t.Errorf("empty RespawnTurns() = %d, want %d", got, DefaultRespawnTurns)
	}
	if got := NewEmpty().RespawnSteps(); got != DefaultRespawnSteps {
		t.Errorf("empty RespawnSteps() = %d, want %d", got, DefaultRespawnSteps)
	}

	tests := []struct {
		name      string
		body      string
		wantTurns int
		wantSteps int
	}{
		{"unset-defaults", "RESPAWN_TOKENS=150000\n", DefaultRespawnTurns, DefaultRespawnSteps},
		{"explicit", "RESPAWN_TURNS=30\nRESPAWN_STEPS=55\n", 30, 55},
		{"zero-disables", "RESPAWN_TURNS=0\nRESPAWN_STEPS=0\n", 0, 0},
		{"invalid-falls-back", "RESPAWN_TURNS=bogus\nRESPAWN_STEPS=-3\n", DefaultRespawnTurns, DefaultRespawnSteps},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := write(t, tc.body)
			if got := cfg.RespawnTurns(); got != tc.wantTurns {
				t.Errorf("RespawnTurns() = %d, want %d", got, tc.wantTurns)
			}
			if got := cfg.RespawnSteps(); got != tc.wantSteps {
				t.Errorf("RespawnSteps() = %d, want %d", got, tc.wantSteps)
			}
		})
	}

	// The new keys must never disturb the token ceiling.
	cfg := write(t, "RESPAWN_TOKENS=120000\nRESPAWN_TURNS=30\nRESPAWN_STEPS=0\n")
	if got := cfg.RespawnTokens(); got != 120000 {
		t.Errorf("RespawnTokens() = %d, want 120000 with secondary caps set", got)
	}
}
