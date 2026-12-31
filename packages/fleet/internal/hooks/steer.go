// ADR-0017 §6: Human steer notice helper.
//
// When a person types directly into a live worker tab (as opposed to an
// agent-injected `<hc ...>` send or mail ring line), EvaluateSteerNotice
// produces a concise, redacted, truncated `status` mail envelope addressed
// to the worker's parent lineage so parent notes go stale loudly.
package hooks

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// SteerKind is the fleet mail kind used for human steer notices (ADR-0017 §6).
	SteerKind = "status"

	// steerSnippetMaxRunes caps the redacted prompt preview inside a steer notice
	// so status mail stays concise.
	steerSnippetMaxRunes = 160

	labelParentLineage = "fleet.parent_lineage"
	labelLane          = "fleet.lane"
	labelRole          = "fleet.role"
	labelName          = "fleet.name"
	labelLineage       = "fleet.lineage"
)

// SteerNotice is the outcome of evaluating a prompt hook event for a human
// steer notice. When Send is true, To/From/Kind/Body describe the `status`
// mail envelope to file to the worker's parent.
type SteerNotice struct {
	Send   bool
	Reason string
	To     string
	From   string
	Kind   string
	Body   string
}

// EvaluateSteerNotice inspects a prompt and terminal labels and returns a
// redacted, truncated `status` notice envelope when a human steers a live
// worker that has a parent lineage. It returns Send=false for empty prompts,
// session-originated prompts (`<hc ...>`, mail ring lines), coordinators,
// and parentless peers.
func EvaluateSteerNotice(input string, labels map[string]string, now time.Time) SteerNotice {
	trimmed := strings.TrimSpace(input)
	if trimmed == "" {
		return SteerNotice{Reason: "empty prompt"}
	}
	if isSessionOriginatedPrompt(trimmed) {
		return SteerNotice{Reason: "session-originated prompt"}
	}
	if isCoordinatorLabels(labels) {
		return SteerNotice{Reason: "coordinator"}
	}
	parent := strings.TrimSpace(labels[labelParentLineage])
	if parent == "" {
		return SteerNotice{Reason: "no parent lineage"}
	}

	worker := workerLabel(labels)
	// Collapse whitespace and redact secrets before truncating so a secret
	// value spanning the truncation boundary is still redacted wholly.
	cleaned := strings.Join(strings.Fields(trimmed), " ")
	redacted := RedactSecrets(cleaned)
	snippet := truncateRunes(redacted, steerSnippetMaxRunes)
	ts := now.UTC().Format("15:04Z")

	return SteerNotice{
		Send: true,
		To:   parent,
		From: worker,
		Kind: SteerKind,
		Body: fmt.Sprintf("the person gave %s a prompt at %s: %s", worker, ts, snippet),
	}
}

func isSessionOriginatedPrompt(trimmed string) bool {
	for _, prefix := range []string{"<hc ", "<fleet-mail", "[fleet-mail"} {
		if strings.HasPrefix(trimmed, prefix) {
			return true
		}
	}
	return false
}

func isCoordinatorLabels(labels map[string]string) bool {
	if strings.TrimSpace(labels[labelLane]) == LaneOrchestrator {
		return true
	}
	role := strings.TrimSpace(labels[labelRole])
	return role == "coordinator" || role == "orchestrator"
}

func workerLabel(labels map[string]string) string {
	for _, key := range []string{labelName, labelLineage} {
		if v := strings.TrimSpace(labels[key]); v != "" {
			return v
		}
	}
	return "worker"
}

func truncateRunes(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	runes := []rune(s)
	if max <= 3 {
		return string(runes[:max])
	}
	return string(runes[:max-3]) + "..."
}
