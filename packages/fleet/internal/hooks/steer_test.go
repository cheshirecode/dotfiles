package hooks

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestEvaluateSteerNotice_HumanPrompt(t *testing.T) {
	now := time.Date(2026, 12, 31, 19, 42, 15, 0, time.UTC)
	labels := map[string]string{
		"fleet.lane":           "fleet-coder",
		"fleet.name":           "fl2-coder-1",
		"fleet.lineage":        "lin-worker-1",
		"fleet.parent_lineage": "lin-orch-1",
	}

	got := EvaluateSteerNotice("please focus on unit tests\n  and skip docs", labels, now)
	if !got.Send {
		t.Fatalf("EvaluateSteerNotice() Send=false (reason=%q), want true", got.Reason)
	}
	if got.Kind != "status" {
		t.Fatalf("Kind = %q, want %q", got.Kind, "status")
	}
	if got.To != "lin-orch-1" {
		t.Fatalf("To = %q, want %q", got.To, "lin-orch-1")
	}
	if got.From != "fl2-coder-1" {
		t.Fatalf("From = %q, want %q", got.From, "fl2-coder-1")
	}
	wantBody := "the person gave fl2-coder-1 a prompt at 19:42Z: please focus on unit tests and skip docs"
	if got.Body != wantBody {
		t.Fatalf("Body = %q, want %q", got.Body, wantBody)
	}
}

func TestEvaluateSteerNotice_SecretRedactionAndTruncation(t *testing.T) {
	const secretVal = "super-secret-value-123456"
	t.Setenv("FLEET_STEER_TEST_SECRET", secretVal)
	now := time.Date(2026, 12, 31, 7, 5, 0, 0, time.UTC)
	labels := map[string]string{
		"fleet.lane":           "fleet-coder",
		"fleet.lineage":        "lin-worker-2",
		"fleet.parent_lineage": "lin-orch-2",
	}

	longPrompt := strings.Repeat("context ", 30) + "use " + secretVal + " and $API_TOKEN please"
	got := EvaluateSteerNotice(longPrompt, labels, now)
	if !got.Send {
		t.Fatalf("EvaluateSteerNotice() Send=false (reason=%q), want true", got.Reason)
	}
	if got.From != "lin-worker-2" {
		t.Fatalf("From = %q, want lineage fallback %q", got.From, "lin-worker-2")
	}
	if strings.Contains(got.Body, secretVal) {
		t.Fatalf("Body leaked secret value: %q", got.Body)
	}
	if strings.Contains(got.Body, "$API_TOKEN") {
		t.Fatalf("Body leaked credential-shaped env ref: %q", got.Body)
	}

	// Verify truncation cap on the snippet portion.
	const prefix = "the person gave lin-worker-2 a prompt at 07:05Z: "
	if !strings.HasPrefix(got.Body, prefix) {
		t.Fatalf("Body missing prefix %q: %q", prefix, got.Body)
	}
	snippet := strings.TrimPrefix(got.Body, prefix)
	if utf8.RuneCountInString(snippet) != steerSnippetMaxRunes {
		t.Fatalf("snippet rune count = %d, want %d: %q", utf8.RuneCountInString(snippet), steerSnippetMaxRunes, snippet)
	}
	if !strings.HasSuffix(snippet, "...") {
		t.Fatalf("truncated snippet missing ellipsis: %q", snippet)
	}

	// Also verify short secret-bearing prompt keeps explicit redaction placeholders.
	short := EvaluateSteerNotice("rotate "+secretVal+" and $API_TOKEN", labels, now)
	if !short.Send {
		t.Fatalf("short EvaluateSteerNotice() Send=false (reason=%q), want true", short.Reason)
	}
	if !strings.Contains(short.Body, "[REDACTED:FLEET_STEER_TEST_SECRET]") {
		t.Fatalf("short Body missing value redaction placeholder: %q", short.Body)
	}
	if !strings.Contains(short.Body, "[REDACTED-ENV-REF:API_TOKEN]") {
		t.Fatalf("short Body missing env-ref redaction placeholder: %q", short.Body)
	}
	if findings := CheckSecrets(short.Body); len(findings) != 0 {
		t.Fatalf("redacted Body still trips CheckSecrets: %v (%q)", findings, short.Body)
	}
}

func TestEvaluateSteerNotice_Skips(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	workerLabels := map[string]string{
		"fleet.lane":           "fleet-coder",
		"fleet.name":           "fl2-coder-1",
		"fleet.parent_lineage": "lin-orch-1",
	}

	cases := []struct {
		name   string
		input  string
		labels map[string]string
	}{
		{
			name:   "hc agent send",
			input:  `<hc from="t16v fl1-orchestrator-3">run tests</hc>`,
			labels: workerLabels,
		},
		{
			name:   "hc agent send with leading whitespace",
			input:  "  \n<hc from=\"t1\">follow up</hc>",
			labels: workerLabels,
		},
		{
			name:   "fleet mail ring line",
			input:  `[fleet-mail digest: 1 unread (ask) — run fleet mail inbox --text]`,
			labels: workerLabels,
		},
		{
			name:  "empty prompt",
			input: "   \n\t  ",
			labels: workerLabels,
		},
		{
			name:  "parentless peer",
			input: "please check status",
			labels: map[string]string{
				"fleet.lane": "fleet-coder",
				"fleet.name": "fl2-solo-1",
			},
		},
		{
			name:   "nil labels",
			input:  "please check status",
			labels: nil,
		},
		{
			name:  "coordinator by lane",
			input: "check on workers",
			labels: map[string]string{
				"fleet.lane":           LaneOrchestrator,
				"fleet.name":           "fl1-orchestrator-1",
				"fleet.parent_lineage": "lin-root",
			},
		},
		{
			name:  "coordinator by role",
			input: "check on workers",
			labels: map[string]string{
				"fleet.role":           "coordinator",
				"fleet.name":           "fl1-coord-1",
				"fleet.parent_lineage": "lin-root",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := EvaluateSteerNotice(tc.input, tc.labels, now)
			if got.Send {
				t.Fatalf("EvaluateSteerNotice(%q) Send=true (body=%q), want false", tc.name, got.Body)
			}
			if got.Reason == "" {
				t.Fatalf("EvaluateSteerNotice(%q) returned empty skip Reason", tc.name)
			}
		})
	}
}
