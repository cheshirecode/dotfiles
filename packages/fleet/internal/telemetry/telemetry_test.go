package telemetry

import (
	"context"
	"testing"

	"github.com/cheshirecode/fleet/internal/hc"
)

type stubRunner struct {
	stdout string
	code   int
}

func (s stubRunner) Run(_ context.Context, _ string, _ ...string) ([]byte, []byte, int, error) {
	return []byte(s.stdout), nil, s.code, nil
}

func TestParseOpenCodeFooter(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		screen    string
		threshold int
		wantState string
		wantTok   int
		wantHas   bool
		wantCycle bool
	}{
		{
			name:      "below threshold K",
			screen:    "~/projects/dotfiles:main   18.0K (2%) · $0.00 · 98% cache",
			threshold: 150000,
			wantState: "ok",
			wantTok:   18000,
			wantHas:   true,
			wantCycle: false,
		},
		{
			name:      "above threshold K",
			screen:    "footer line\n152.3K (15%) · $0.12",
			threshold: 150000,
			wantState: "ok",
			wantTok:   152300,
			wantHas:   true,
			wantCycle: true,
		},
		{
			name:      "megabyte metric",
			screen:    "1.2M (60%)",
			threshold: 150000,
			wantState: "ok",
			wantTok:   1200000,
			wantHas:   true,
			wantCycle: true,
		},
		{
			name:      "plain integer metric",
			screen:    "850 (0%)",
			threshold: 150000,
			wantState: "ok",
			wantTok:   850,
			wantHas:   true,
			wantCycle: false,
		},
		{
			name:      "missing footer stays unknown",
			screen:    "plain shell output without footer",
			threshold: 150000,
			wantState: "unknown",
			wantTok:   0,
			wantHas:   false,
			wantCycle: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := ParseOpenCodeFooter(tc.screen, tc.threshold)
			if got.State != tc.wantState || got.Tokens != tc.wantTok || got.HasTokens != tc.wantHas || got.NeedsCycle != tc.wantCycle {
				t.Fatalf("got %+v, want state=%s tok=%d has=%v cycle=%v", got, tc.wantState, tc.wantTok, tc.wantHas, tc.wantCycle)
			}
		})
	}
}

func TestParseAgyStatus(t *testing.T) {
	t.Parallel()
	gotIdle := ParseAgyStatus("abc123  4096  idle  now", 150000)
	if gotIdle.State != "unknown" || gotIdle.HasTokens || gotIdle.Idle == nil || !*gotIdle.Idle {
		t.Fatalf("unexpected idle result: %+v", gotIdle)
	}
	gotActive := ParseAgyStatus("abc123  4096  active  now", 150000)
	if gotActive.State != "unknown" || gotActive.HasTokens || gotActive.Idle == nil || *gotActive.Idle {
		t.Fatalf("unexpected active result: %+v", gotActive)
	}
}

func TestProbe_DispatchesByHarness(t *testing.T) {
	t.Parallel()
	ocClient := hc.New(stubRunner{stdout: "18.0K (2%) · $0.00"})
	gotOC := Probe(context.Background(), ocClient, "t1", "oc", 150000)
	if gotOC.State != "ok" || gotOC.Tokens != 18000 || gotOC.Harness != "opencode" {
		t.Fatalf("unexpected oc probe: %+v", gotOC)
	}

	gotAgy := Probe(context.Background(), ocClient, "t2", "agy", 150000)
	if gotAgy.State != "unknown" || gotAgy.HasTokens || gotAgy.NeedsCycle {
		t.Fatalf("unexpected agy probe: %+v", gotAgy)
	}
}
