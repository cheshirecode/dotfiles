package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ---- T7/D4 (ADR-0028): `fleet cycle` accepts --harness/--model --------------

// ocOverThresholdFixture wires a mock hc with one live fleet terminal at t4
// whose screen carries an over-threshold token footer (160k >= default 150k),
// so ProbeTerminal.NeedsCycle is true and no --force is needed.
func ocOverThresholdFixture(t *testing.T, status string) (Deps, *mockHC, *bytes.Buffer) {
	t.Helper()
	cfgPath := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(cfgPath, []byte("DEFAULT_HARNESS=opencode\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mock := newMockHC()
	mock.getByID["t4"] = `{"address":"t4","name":"fl1-coder-1","state":"live","status":{"state":"` + status + `"},"labels":{"fleet":"1","fleet.gen":"1","fleet.lane":"fleet-coder","fleet.lineage":"lin-w","fleet.harness":"opencode"}}`
	mock.lsJSON = `{"terminals":[{"address":"t4","name":"fl1-coder-1","state":"live"}]}`
	mock.readByID["t4"] = "assistant reply\n160k (95%)\n"
	deps, stdout, _ := testDeps(mock, map[string]string{"HERDR_FLEET_CONFIG": cfgPath, "XDG_STATE_HOME": t.TempDir()}, map[string]bool{"hc": true, "opencode": true})
	return deps, mock, stdout
}

// agyUnknownFixture wires a mock hc with one live agy orchestrator terminal
// at t7. agy exposes no interactive token count, so ProbeTerminal returns
// NeedsCycle=false — the below-threshold case without fixture arithmetic.
func agyUnknownFixture(t *testing.T, status string) (Deps, *mockHC, *bytes.Buffer) {
	t.Helper()
	cfgPath := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(cfgPath, []byte("DEFAULT_HARNESS=agy\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mock := newMockHC()
	mock.getByID["t7"] = `{"address":"t7","name":"fl0-orchestrator-1","state":"live","status":{"state":"` + status + `"},"labels":{"fleet":"1","fleet.gen":"0","fleet.lane":"fleet-orchestrator","fleet.lineage":"lin-orch","fleet.harness":"agy"}}`
	mock.lsJSON = `{"terminals":[{"address":"t7","name":"fl0-orchestrator-1","state":"live"}]}`
	deps, stdout, _ := testDeps(mock, map[string]string{"HERDR_FLEET_CONFIG": cfgPath, "XDG_STATE_HOME": t.TempDir()}, map[string]bool{"hc": true, "agy": true})
	return deps, mock, stdout
}

func TestParseCycleArgs_QuotaFlags(t *testing.T) {
	t.Parallel()

	t.Run("accepts --harness/--model/--allow-below-threshold", func(t *testing.T) {
		t.Parallel()
		opts, err := parseCycleArgs([]string{"t4", "--harness", "opencode", "--model", "openrouter/deepseek/deepseek-v4.1-flash#low", "--allow-below-threshold", "--dry-run", "--json"})
		if err != nil {
			t.Fatalf("parseCycleArgs: %v", err)
		}
		if opts.target != "t4" || opts.harness != "opencode" || opts.model != "openrouter/deepseek/deepseek-v4.1-flash#low" {
			t.Fatalf("parsed %+v, want target/harness/model overrides", opts)
		}
		if !opts.allowBelowThreshold || !opts.dryRun || !opts.jsonOut {
			t.Fatalf("parsed %+v, want allowBelowThreshold+dryRun+json", opts)
		}
	})

	t.Run("empty --harness/--model value is a usage error", func(t *testing.T) {
		t.Parallel()
		if _, err := parseCycleArgs([]string{"t4", "--harness", ""}); err == nil {
			t.Fatalf("--harness with empty value: got nil error, want usage error")
		}
		if _, err := parseCycleArgs([]string{"t4", "--model", "  "}); err == nil {
			t.Fatalf("--model with blank value: got nil error, want usage error")
		}
	})

	t.Run("missing --harness value is a usage error", func(t *testing.T) {
		t.Parallel()
		if _, err := parseCycleArgs([]string{"t4", "--harness"}); err == nil {
			t.Fatalf("dangling --harness: got nil error, want usage error")
		}
	})

	t.Run("unknown option still exits with a parse error", func(t *testing.T) {
		t.Parallel()
		if _, err := parseCycleArgs([]string{"t4", "--harnessx"}); err == nil || !strings.Contains(err.Error(), "unknown option --harnessx") {
			t.Fatalf("err=%v, want unknown option --harnessx", err)
		}
	})
}

// TestCycle_HarnessModelOverrideCarriedToSpawn pins the production quota
// failover path: `fleet cycle <addr> --harness <h> --model <m> --json` must
// parse (it exited 2 with `unknown option --harness` before T7/D4) and the
// Level-1 flags must win over the old terminal's labels — both in the
// dry-run record and on the replacement's fleet.harness/fleet.model labels.
func TestCycle_HarnessModelOverrideCarriedToSpawn(t *testing.T) {
	t.Parallel()

	t.Run("dry-run json carries the override", func(t *testing.T) {
		t.Parallel()
		deps, _, stdout := ocOverThresholdFixture(t, "idle")
		if rc := Run(context.Background(), []string{"cycle", "t4", "--harness", "opencode", "--model", "openrouter/deepseek/deepseek-v4.1-flash#high", "--dry-run", "--json"}, deps); rc != 0 {
			t.Fatalf("cycle rc=%d", rc)
		}
		var rec struct {
			DryRun  bool   `json:"dry_run"`
			Harness string `json:"harness"`
			Model   string `json:"model"`
		}
		if err := json.Unmarshal([]byte(strings.TrimSpace(stdout.String())), &rec); err != nil {
			t.Fatalf("decode dry-run record: %v (out=%q)", err, stdout.String())
		}
		if !rec.DryRun || rec.Harness != "opencode" || rec.Model != "openrouter/deepseek/deepseek-v4.1-flash#high" {
			t.Fatalf("record = %+v, want dry_run with harness/model override", rec)
		}
	})

	t.Run("Level-1 flags win over old terminal labels on the spawned labels", func(t *testing.T) {
		t.Parallel()
		deps, mock, _ := ocOverThresholdFixture(t, "idle")
		mock.runJSON = `{"address":"t5","name":"fl1-coder-2","state":"live","first_message":{"sent":true}}`
		mock.getByID["t5"] = `{"address":"t5","name":"fl1-coder-2","state":"live","first_message":{"sent":true}}`
		briefPath := filepath.Join(t.TempDir(), "brief.md")
		if err := os.WriteFile(briefPath, []byte("continue coder task"), 0o600); err != nil {
			t.Fatal(err)
		}
		if rc := Run(context.Background(), []string{"cycle", "t4", "--harness", "opencode", "--model", "openrouter/deepseek/deepseek-v4.1-flash#high", "--brief", briefPath, "--json"}, deps); rc != 0 {
			t.Fatalf("cycle rc=%d", rc)
		}
		runArgs := mock.findCall("run")
		if runArgs == nil {
			t.Fatalf("no hc run call recorded")
		}
		var harness, model string
		for _, arg := range runArgs {
			if strings.HasPrefix(arg, "fleet.harness=") {
				harness = strings.TrimPrefix(arg, "fleet.harness=")
			}
			if strings.HasPrefix(arg, "fleet.model=") {
				model = strings.TrimPrefix(arg, "fleet.model=")
			}
		}
		if harness != "opencode" || model != "openrouter/deepseek/deepseek-v4.1-flash#high" {
			t.Fatalf("spawn labels harness=%q model=%q, want the --harness/--model overrides", harness, model)
		}
	})

	t.Run("without flags the old labels still drive the record", func(t *testing.T) {
		t.Parallel()
		deps, _, stdout := ocOverThresholdFixture(t, "idle")
		if rc := Run(context.Background(), []string{"cycle", "t4", "--dry-run", "--json"}, deps); rc != 0 {
			t.Fatalf("cycle rc=%d", rc)
		}
		var rec struct {
			Harness string `json:"harness"`
			Model   string `json:"model"`
		}
		if err := json.Unmarshal([]byte(strings.TrimSpace(stdout.String())), &rec); err != nil {
			t.Fatalf("decode dry-run record: %v", err)
		}
		if rec.Harness != "opencode" || rec.Model != "" {
			t.Fatalf("record = %+v, want label-derived harness with empty model (no override leakage)", rec)
		}
	})
}

// TestCycle_AllowBelowThresholdRespectsIdleGate pins the D4 semantics: the
// quota failover cycle is its own trigger, so --allow-below-threshold may
// cycle a below-threshold terminal — but the ADR-0010 fail-closed idle-only
// gate still refuses a working terminal, and plain `fleet cycle` still
// refuses a terminal that does not need a cycle.
func TestCycle_AllowBelowThresholdRespectsIdleGate(t *testing.T) {
	t.Parallel()

	t.Run("below-threshold idle terminal refuses without the flag", func(t *testing.T) {
		t.Parallel()
		deps, _, stderr := agyUnknownFixture(t, "idle")
		if rc := Run(context.Background(), []string{"cycle", "t7", "--harness", "opencode", "--model", "m#low", "--dry-run", "--json"}, deps); rc != 3 {
			t.Fatalf("rc=%d stderr=%q, want 3 (does not need cycle)", rc, stderr.String())
		}
	})

	t.Run("below-threshold idle terminal cycles with --allow-below-threshold", func(t *testing.T) {
		t.Parallel()
		deps, _, stdout := agyUnknownFixture(t, "idle")
		if rc := Run(context.Background(), []string{"cycle", "t7", "--harness", "opencode", "--model", "openrouter/deepseek/deepseek-v4.1-flash#low", "--allow-below-threshold", "--dry-run", "--json"}, deps); rc != 0 {
			t.Fatalf("rc=%d, want 0", rc)
		}
		var rec struct {
			Harness string `json:"harness"`
			Model   string `json:"model"`
			Reason  string `json:"reason"`
		}
		if err := json.Unmarshal([]byte(strings.TrimSpace(stdout.String())), &rec); err != nil {
			t.Fatalf("decode dry-run record: %v (out=%q)", err, stdout.String())
		}
		if rec.Harness != "opencode" || rec.Model != "openrouter/deepseek/deepseek-v4.1-flash#low" {
			t.Fatalf("record = %+v, want the override carried", rec)
		}
		if rec.Reason != "below-threshold" {
			t.Fatalf("reason = %q, want below-threshold", rec.Reason)
		}
	})

	t.Run("working terminal still refused with --allow-below-threshold (idle-only gate)", func(t *testing.T) {
		t.Parallel()
		deps, _, stderr := agyUnknownFixture(t, "working")
		if rc := Run(context.Background(), []string{"cycle", "t7", "--harness", "opencode", "--model", "m#low", "--allow-below-threshold", "--dry-run", "--json"}, deps); rc != 3 {
			t.Fatalf("rc=%d stderr=%q, want 3 (fail-closed idle-only gate preserved)", rc, stderr.String())
		}
	})
}

// TestQuotaLoopEnvOptIn pins T8/D5: the station quota loop is explicit
// opt-in — unset or any value but "1" keeps ServerOptions.QuotaFunc nil
// (loop off).
func TestQuotaLoopEnvOptIn(t *testing.T) {
	t.Parallel()
	cases := []struct {
		env  string
		want bool
	}{
		{"", false},
		{"0", false},
		{"true", false},
		{"1", true},
	}
	for _, tc := range cases {
		if got := quotaLoopEnabled(func(string) string { return tc.env }); got != tc.want {
			t.Fatalf("HERDR_QUOTA_LOOP=%q: quotaLoopEnabled=%v, want %v", tc.env, got, tc.want)
		}
	}
}

// TestCycle_HarnessSwitchClearsStaleModel verifies that switching harnesses
// via `fleet cycle --harness <other>` without an explicit `--model` does not
// carry over the source terminal's fleet.model label (observed live when
// cycling an opencode session to agy).
func TestCycle_HarnessSwitchClearsStaleModel(t *testing.T) {
	t.Parallel()

	const staleModel = "openrouter/~z-ai/glm-flash-latest"
	makeFixture := func(t *testing.T) (Deps, *mockHC, *bytes.Buffer) {
		t.Helper()
		cfgPath := filepath.Join(t.TempDir(), "config")
		if err := os.WriteFile(cfgPath, []byte("DEFAULT_HARNESS=opencode\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		mock := newMockHC()
		mock.getByID["t4"] = `{"address":"t4","name":"fl1-orchestrator-2","state":"live","status":{"state":"idle"},"labels":{"fleet":"1","fleet.gen":"1","fleet.lane":"fleet-orchestrator","fleet.lineage":"lin-orch2","fleet.harness":"opencode","fleet.model":"` + staleModel + `"}}`
		mock.lsJSON = `{"terminals":[{"address":"t4","name":"fl1-orchestrator-2","state":"live"}]}`
		mock.runJSON = `{"address":"t5","name":"fl1-orchestrator-2","state":"live","first_message":{"sent":true}}`
		mock.getByID["t5"] = `{"address":"t5","name":"fl1-orchestrator-2","state":"live","first_message":{"sent":true}}`
		deps, stdout, _ := testDeps(mock, map[string]string{
			"HERDR_FLEET_CONFIG": cfgPath,
			"XDG_STATE_HOME":     t.TempDir(),
		}, map[string]bool{"hc": true, "opencode": true, "agy": true})
		return deps, mock, stdout
	}

	readRunLabels := func(t *testing.T, mock *mockHC) (harness, model string) {
		t.Helper()
		runArgs := mock.findCall("run")
		if runArgs == nil {
			t.Fatalf("no hc run call recorded")
		}
		for _, arg := range runArgs {
			if strings.HasPrefix(arg, "fleet.harness=") {
				harness = strings.TrimPrefix(arg, "fleet.harness=")
			}
			if strings.HasPrefix(arg, "fleet.model=") {
				model = strings.TrimPrefix(arg, "fleet.model=")
			}
		}
		return harness, model
	}

	t.Run("harness switch without --model clears stale model in dry-run", func(t *testing.T) {
		t.Parallel()
		deps, _, stdout := makeFixture(t)
		if rc := Run(context.Background(), []string{"cycle", "t4", "--harness", "agy", "--force", "--dry-run", "--json"}, deps); rc != 0 {
			t.Fatalf("cycle rc=%d", rc)
		}
		var rec struct {
			Harness string `json:"harness"`
			Model   string `json:"model"`
		}
		if err := json.Unmarshal([]byte(strings.TrimSpace(stdout.String())), &rec); err != nil {
			t.Fatalf("decode dry-run record: %v (out=%q)", err, stdout.String())
		}
		if rec.Harness != "agy" {
			t.Fatalf("record.Harness = %q, want agy", rec.Harness)
		}
		if rec.Model != "" {
			t.Fatalf("record.Model = %q, want empty (must not carry over %q)", rec.Model, staleModel)
		}
	})

	t.Run("harness switch without --model does not carry stale model to spawn", func(t *testing.T) {
		t.Parallel()
		deps, mock, _ := makeFixture(t)
		if rc := Run(context.Background(), []string{"cycle", "t4", "--harness", "agy", "--force", "--json"}, deps); rc != 0 {
			t.Fatalf("cycle rc=%d", rc)
		}
		harness, model := readRunLabels(t, mock)
		if harness != "agy" {
			t.Fatalf("spawn fleet.harness=%q, want agy", harness)
		}
		if model == staleModel {
			t.Fatalf("spawn fleet.model=%q carried over stale opencode model on switch to agy", model)
		}
	})

	t.Run("same-harness cycle without --model preserves fleet.model", func(t *testing.T) {
		t.Parallel()
		deps, mock, _ := makeFixture(t)
		if rc := Run(context.Background(), []string{"cycle", "t4", "--harness", "opencode", "--force", "--json"}, deps); rc != 0 {
			t.Fatalf("cycle rc=%d", rc)
		}
		harness, model := readRunLabels(t, mock)
		if harness != "opencode" || model != staleModel {
			t.Fatalf("spawn labels harness=%q model=%q, want opencode / %q", harness, model, staleModel)
		}
	})

	t.Run("harness alias matching source preserves fleet.model", func(t *testing.T) {
		t.Parallel()
		deps, _, stdout := makeFixture(t)
		if rc := Run(context.Background(), []string{"cycle", "t4", "--harness", "oc", "--force", "--dry-run", "--json"}, deps); rc != 0 {
			t.Fatalf("cycle rc=%d", rc)
		}
		var rec struct {
			Harness string `json:"harness"`
			Model   string `json:"model"`
		}
		if err := json.Unmarshal([]byte(strings.TrimSpace(stdout.String())), &rec); err != nil {
			t.Fatalf("decode dry-run record: %v (out=%q)", err, stdout.String())
		}
		if rec.Model != staleModel {
			t.Fatalf("record.Model = %q, want %q preserved for harness alias oc", rec.Model, staleModel)
		}
	})

	t.Run("unset --harness preserves fleet.model", func(t *testing.T) {
		t.Parallel()
		deps, _, stdout := makeFixture(t)
		if rc := Run(context.Background(), []string{"cycle", "t4", "--force", "--dry-run", "--json"}, deps); rc != 0 {
			t.Fatalf("cycle rc=%d", rc)
		}
		var rec struct {
			Harness string `json:"harness"`
			Model   string `json:"model"`
		}
		if err := json.Unmarshal([]byte(strings.TrimSpace(stdout.String())), &rec); err != nil {
			t.Fatalf("decode dry-run record: %v (out=%q)", err, stdout.String())
		}
		if rec.Harness != "opencode" || rec.Model != staleModel {
			t.Fatalf("record = %+v, want opencode / %q", rec, staleModel)
		}
	})

	t.Run("harness switch with explicit --model sets explicit model", func(t *testing.T) {
		t.Parallel()
		deps, mock, _ := makeFixture(t)
		const explicitModel = "Gemini Hydrogen (Medium)"
		if rc := Run(context.Background(), []string{"cycle", "t4", "--harness", "agy", "--model", explicitModel, "--force", "--json"}, deps); rc != 0 {
			t.Fatalf("cycle rc=%d", rc)
		}
		harness, model := readRunLabels(t, mock)
		if harness != "agy" || model != explicitModel {
			t.Fatalf("spawn labels harness=%q model=%q, want agy / %q", harness, model, explicitModel)
		}
	})
}
