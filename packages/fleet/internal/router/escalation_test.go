package router

// Red-proof tests for the cost-tiered routing amendment (ADR-0025).
// Written FIRST against the unfixed lane table: each failing assertion is
// recorded in /tmp/opencode/router-tier-redproof.md before the fix ships.

import (
	"context"
	"strings"
	"testing"
)

// TestRulesOrchestratorEscalation proves the cost-tiered orchestrator lane:
// simple coordinator starts stay on the cheap Gemini Helium tier and complex
// planning/research keywords escalate to Orchestrator (Neon).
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

	res, err = b.Route(context.Background(), "orchestrator", "architect the migration research across lanes")
	if err != nil {
		t.Fatalf("Route complex: %v", err)
	}
	if res.Model != "Orchestrator (Neon)" {
		t.Errorf("complex orchestrator model = %q, want Orchestrator (Neon)", res.Model)
	}
	if !strings.Contains(res.Reason, "complex orchestrator task matched neon tier") {
		t.Errorf("complex orchestrator reason = %q, want neon-tier escalation reason", res.Reason)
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
// coding/research keywords reach HIGH, fleet-scale pressure work reaches MAX,
// and plain coordinator tasks stay LOW.
func TestOpenCodeVariantForTask(t *testing.T) {
	tests := []struct {
		lane, task, want string
	}{
		{"orchestrator", "review the plan", "low"},
		{"orchestrator", "research the migration options", "high"},
		{"orchestrator", "drive the incident response", "max"},
		{"orchestrator", "design review of the router", "max"},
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

// TestResolveOpenCodeEffortTiering proves the oc ladder flows through Resolve
// when the harness settles to opencode without an explicit model: the model
// reference is default#<variant> (default = the opencode.jsonc model).
func TestResolveOpenCodeEffortTiering(t *testing.T) {
	tests := []struct {
		name      string
		req       Request
		wantModel string
	}{
		{"coordinator lane starts low", Request{Lane: "orchestrator", Harness: "oc"}, "default#low"},
		{"mechanic starts low", Request{Lane: "mechanic", Harness: "oc"}, "default#low"},
		{"plain coder stays low", Request{Lane: "coder", Harness: "oc", Task: "fix the typo"}, "default#low"},
		{"hard coder escalates high", Request{Lane: "coder", Harness: "oc", Task: "refactor the router package"}, "default#high"},
		{"reviewer starts low, escalates on deep keywords", Request{Lane: "reviewer", Harness: "oc", Task: "security audit of the auth path"}, "default#high"},
		{"pressure task reaches max", Request{Lane: "orchestrator", Harness: "oc", Task: "incident storm"}, "default#max"},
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
	if res.Model != "default#low" {
		t.Errorf("fallback model = %q, want default#low", res.Model)
	}

	env = testEnv(
		envGet(map[string]string{"HERDR_HARNESS_ORDER": "opencode"}),
		lookPathFor("opencode"),
	)
	res, err = Resolve(context.Background(), Request{Lane: "coder", Task: "refactor the router package"}, env)
	if err != nil {
		t.Fatalf("Resolve fallback hard: %v", err)
	}
	if res.Model != "default#high" {
		t.Errorf("fallback hard model = %q, want default#high", res.Model)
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
