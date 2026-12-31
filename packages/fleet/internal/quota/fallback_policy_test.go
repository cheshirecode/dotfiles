package quota

import "testing"

func TestShouldRetainExhausted(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name             string
		currentExhausted bool
		isPinned         bool
		altHasSnapshot   bool
		wantRetain       bool
		wantReason       string
	}{
		{
			name:             "not exhausted unpinned without alt snapshot",
			currentExhausted: false,
			isPinned:         false,
			altHasSnapshot:   false,
			wantRetain:       true,
			wantReason:       "current_not_exhausted",
		},
		{
			name:             "not exhausted unpinned with alt snapshot",
			currentExhausted: false,
			isPinned:         false,
			altHasSnapshot:   true,
			wantRetain:       true,
			wantReason:       "current_not_exhausted",
		},
		{
			name:             "not exhausted pinned with alt snapshot",
			currentExhausted: false,
			isPinned:         true,
			altHasSnapshot:   true,
			wantRetain:       true,
			wantReason:       "current_not_exhausted",
		},
		{
			name:             "not exhausted pinned without alt snapshot",
			currentExhausted: false,
			isPinned:         true,
			altHasSnapshot:   false,
			wantRetain:       true,
			wantReason:       "current_not_exhausted",
		},
		{
			name:             "exhausted pinned without alt snapshot",
			currentExhausted: true,
			isPinned:         true,
			altHasSnapshot:   false,
			wantRetain:       true,
			wantReason:       "pinned_route",
		},
		{
			name:             "exhausted pinned with alt snapshot",
			currentExhausted: true,
			isPinned:         true,
			altHasSnapshot:   true,
			wantRetain:       true,
			wantReason:       "pinned_route",
		},
		{
			name:             "exhausted unpinned without alt snapshot",
			currentExhausted: true,
			isPinned:         false,
			altHasSnapshot:   false,
			wantRetain:       true,
			wantReason:       "no_alt_snapshot",
		},
		{
			name:             "exhausted unpinned with alt snapshot",
			currentExhausted: true,
			isPinned:         false,
			altHasSnapshot:   true,
			wantRetain:       false,
			wantReason:       "alt_has_snapshot",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			gotRetain, gotReason := ShouldRetainExhausted(
				tc.currentExhausted,
				tc.isPinned,
				tc.altHasSnapshot,
			)
			if gotRetain != tc.wantRetain || gotReason != tc.wantReason {
				t.Fatalf(
					"ShouldRetainExhausted(%v, %v, %v) = (%v, %q), want (%v, %q)",
					tc.currentExhausted, tc.isPinned, tc.altHasSnapshot,
					gotRetain, gotReason, tc.wantRetain, tc.wantReason,
				)
			}
		})
	}
}

func TestCanAutoHandback(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name              string
		hasRecoverySignal bool
		recovered         bool
		wantAllow         bool
		wantReason        string
	}{
		{
			name:              "no recovery signal and not recovered",
			hasRecoverySignal: false,
			recovered:         false,
			wantAllow:         false,
			wantReason:        "no_recovery_signal",
		},
		{
			name:              "no recovery signal even when recovered true",
			hasRecoverySignal: false,
			recovered:         true,
			wantAllow:         false,
			wantReason:        "no_recovery_signal",
		},
		{
			name:              "recovery signal present but not recovered",
			hasRecoverySignal: true,
			recovered:         false,
			wantAllow:         false,
			wantReason:        "not_recovered",
		},
		{
			name:              "recovery signal present and recovered",
			hasRecoverySignal: true,
			recovered:         true,
			wantAllow:         true,
			wantReason:        "recovered",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			gotAllow, gotReason := CanAutoHandback(tc.hasRecoverySignal, tc.recovered)
			if gotAllow != tc.wantAllow || gotReason != tc.wantReason {
				t.Fatalf(
					"CanAutoHandback(%v, %v) = (%v, %q), want (%v, %q)",
					tc.hasRecoverySignal, tc.recovered,
					gotAllow, gotReason, tc.wantAllow, tc.wantReason,
				)
			}
		})
	}
}
