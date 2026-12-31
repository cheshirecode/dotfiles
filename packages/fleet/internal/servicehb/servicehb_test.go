package servicehb

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCheckHeartbeatAbsent(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)

	st := CheckHeartbeat(dir, "mail-relay", 30*time.Second, now)
	if st.State != StateAbsent {
		t.Fatalf("State = %q, want %q (err=%v)", st.State, StateAbsent, st.Err)
	}
	if st.Err != nil {
		t.Fatalf("unexpected Err for absent heartbeat: %v", st.Err)
	}
}

func TestRecordAndCheckHeartbeatOKAndStale(t *testing.T) {
	dir := t.TempDir()
	t0 := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)

	if err := RecordHeartbeat(dir, "queue-drain", t0); err != nil {
		t.Fatalf("RecordHeartbeat: %v", err)
	}

	// Exact boundary (age == maxAge) is ok.
	okStatus := CheckHeartbeat(dir, "queue-drain", 30*time.Second, t0.Add(30*time.Second))
	if okStatus.State != StateOK {
		t.Fatalf("boundary State = %q, want %q (age=%v, err=%v)", okStatus.State, StateOK, okStatus.Age, okStatus.Err)
	}
	if okStatus.Age != 30*time.Second {
		t.Fatalf("Age = %v, want %v", okStatus.Age, 30*time.Second)
	}
	if !okStatus.UpdatedAt.Equal(t0) {
		t.Fatalf("UpdatedAt = %v, want %v", okStatus.UpdatedAt, t0)
	}

	// Past maxAge is stale.
	staleStatus := CheckHeartbeat(dir, "queue-drain", 30*time.Second, t0.Add(31*time.Second))
	if staleStatus.State != StateStale {
		t.Fatalf("stale State = %q, want %q (age=%v, err=%v)", staleStatus.State, StateStale, staleStatus.Age, staleStatus.Err)
	}
	if staleStatus.Age != 31*time.Second {
		t.Fatalf("Age = %v, want %v", staleStatus.Age, 31*time.Second)
	}
}

func TestCheckHeartbeatUnknownCases(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	hbDir := Dir(dir)
	if err := os.MkdirAll(hbDir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	tests := []struct {
		name    string
		service string
		content string
		maxAge  time.Duration
	}{
		{
			name:    "corrupt JSON",
			service: "corrupt",
			content: "{not valid json",
			maxAge:  30 * time.Second,
		},
		{
			name:    "missing updated_at",
			service: "missing-ts",
			content: `{"service":"missing-ts"}`,
			maxAge:  30 * time.Second,
		},
		{
			name:    "mismatched service name",
			service: "expected",
			content: `{"service":"other","updated_at":"2026-12-31T12:00:00Z"}`,
			maxAge:  30 * time.Second,
		},
		{
			name:    "invalid service name traversal",
			service: "../escape",
			maxAge:  30 * time.Second,
		},
		{
			name:    "non-positive maxAge",
			service: "zero-age",
			maxAge:  0,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.content != "" {
				p := filepath.Join(hbDir, tc.service+".json")
				if err := os.WriteFile(p, []byte(tc.content), 0o600); err != nil {
					t.Fatalf("write fixture: %v", err)
				}
			}
			st := CheckHeartbeat(dir, tc.service, tc.maxAge, now)
			if st.State != StateUnknown {
				t.Fatalf("State = %q, want %q (err=%v)", st.State, StateUnknown, st.Err)
			}
			if st.Err == nil {
				t.Fatalf("expected non-nil Err for unknown state")
			}
		})
	}
}

func TestRecordHeartbeatInvalidArgs(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)

	if err := RecordHeartbeat("", "keeper", now); !errors.Is(err, ErrInvalidStateDir) {
		t.Fatalf("empty stateDir err = %v, want %v", err, ErrInvalidStateDir)
	}
	if err := RecordHeartbeat(t.TempDir(), "../bad", now); !errors.Is(err, ErrInvalidService) {
		t.Fatalf("bad service err = %v, want %v", err, ErrInvalidService)
	}
}

func TestRecordHeartbeatAtomicOverwrite(t *testing.T) {
	dir := t.TempDir()
	t0 := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	t1 := t0.Add(2 * time.Minute)

	if err := RecordHeartbeat(dir, "keeper", t0); err != nil {
		t.Fatalf("first RecordHeartbeat: %v", err)
	}
	if err := RecordHeartbeat(dir, "keeper", t1); err != nil {
		t.Fatalf("second RecordHeartbeat: %v", err)
	}

	st := CheckHeartbeat(dir, "keeper", 30*time.Second, t1.Add(10*time.Second))
	if st.State != StateOK {
		t.Fatalf("State = %q, want %q (err=%v)", st.State, StateOK, st.Err)
	}
	if !st.UpdatedAt.Equal(t1) {
		t.Fatalf("UpdatedAt = %v, want %v", st.UpdatedAt, t1)
	}

	// Ensure no leftover temp files remain in the heartbeats directory.
	entries, err := os.ReadDir(Dir(dir))
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "keeper.json" {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("unexpected heartbeats dir entries: %v", names)
	}

	info, err := os.Stat(filepath.Join(Dir(dir), "keeper.json"))
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("perm = %o, want 600", perm)
	}
}
