package lineage

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSanitizeID(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		input   string
		want    string
		wantErr bool
	}{
		{name: "simple fleet name", input: "fl0-coder-1", want: "fl0-coder-1"},
		{name: "underscores and dots", input: "lin_42.v1", want: "lin_42.v1"},
		{name: "trims surrounding whitespace", input: "  lin-1  ", want: "lin-1"},
		{name: "empty rejected", input: "", wantErr: true},
		{name: "whitespace only rejected", input: "   ", wantErr: true},
		{name: "dot rejected", input: ".", wantErr: true},
		{name: "dotdot rejected", input: "..", wantErr: true},
		{name: "path traversal slash rejected", input: "../escape", wantErr: true},
		{name: "nested slash rejected", input: "a/b", wantErr: true},
		{name: "backslash rejected", input: `a\b`, wantErr: true},
		{name: "embedded dotdot rejected", input: "a..b", wantErr: true},
		{name: "space inside rejected", input: "lin 1", wantErr: true},
		{name: "null byte rejected", input: "lin\x001", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := SanitizeID(tc.input)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("SanitizeID(%q) = %q, want error", tc.input, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("SanitizeID(%q) unexpected error: %v", tc.input, err)
			}
			if got != tc.want {
				t.Fatalf("SanitizeID(%q) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}

func TestLock_ContentionAndRelease(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()

	unlock1, err := Lock(stateDir, "lin-race-1")
	if err != nil {
		t.Fatalf("first Lock() error: %v", err)
	}

	// Second non-blocking lock on same lineage must fail with ErrLocked.
	unlock2, err := Lock(stateDir, "lin-race-1")
	if err == nil {
		unlock2()
		t.Fatalf("expected second Lock() to fail under contention")
	}
	if !errors.Is(err, ErrLocked) {
		t.Fatalf("second Lock() err = %v, want ErrLocked", err)
	}

	// A different lineage ID can still lock concurrently.
	unlockOther, err := Lock(stateDir, "lin-race-2")
	if err != nil {
		unlock1()
		t.Fatalf("Lock() on distinct lineage failed: %v", err)
	}
	unlockOther()

	// Releasing first lock allows re-acquisition.
	unlock1()
	unlock1() // idempotent

	unlock3, err := Lock(stateDir, "lin-race-1")
	if err != nil {
		t.Fatalf("Lock() after release failed: %v", err)
	}
	unlock3()
}

func TestRecordCycle_AppendsAtomically(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()

	first := CycleEntry{
		OldAddress: "t1",
		NewAddress: "t2",
		Reason:     "threshold",
		Tokens:     152000,
		Timestamp:  "2026-12-23T20:00:00Z",
		Worktree:   "/tmp/wt-1",
	}
	second := CycleEntry{
		OldAddress: "t2",
		NewAddress: "t3",
		Reason:     "forced",
		Tokens:     0,
		Worktree:   "/tmp/wt-1",
	}

	if err := RecordCycle(stateDir, "lin-42", first); err != nil {
		t.Fatalf("RecordCycle(first) error: %v", err)
	}
	if err := RecordCycle(stateDir, "lin-42", second); err != nil {
		t.Fatalf("RecordCycle(second) error: %v", err)
	}

	entries, err := ReadHistory(stateDir, "lin-42")
	if err != nil {
		t.Fatalf("ReadHistory() error: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("got %d entries, want 2", len(entries))
	}
	if entries[0] != first {
		t.Errorf("entries[0] = %+v, want %+v", entries[0], first)
	}
	if entries[1].OldAddress != "t2" || entries[1].NewAddress != "t3" || entries[1].Reason != "forced" || entries[1].Timestamp == "" {
		t.Errorf("unexpected entries[1]: %+v", entries[1])
	}

	// Ensure no stray .tmp files were left behind.
	dirEntries, err := os.ReadDir(filepath.Join(stateDir, "lineage"))
	if err != nil {
		t.Fatalf("readdir lineage: %v", err)
	}
	for _, de := range dirEntries {
		if strings.HasSuffix(de.Name(), ".tmp") {
			t.Errorf("leftover temp file %q", de.Name())
		}
	}
}

func TestRetiredAddresses(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()

	// Missing history returns empty map, no error.
	missing, err := RetiredAddresses(stateDir, "lin-absent")
	if err != nil {
		t.Fatalf("RetiredAddresses(absent) error: %v", err)
	}
	if len(missing) != 0 {
		t.Fatalf("RetiredAddresses(absent) = %v, want empty map", missing)
	}

	// Recorded entries return all non-empty OldAddress values.
	for _, entry := range []CycleEntry{
		{OldAddress: "t1", NewAddress: "t2", Reason: "threshold"},
		{OldAddress: "  ", NewAddress: "t3", Reason: "forced"},
		{OldAddress: "t2", NewAddress: "t4", Reason: "threshold"},
	} {
		if err := RecordCycle(stateDir, "lin-ret", entry); err != nil {
			t.Fatalf("RecordCycle(%+v) error: %v", entry, err)
		}
	}

	got, err := RetiredAddresses(stateDir, "lin-ret")
	if err != nil {
		t.Fatalf("RetiredAddresses(lin-ret) error: %v", err)
	}
	if len(got) != 2 || !got["t1"] || !got["t2"] {
		t.Fatalf("RetiredAddresses(lin-ret) = %v, want {t1:true, t2:true}", got)
	}
}

func TestMoveStaleLocks(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()

	// Missing directory returns (nil, nil).
	moved, err := MoveStaleLocks(stateDir)
	if err != nil {
		t.Fatalf("MoveStaleLocks(missing dir) unexpected error: %v", err)
	}
	if moved != nil {
		t.Fatalf("MoveStaleLocks(missing dir) = %v, want nil", moved)
	}

	// Create an actively held lock and an unheld stale lock.
	unlockHeld, err := Lock(stateDir, "lin-held")
	if err != nil {
		t.Fatalf("Lock(lin-held) error: %v", err)
	}
	defer unlockHeld()

	unlockStale, err := Lock(stateDir, "lin-stale")
	if err != nil {
		t.Fatalf("Lock(lin-stale) error: %v", err)
	}
	unlockStale()

	moved, err = MoveStaleLocks(stateDir)
	if err != nil {
		t.Fatalf("MoveStaleLocks() error: %v", err)
	}
	if len(moved) != 1 {
		t.Fatalf("moved = %v, want 1 file", moved)
	}
	if !strings.Contains(filepath.ToSlash(moved[0]), "/lineage/stale/lin-stale.lock.") {
		t.Errorf("moved[0] = %q, want under /lineage/stale/lin-stale.lock.*", moved[0])
	}
	if _, err := os.Stat(moved[0]); err != nil {
		t.Errorf("moved destination missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(stateDir, "lineage", "lin-stale.lock")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("stale lock should have been moved aside, stat err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(stateDir, "lineage", "lin-held.lock")); err != nil {
		t.Errorf("held lock must stay untouched, stat err = %v", err)
	}
}
