package router

// Red-proof tests for the cost-tiered routing amendment (ADR-0025).
// Written FIRST against the unfixed lane table: each failing assertion is
// recorded in /tmp/opencode/router-tier-redproof.md before the fix ships.

import (
	"context"
	"strings"
	"testing"
)

// TestRulesOrchestratorEscalation proves the cost-tiered three-step
// orchestrator ladder (amended 2026-12-25): routine coordination starts on
// Gemini Helium (Medium), planning/research keywords escalate to Gemini Helium
// (High), and fleet-scale pressure keywords escalate to Orchestrator (Neon).
// No lane defaults to Carbon — Helium is the floor (owner directive).
func TestRulesOrchestratorEscalation(t *testing.T) {
	b := &RulesBackend{}

	res, err := b.Route(context.Background(), "orchestrator", "")
	if err != nil {
		t.Fatalf("Route default: %v", err)
	}
	if res.Model != "Gemini Helium (Medium)" {
		t.Errorf("default orchestrator model = %q, want Gemini Helium (Medium)", res.Model)
	}
	if res.Reason != "default orchestrator tier on primary agy" {
		t.Errorf("default orchestrator reason = %q, want %q", res.Reason, "default orchestrator tier on primary agy")
	}

	res, err = b.Route(context.Background(), "orchestrator", "architect the migration research plan")
	if err != nil {
		t.Fatalf("Route hard: %v", err)
	}
	if res.Model != "Gemini Helium (High)" {
		t.Errorf("hard orchestrator model = %q, want Gemini Helium (High)", res.Model)
	}
	if !strings.Contains(res.Reason, "complex orchestrator task matched helium high tier") {
		t.Errorf("hard orchestrator reason = %q, want helium-high-tier escalation reason", res.Reason)
	}

	res, err = b.Route(context.Background(), "orchestrator", "drive the multi-lane incident response")
	if err != nil {
		t.Fatalf("Route pressure: %v", err)
	}
	if res.Model != "Orchestrator (Neon)" {
		t.Errorf("pressure orchestrator model = %q, want Orchestrator (Neon)", res.Model)
	}
	if !strings.Contains(res.Reason, "pressure orchestrator task matched neon tier") {
		t.Errorf("pressure orchestrator reason = %q, want neon-tier escalation reason", res.Reason)
	}
}

// TestReviewerEscalationEscalatesEffort pins the deep-review escalation: deep
// review keywords escalate effort on the same flagship Neon tier, never DOWN
// to a lighter tier.
func TestReviewerEscalationEscalatesEffort(t *testing.T) {
	b := &RulesBackend{}
	res, err := b.Route(context.Background(), "reviewer", "security audit of the auth path")
	if err != nil {
		t.Fatalf("Route deep reviewer: %v", err)
	}
	if res.Model != "Gemini Neon (High)" {
		t.Errorf("deep reviewer model = %q, want Gemini Neon (High)", res.Model)
	}
	if !strings.Contains(res.Reason, "neon high tier") {
		t.Errorf("deep reviewer reason = %q, want neon high tier reason", res.Reason)
	}
}

// TestOpenCodeVariantForLane pins the oc effort ladder defaults
// (low / high / max; there is NO medium tier): every standard lane starts
// LOW — coordinator lanes never sit above LOW fleet-wide and expensive tiers
// are reached only through keyword escalation.
func TestOpenCodeVariantForLane(t *testing.T) {
	tests := []struct{ lane, want string }{
		{"orchestrator", "low"},
		{"mechanic", "low"},
		{"coder", "low"},
		{"reviewer", "low"},
		{"unknown-lane", ""},
	}
	for _, tt := range tests {
		if got := OpenCodeVariantForLane(tt.lane); got != tt.want {
			t.Errorf("OpenCodeVariantForLane(%q) = %q, want %q", tt.lane, got, tt.want)
		}
	}
}

// TestOpenCodeVariantForTask pins the task-escalated oc ladder: hard
// coding/review keywords reach HIGH, fleet-scale pressure work reaches MAX
// on worker lanes, and the coordinator lane (orchestrator) is clamped to LOW
// on every task — coordinators never sit above LOW fleet-wide.
func TestOpenCodeVariantForTask(t *testing.T) {
	tests := []struct {
		lane, task, want string
	}{
		{"orchestrator", "review the plan", "low"},
		{"orchestrator", "research the migration options", "low"},
		{"orchestrator", "drive the incident response", "low"},
		{"orchestrator", "design review of the router", "low"},
		{"mechanic", "", "low"},
		{"mechanic", "fix the typo", "low"},
		{"mechanic", "refactor the parser", "high"},
		{"coder", "fix the typo", "low"},
		{"coder", "refactor the router package", "high"},
		{"coder", "concurrency migration", "high"},
		{"coder", "multi-lane incident storm", "max"},
		{"reviewer", "security audit", "high"},
		{"reviewer", "routine spot check", "low"},
		{"reviewer", "multi-lane incident", "max"},
	}
	for _, tt := range tests {
		if got := OpenCodeVariantForTask(tt.lane, tt.task); got != tt.want {
			t.Errorf("OpenCodeVariantForTask(%q, %q) = %q, want %q", tt.lane, tt.task, got, tt.want)
		}
	}
}

// TestResolveOpenCodeEffortTiering proves the lane-determined oc model flows
// through Resolve when the harness settles to opencode without an explicit
// model: light lanes ride the small model, coordinators stay flash #low,
// hard coding escalates to GLM 5.2, and the reviewer escalates effort on
// DeepSeek V4.1 Flash.
func TestResolveOpenCodeEffortTiering(t *testing.T) {
	tests := []struct {
		name      string
		req       Request
		wantModel string
	}{
		{"coordinator lane starts low", Request{Lane: "orchestrator", Harness: "oc"}, "openrouter/deepseek/deepseek-v4.1-flash#low"},
		{"mechanic rides the small model", Request{Lane: "mechanic", Harness: "oc"}, "openrouter/deepseek/deepseek-v4.1-flash"},
		{"plain coder stays low", Request{Lane: "coder", Harness: "oc", Task: "fix the typo"}, "openrouter/deepseek/deepseek-v4.1-flash#low"},
		{"hard coder escalates to glm 5.2", Request{Lane: "coder", Harness: "oc", Task: "refactor the router package"}, "openrouter/z-ai/glm-5.2"},
		{"reviewer starts low, escalates on deep keywords", Request{Lane: "reviewer", Harness: "oc", Task: "security audit of the auth path"}, "openrouter/deepseek/deepseek-v4.1-flash#high"},
		{"coordinator pressure task stays low", Request{Lane: "orchestrator", Harness: "oc", Task: "incident storm"}, "openrouter/deepseek/deepseek-v4.1-flash#low"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := testEnv(nil, lookPathFor("opencode"))
			res, err := Resolve(context.Background(), tt.req, env)
			if err != nil {
				t.Fatalf("Resolve: %v", err)
			}
			if res.Model != tt.wantModel {
				t.Errorf("model = %q, want %q", res.Model, tt.wantModel)
			}
		})
	}
}

// TestResolveOpenCodeFallbackLadder proves the level-6 HARNESS_ORDER fallback
// onto opencode also resolves the oc effort ladder.
func TestResolveOpenCodeFallbackLadder(t *testing.T) {
	env := testEnv(
		envGet(map[string]string{"HERDR_HARNESS_ORDER": "opencode"}),
		lookPathFor("opencode"),
	)
	res, err := Resolve(context.Background(), Request{Lane: "orchestrator"}, env)
	if err != nil {
		t.Fatalf("Resolve fallback: %v", err)
	}
	if res.Harness != "opencode" {
		t.Fatalf("harness = %q, want opencode", res.Harness)
	}
	if res.Model != "openrouter/deepseek/deepseek-v4.1-flash#low" {
		t.Errorf("fallback model = %q, want openrouter/deepseek/deepseek-v4.1-flash#low", res.Model)
	}

	env = testEnv(
		envGet(map[string]string{"HERDR_HARNESS_ORDER": "opencode"}),
		lookPathFor("opencode"),
	)
	res, err = Resolve(context.Background(), Request{Lane: "coder", Task: "refactor the router package"}, env)
	if err != nil {
		t.Fatalf("Resolve fallback hard: %v", err)
	}
	if res.Model != "openrouter/z-ai/glm-5.2" {
		t.Errorf("fallback hard model = %q, want openrouter/z-ai/glm-5.2", res.Model)
	}
}

// TestOpenCodeExplicitModelWins proves explicit model candidates (flag,
// label, config, env) are never overridden by the oc ladder.
func TestOpenCodeExplicitModelWins(t *testing.T) {
	env := testEnv(
		envGet(map[string]string{"HERDR_MODEL": "Env Model"}),
		lookPathFor("opencode"),
	)
	res, err := Resolve(context.Background(), Request{Lane: "orchestrator", Harness: "oc"}, env)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if res.Model != "Env Model" {
		t.Errorf("model = %q, want Env Model (explicit candidate wins)", res.Model)
	}
}

// TestOpenCodeVariantForTaskCoordinatorClamp pins the coordinator rule on the
// oc ladder: the orchestrator lane never sits above LOW, even on fleet-scale
// pressure keywords.
func TestOpenCodeVariantForTaskCoordinatorClamp(t *testing.T) {
	if got := OpenCodeVariantForTask("orchestrator", "incident storm"); got != "low" {
		t.Errorf("OpenCodeVariantForTask(orchestrator, incident storm) = %q, want low", got)
	}
	if got := OpenCodeVariantForTask("orchestrator", "multi-lane design review"); got != "low" {
		t.Errorf("OpenCodeVariantForTask(orchestrator, multi-lane design review) = %q, want low", got)
	}
}

// TestOpenCodeModelForLane pins the lane-to-model mapping (verified against
// ~/.config/opencode/opencode.jsonc and `opencode models`): light lanes ride
// the small model, coordinators stay DeepSeek V4.1 Flash #low, heavy coding
// keywords escalate to GLM 5.2, and the reviewer keeps the DeepSeek V4.1 Flash effort
// ladder.
func TestOpenCodeModelForLane(t *testing.T) {
	const flash = "openrouter/deepseek/deepseek-v4.1-flash"
	const small = "openrouter/deepseek/deepseek-v4.1-flash"
	const heavy = "openrouter/z-ai/glm-5.2"

	tests := []struct {
		lane, task, want string
	}{
		{"orchestrator", "", flash + "#low"},
		{"orchestrator", "incident storm", flash + "#low"},
		{"mechanic", "refactor the parser", small},
		{"mechanic", "", small},
		{"coder", "fix the typo", flash + "#low"},
		{"coder", "refactor the router package", heavy},
		{"coder", "multi-lane incident storm", heavy},
		{"reviewer", "routine spot check", flash + "#low"},
		{"reviewer", "security audit", flash + "#high"},
		{"reviewer", "multi-lane incident", flash + "#max"},
		{"unknown-lane", "", ""},
	}
	for _, tt := range tests {
		if got := OpenCodeModelForLane(tt.lane, tt.task); got != tt.want {
			t.Errorf("OpenCodeModelForLane(%q, %q) = %q, want %q", tt.lane, tt.task, got, tt.want)
		}
	}
}

// TestOpenCodeModelForLane_NoRetiredFlashLatest guards against reintroducing
// the unavailable floating alias ~z-ai/glm-flash-latest in any lane default or
// task escalation.
func TestOpenCodeModelForLane_NoRetiredFlashLatest(t *testing.T) {
	lanes := []string{"orchestrator", "mechanic", "coder", "reviewer"}
	tasks := []string{"", "fix typo", "refactor parser", "security audit", "incident storm"}
	for _, lane := range lanes {
		for _, task := range tasks {
			got := OpenCodeModelForLane(lane, task)
			if strings.Contains(got, "glm-flash-latest") {
				t.Errorf("OpenCodeModelForLane(%q, %q) = %q uses retired alias glm-flash-latest", lane, task, got)
			}
		}
	}
	if got := OpenCodeModelForLane("orchestrator", ""); got != "openrouter/deepseek/deepseek-v4.1-flash#low" {
		t.Errorf("orchestrator default = %q, want openrouter/deepseek/deepseek-v4.1-flash#low", got)
	}
}
