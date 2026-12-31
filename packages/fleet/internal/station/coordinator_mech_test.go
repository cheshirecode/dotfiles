package station

import "testing"

func TestEligibleAutoClose(t *testing.T) {
	t.Parallel()

	children := []ChildCloseCandidate{
		{
			Addr:          "tDone1",
			Name:          "fl1-coder-1",
			ParentLineage: "lin-orch",
			State:         "exited",
			Status:        "done",
			Reported:      true,
			KeepHeld:      false,
		},
		{
			Addr:          " tDone2 ",
			Name:          "fl1-coder-2",
			ParentLineage: " lin-orch ",
			State:         "FINISHED",
			Reported:      true,
			KeepHeld:      false,
		},
		// Duplicate address must emit only once.
		{
			Addr:          "tDone1",
			Name:          "fl1-coder-1-dup",
			ParentLineage: "lin-orch",
			State:         "exited",
			Reported:      true,
		},
		// Unreported finished child must be skipped.
		{
			Addr:          "tUnreported",
			Name:          "fl1-coder-3",
			ParentLineage: "lin-orch",
			State:         "exited",
			Reported:      false,
		},
		// Live child must be skipped even when reported and done.
		{
			Addr:          "tLive",
			Name:          "fl1-coder-4",
			ParentLineage: "lin-orch",
			State:         "live",
			Status:        "done",
			Reported:      true,
		},
		// Empty and unknown states fail closed.
		{
			Addr:     "tEmptyState",
			State:    "",
			Reported: true,
		},
		{
			Addr:     "tUnknownState",
			State:    "unknown",
			Reported: true,
		},
		// Already closed or absent states do not need auto-close.
		{
			Addr:     "tClosed",
			State:    "closed",
			Reported: true,
		},
		{
			Addr:     "tAbsent",
			State:    "absent",
			Reported: true,
		},
		// Keep-held finished reported child must be skipped.
		{
			Addr:          "tKeepHeld",
			Name:          "fl1-coder-5",
			ParentLineage: "lin-orch",
			State:         "exited",
			Reported:      true,
			KeepHeld:      true,
		},
		// Empty address must be skipped.
		{
			Addr:     "   ",
			State:    "exited",
			Reported: true,
		},
	}

	got := EligibleAutoClose(children)
	if len(got) != 2 {
		t.Fatalf("EligibleAutoClose() returned %d decisions (%+v), want 2", len(got), got)
	}
	if got[0].Addr != "tDone1" || got[0].Name != "fl1-coder-1" || got[0].ParentLineage != "lin-orch" || got[0].Reason != "child exited reported" {
		t.Fatalf("decisions[0] = %+v, want tDone1 exited reported", got[0])
	}
	if got[1].Addr != "tDone2" || got[1].Name != "fl1-coder-2" || got[1].ParentLineage != "lin-orch" || got[1].Reason != "child finished reported" {
		t.Fatalf("decisions[1] = %+v, want tDone2 finished reported", got[1])
	}
}

func TestEligibleAutoClose_EmptyInput(t *testing.T) {
	t.Parallel()

	if got := EligibleAutoClose(nil); len(got) != 0 {
		t.Fatalf("EligibleAutoClose(nil) = %+v, want empty", got)
	}
}

func TestFindOrphanedAsks(t *testing.T) {
	t.Parallel()

	asks := []AskEntry{
		{ID: "ask-live", TargetAddr: "tLive", SenderAddr: "tOrch"},
		{ID: "ask-gone", TargetAddr: "tGone", SenderAddr: "tOrch"},
		{ID: "ask-false", TargetAddr: " tFalse ", SenderAddr: " tOrch "},
		{ID: "ask-empty-target", TargetAddr: "  ", SenderAddr: "tOrch"},
	}
	live := map[string]bool{
		"tLive":  true,
		"tFalse": false,
	}

	got := FindOrphanedAsks(asks, live)
	if len(got) != 2 {
		t.Fatalf("FindOrphanedAsks() returned %d entries (%+v), want 2", len(got), got)
	}
	if got[0].ID != "ask-gone" || got[0].TargetAddr != "tGone" || got[0].SenderAddr != "tOrch" || got[0].Reason != "target terminal not live" {
		t.Fatalf("orphaned[0] = %+v, want ask-gone", got[0])
	}
	if got[1].ID != "ask-false" || got[1].TargetAddr != "tFalse" || got[1].SenderAddr != "tOrch" || got[1].Reason != "target terminal not live" {
		t.Fatalf("orphaned[1] = %+v, want ask-false", got[1])
	}
}

func TestFindOrphanedAsks_NilLiveMap(t *testing.T) {
	t.Parallel()

	asks := []AskEntry{
		{ID: "ask-1", TargetAddr: "t1", SenderAddr: "tOrch"},
		{ID: "ask-empty", TargetAddr: "", SenderAddr: "tOrch"},
	}
	got := FindOrphanedAsks(asks, nil)
	if len(got) != 1 || got[0].ID != "ask-1" || got[0].TargetAddr != "t1" {
		t.Fatalf("FindOrphanedAsks(nil) = %+v, want single ask-1", got)
	}
}
