package hooks

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestEvaluatePrompt_SendsSteerNoticeForHumanPrompt(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 31, 14, 15, 0, 0, time.UTC)
	var got SteerNotice
	sent := 0
	d := EvaluatePrompt(context.Background(), "focus on tests please", PromptEnv{
		Getenv: func(k string) string {
			if k == EnvTerminalID {
				return "t42"
			}
			return ""
		},
		LabelsLookup: func(_ context.Context, termID string) (map[string]string, error) {
			if termID != "t42" {
				t.Fatalf("LabelsLookup termID = %q, want t42", termID)
			}
			return map[string]string{
				"fleet.lane":           "fleet-coder",
				"fleet.name":           "fl2-coder-1",
				"fleet.lineage":        "lin-worker-1",
				"fleet.parent_lineage": "lin-orch-1",
			}, nil
		},
		SendSteer: func(_ context.Context, notice SteerNotice) error {
			sent++
			got = notice
			return nil
		},
		Now: func() time.Time { return now },
	})

	if d.Decision != DecisionAllow {
		t.Fatalf("Decision = %q, want %q", d.Decision, DecisionAllow)
	}
	if sent != 1 {
		t.Fatalf("SendSteer called %d times, want 1", sent)
	}
	if got.To != "lin-orch-1" || got.From != "fl2-coder-1" || got.Kind != SteerKind {
		t.Fatalf("unexpected SteerNotice: %+v", got)
	}
	if !strings.Contains(got.Body, "14:15Z") || !strings.Contains(got.Body, "focus on tests please") {
		t.Fatalf("unexpected Body: %q", got.Body)
	}
}

func TestEvaluatePrompt_SkipsSessionOriginatedPrompt(t *testing.T) {
	t.Parallel()

	sent := 0
	d := EvaluatePrompt(context.Background(), `<hc from="t1">status update</hc>`, PromptEnv{
		Getenv: func(k string) string {
			if k == EnvTerminalID {
				return "t42"
			}
			return ""
		},
		LabelsLookup: func(context.Context, string) (map[string]string, error) {
			return map[string]string{
				"fleet.lane":           "fleet-coder",
				"fleet.name":           "fl2-coder-1",
				"fleet.parent_lineage": "lin-orch-1",
			}, nil
		},
		SendSteer: func(context.Context, SteerNotice) error {
			sent++
			return nil
		},
	})

	if d.Decision != DecisionAllow {
		t.Fatalf("Decision = %q, want %q", d.Decision, DecisionAllow)
	}
	if sent != 0 {
		t.Fatalf("SendSteer called %d times for session-originated prompt, want 0", sent)
	}
}

func TestEvaluatePrompt_NeverBlocksOnErrors(t *testing.T) {
	t.Parallel()

	// Label lookup error still allows prompt.
	d := EvaluatePrompt(context.Background(), "human steer", PromptEnv{
		Getenv: func(k string) string {
			if k == EnvTerminalID {
				return "t42"
			}
			return ""
		},
		LabelsLookup: func(context.Context, string) (map[string]string, error) {
			return nil, errors.New("hc unavailable")
		},
		SendSteer: func(context.Context, SteerNotice) error {
			t.Fatal("SendSteer must not run when LabelsLookup fails")
			return nil
		},
	})
	if d.Decision != DecisionAllow {
		t.Fatalf("Decision on LabelsLookup error = %q, want %q", d.Decision, DecisionAllow)
	}

	// SendSteer error still allows prompt.
	d = EvaluatePrompt(context.Background(), "human steer", PromptEnv{
		Getenv: func(k string) string {
			if k == EnvTerminalID {
				return "t42"
			}
			return ""
		},
		LabelsLookup: func(context.Context, string) (map[string]string, error) {
			return map[string]string{
				"fleet.lane":           "fleet-coder",
				"fleet.name":           "fl2-coder-1",
				"fleet.parent_lineage": "lin-orch-1",
			}, nil
		},
		SendSteer: func(context.Context, SteerNotice) error {
			return errors.New("mail append failed")
		},
	})
	if d.Decision != DecisionAllow {
		t.Fatalf("Decision on SendSteer error = %q, want %q", d.Decision, DecisionAllow)
	}
}

func TestEvaluatePrompt_NoTerminalIDSkipsLookup(t *testing.T) {
	t.Parallel()

	d := EvaluatePrompt(context.Background(), "human steer", PromptEnv{
		LabelsLookup: func(context.Context, string) (map[string]string, error) {
			t.Fatal("LabelsLookup must not run when HC_TERMINAL_ID is unset")
			return nil, nil
		},
		SendSteer: func(context.Context, SteerNotice) error {
			t.Fatal("SendSteer must not run when HC_TERMINAL_ID is unset")
			return nil
		},
	})
	if d.Decision != DecisionAllow {
		t.Fatalf("Decision = %q, want %q", d.Decision, DecisionAllow)
	}
}
