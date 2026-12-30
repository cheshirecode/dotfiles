package bridge

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestWriteAndRead_CapEnforcement(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()

	// Format header first to measure exact overhead for boundary tests.
	header := Format("lin-exact", "slug-1", "abc123", "", fixedTime())
	remaining := MaxBytes - len(header) - 2 // "\n" before body + "\n" after body
	if remaining <= 0 {
		t.Fatalf("unexpected header length %d >= %d", len(header), MaxBytes)
	}

	// Exact 3072 bytes via WriteRaw succeeds.
	exact := strings.Repeat("a", MaxBytes)
	n, err := WriteRaw(stateDir, "lin-exact-raw", exact)
	if err != nil {
		t.Fatalf("WriteRaw(3072) error: %v", err)
	}
	if n != MaxBytes {
		t.Fatalf("WriteRaw(3072) byteCount = %d, want %d", n, MaxBytes)
	}
	got, gotLen, err := Read(stateDir, "lin-exact-raw")
	if err != nil {
		t.Fatalf("Read(lin-exact-raw) error: %v", err)
	}
	if gotLen != MaxBytes || got != exact {
		t.Fatalf("Read(lin-exact-raw) len=%d, want %d", gotLen, MaxBytes)
	}

	// 3073 bytes fails with ErrTooLarge and writes nothing.
	over := strings.Repeat("b", MaxBytes+1)
	overLen, err := WriteRaw(stateDir, "lin-over", over)
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("WriteRaw(3073) err = %v, want ErrTooLarge", err)
	}
	if overLen != MaxBytes+1 {
		t.Fatalf("WriteRaw(3073) byteCount = %d, want %d", overLen, MaxBytes+1)
	}
	if _, _, err := Read(stateDir, "lin-over"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Read(lin-over) err = %v, want os.ErrNotExist (must write nothing)", err)
	}

	// Write with header + body succeeds under cap and fails over cap.
	n, err = Write(stateDir, "lin-hdr", "fleet-work", "deadbeef", "next: run tests")
	if err != nil {
		t.Fatalf("Write(lin-hdr) error: %v", err)
	}
	if n <= 0 || n > MaxBytes {
		t.Fatalf("Write(lin-hdr) bytes = %d, want 1..%d", n, MaxBytes)
	}
	content, readLen, err := Read(stateDir, "lin-hdr")
	if err != nil {
		t.Fatalf("Read(lin-hdr) error: %v", err)
	}
	if readLen != n || !strings.Contains(content, "worklog: fleet-work") || !strings.Contains(content, "next: run tests") {
		t.Fatalf("Read(lin-hdr) unexpected content: %q", content)
	}

	// Over-cap Write must not overwrite an existing valid note.
	if _, err := Write(stateDir, "lin-hdr", "fleet-work", "deadbeef", strings.Repeat("x", MaxBytes)); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("Write(over-cap) err = %v, want ErrTooLarge", err)
	}
	stillThere, stillLen, err := Read(stateDir, "lin-hdr")
	if err != nil || stillLen != readLen || stillThere != content {
		t.Fatalf("existing note modified on failed over-cap write: len=%d err=%v", stillLen, err)
	}
}

func TestPath_RejectsTraversal(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	cases := []string{"", ".", "..", "../escape", "a/b", `a\b`, "a:b", "bad\x00id"}
	for _, tc := range cases {
		if _, err := Path(stateDir, tc); err == nil {
			t.Fatalf("Path(%q) succeeded, want error", tc)
		}
	}
}

func TestCheckFile_FourStates(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	okFile := filepath.Join(dir, "ok.md")
	if err := os.WriteFile(okFile, []byte("small"), 0o600); err != nil {
		t.Fatal(err)
	}
	overFile := filepath.Join(dir, "over.md")
	if err := os.WriteFile(overFile, []byte(strings.Repeat("z", MaxBytes+10)), 0o600); err != nil {
		t.Fatal(err)
	}
	absentFile := filepath.Join(dir, "missing.md")

	tests := []struct {
		name      string
		path      string
		wantState string
		wantBytes int
	}{
		{"ok", okFile, StateOK, 5},
		{"over-cap", overFile, StateOverCap, MaxBytes + 10},
		{"absent", absentFile, StateAbsent, 0},
		{"unknown-dir", dir, StateUnknown, 0},
		{"unknown-empty", "", StateUnknown, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := CheckFile(tc.path, MaxBytes)
			if got.State != tc.wantState || got.ByteCount != tc.wantBytes || got.MaxBytes != MaxBytes {
				t.Fatalf("CheckFile(%q) = %+v, want state=%s bytes=%d max=%d", tc.path, got, tc.wantState, tc.wantBytes, MaxBytes)
			}
		})
	}
}

func TestCheckAll(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	// Absent dir returns empty slice, nil error.
	empty, err := CheckAll(stateDir, MaxBytes)
	if err != nil || len(empty) != 0 {
		t.Fatalf("CheckAll(empty) = %+v, err=%v", empty, err)
	}

	if _, err := WriteRaw(stateDir, "lin-a", "hello"); err != nil {
		t.Fatal(err)
	}
	pOver, err := Path(stateDir, "lin-b")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pOver, []byte(strings.Repeat("q", MaxBytes+5)), 0o600); err != nil {
		t.Fatal(err)
	}

	res, err := CheckAll(stateDir, MaxBytes)
	if err != nil {
		t.Fatalf("CheckAll error: %v", err)
	}
	if len(res) != 2 {
		t.Fatalf("CheckAll len = %d, want 2", len(res))
	}
	if res[0].Lineage != "lin-a" || res[0].State != StateOK || res[0].ByteCount != 5 {
		t.Fatalf("res[0] = %+v", res[0])
	}
	if res[1].Lineage != "lin-b" || res[1].State != StateOverCap || res[1].ByteCount != MaxBytes+5 {
		t.Fatalf("res[1] = %+v", res[1])
	}
}

func TestWrite_ConcurrentFlockSafety(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	var wg sync.WaitGroup
	errs := make(chan error, 12)
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_, err := Write(stateDir, "lin-concurrent", "wl", "head", fmt.Sprintf("writer-%d", idx))
			if err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent Write failed: %v", err)
	}
	content, n, err := Read(stateDir, "lin-concurrent")
	if err != nil || n == 0 || !strings.Contains(content, "writer-") {
		t.Fatalf("post-concurrency Read = (len=%d, err=%v, content=%q)", n, err, content)
	}
}

func fixedTime() time.Time {
	return time.Date(2026, 12, 23, 15, 0, 0, 0, time.UTC)
}

// ---- ReadRedacted: respawn copies never propagate secrets (ADR-0017 item 4) ----

func TestReadRedacted_RemovesSecretValues(t *testing.T) {
	t.Setenv("FLEET_TEST_SECRET", "supersecretvalue123")
	stateDir := t.TempDir()
	body := "handoff: deploy with supersecretvalue123, then echo $FLEET_TEST_SECRET for status"
	if _, err := WriteRaw(stateDir, "lin-red", body); err != nil {
		t.Fatalf("WriteRaw: %v", err)
	}
	got, n, err := ReadRedacted(stateDir, "lin-red")
	if err != nil {
		t.Fatalf("ReadRedacted: %v", err)
	}
	if strings.Contains(got, "supersecretvalue123") {
		t.Fatalf("ReadRedacted() leaked the secret value: %q", got)
	}
	for _, want := range []string{
		"[REDACTED:FLEET_TEST_SECRET]",
		"[REDACTED-ENV-REF:FLEET_TEST_SECRET]",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("ReadRedacted() missing %q: %q", want, got)
		}
	}
	if n != len(got) {
		t.Fatalf("n = %d, want len %d", n, len(got))
	}
	// Redaction is for the copy: the stored note itself stays untouched.
	stored, _, err := Read(stateDir, "lin-red")
	if err != nil {
		t.Fatalf("Read after ReadRedacted: %v", err)
	}
	if !strings.Contains(stored, "supersecretvalue123") {
		t.Fatalf("stored note was rewritten in place: %q", stored)
	}
}

func TestReadRedacted_AbsentNote(t *testing.T) {
	t.Parallel()
	if _, _, err := ReadRedacted(t.TempDir(), "lin-absent"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("err = %v, want os.ErrNotExist", err)
	}
}

// TestCheckFile_SoftWarnNearCapBoundary (ADR-0011 §3-4): the 80% soft
// warning boundary sits at exactly 2,457 B for the 3,072 B cap. ok-state
// files at or above the threshold carry NearCap; over-cap files do not
// double-flag; absent/unknown stay false.
func TestCheckFile_SoftWarnNearCapBoundary(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if SoftWarnBytes != 2457 {
		t.Fatalf("SoftWarnBytes = %d, want 2457 (80%% of %d)", SoftWarnBytes, MaxBytes)
	}
	if got := SoftWarnLimit(0); got != SoftWarnBytes {
		t.Fatalf("SoftWarnLimit(0) = %d, want SoftWarnBytes", got)
	}
	if got := SoftWarnLimit(1000); got != 800 {
		t.Fatalf("SoftWarnLimit(1000) = %d, want 800", got)
	}
	if !IsNearCap(2457, MaxBytes) || IsNearCap(2456, MaxBytes) {
		t.Fatalf("IsNearCap boundary wrong at 2456/2457")
	}
	if IsNearCap(3073, MaxBytes) {
		t.Fatalf("over-cap file must not report near-cap")
	}

	write := func(name string, size int) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, bytes.Repeat([]byte("a"), size), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
		return p
	}

	tests := []struct {
		name     string
		path     string
		size     int
		wantNear bool
		want     string
	}{
		{name: "2456B just below threshold", size: 2456, wantNear: false, want: StateOK},
		{name: "2457B at threshold", size: 2457, wantNear: true, want: StateOK},
		{name: "3072B at cap", size: 3072, wantNear: true, want: StateOK},
		{name: "3073B over cap", size: 3073, wantNear: false, want: StateOverCap},
		{name: "missing file", path: filepath.Join(dir, "absent.md"), wantNear: false, want: StateAbsent},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := tc.path
			if path == "" {
				path = write(fmt.Sprintf("n%d.md", tc.size), tc.size)
			}
			res := CheckFile(path, MaxBytes)
			if res.State != tc.want {
				t.Fatalf("state = %q, want %q", res.State, tc.want)
			}
			if res.NearCap != tc.wantNear {
				t.Fatalf("NearCap = %t, want %t (bytes=%d)", res.NearCap, tc.wantNear, res.ByteCount)
			}
		})
	}
}
