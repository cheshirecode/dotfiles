// Package bridge manages per-lineage respawn handoff notes with a hard 3 KiB cap (ADR-0011).
package bridge

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/cheshirecode/fleet/internal/hooks"
	"github.com/cheshirecode/fleet/internal/lineage"
)

// MaxBytes is the hard ceiling (exact 3 KiB) on bridge notes and startup memory files.
const MaxBytes = 3072

// SoftWarnBytes is the 80% soft-warning threshold (ADR-0011 §3-4): notes at or
// above this size warn non-fatally while the hard cap stays unchanged.
const SoftWarnBytes = (MaxBytes * 80) / 100

// Four-state diagnostic values reported by CheckFile and CheckAll.
const (
	StateOK      = "ok"
	StateOverCap = "over-cap"
	StateAbsent  = "absent"
	StateUnknown = "unknown"
)

// ErrTooLarge is returned by Write when the formatted bridge note exceeds MaxBytes.
var ErrTooLarge = errors.New("bridge note exceeds max bytes")

// CheckResult holds a four-state byte-budget diagnostic for one file.
type CheckResult struct {
	Path      string `json:"path"`
	Lineage   string `json:"lineage,omitempty"`
	State     string `json:"state"`
	ByteCount int    `json:"bytes"`
	MaxBytes  int    `json:"max_bytes"`
	NearCap   bool   `json:"near_cap,omitempty"`
	Detail    string `json:"detail,omitempty"`
}

// SoftWarnLimit returns the 80% soft-warning threshold for maxBytes
// (SoftWarnBytes when maxBytes <= 0).
func SoftWarnLimit(maxBytes int) int {
	if maxBytes <= 0 {
		maxBytes = MaxBytes
	}
	return (maxBytes * 80) / 100
}

// IsNearCap reports whether byteCount sits at or above the 80% soft-warning
// threshold without exceeding maxBytes; an over-cap file stays over-cap
// rather than double-flagged as near-cap.
func IsNearCap(byteCount, maxBytes int) bool {
	if maxBytes <= 0 {
		maxBytes = MaxBytes
	}
	return byteCount >= SoftWarnLimit(maxBytes) && byteCount <= maxBytes
}

// Dir returns <stateDir>/bridge.
func Dir(stateDir string) (string, error) {
	if strings.TrimSpace(stateDir) == "" {
		return "", errors.New("bridge: empty state dir")
	}
	return filepath.Join(stateDir, "bridge"), nil
}

// Path returns <stateDir>/bridge/<sanitized-lineage>.md.
func Path(stateDir, lineageID string) (string, error) {
	dir, err := Dir(stateDir)
	if err != nil {
		return "", err
	}
	id, err := lineage.SanitizeID(lineageID)
	if err != nil {
		return "", fmt.Errorf("bridge: %w", err)
	}
	return filepath.Join(dir, id+".md"), nil
}

// Format renders the compact markdown header and body for a bridge note.
func Format(lineageID, worklogSlug, gitHead, body string, updated time.Time) string {
	var b strings.Builder
	b.WriteString("# Bridge: ")
	b.WriteString(strings.TrimSpace(lineageID))
	b.WriteString("\n\n")
	if slug := strings.TrimSpace(worklogSlug); slug != "" {
		b.WriteString("- worklog: ")
		b.WriteString(slug)
		b.WriteString("\n")
	}
	if head := strings.TrimSpace(gitHead); head != "" {
		b.WriteString("- git_head: ")
		b.WriteString(head)
		b.WriteString("\n")
	}
	if updated.IsZero() {
		updated = time.Now().UTC()
	} else {
		updated = updated.UTC()
	}
	b.WriteString("- updated: ")
	b.WriteString(updated.Format(time.RFC3339))
	b.WriteString("\n")
	trimmedBody := strings.TrimSpace(body)
	if trimmedBody != "" {
		b.WriteString("\n")
		b.WriteString(trimmedBody)
		b.WriteString("\n")
	}
	return b.String()
}

// Write formats and atomically writes a bridge note under flock.
// If the formatted content exceeds MaxBytes, it returns (len, ErrTooLarge) and writes nothing.
func Write(stateDir, lineageID, worklogSlug, gitHead, body string) (int, error) {
	return writeFormatted(stateDir, lineageID, Format(lineageID, worklogSlug, gitHead, body, time.Now().UTC()))
}

// WriteRaw atomically writes raw content under flock without altering it.
// If len(content) exceeds MaxBytes, it returns (len, ErrTooLarge) and writes nothing.
func WriteRaw(stateDir, lineageID, content string) (int, error) {
	return writeFormatted(stateDir, lineageID, content)
}

func writeFormatted(stateDir, lineageID, content string) (int, error) {
	target, err := Path(stateDir, lineageID)
	if err != nil {
		return 0, err
	}
	byteLen := len(content)
	if byteLen > MaxBytes {
		return byteLen, fmt.Errorf("bridge: %w (%d > %d)", ErrTooLarge, byteLen, MaxBytes)
	}

	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return 0, fmt.Errorf("bridge: create dir %s: %w", dir, err)
	}

	id, _ := lineage.SanitizeID(lineageID)
	lockPath := filepath.Join(dir, id+".lock")
	lockFile, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return 0, fmt.Errorf("bridge: open lock %s: %w", lockPath, err)
	}
	defer func() { _ = lockFile.Close() }()

	if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX); err != nil {
		return 0, fmt.Errorf("bridge: flock %s: %w", lockPath, err)
	}
	defer func() { _ = syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN) }()

	tmp, err := os.CreateTemp(dir, id+".*.tmp")
	if err != nil {
		return 0, fmt.Errorf("bridge: create temp: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmp.WriteString(content); err != nil {
		_ = tmp.Close()
		return 0, fmt.Errorf("bridge: write temp: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return 0, fmt.Errorf("bridge: sync temp: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return 0, fmt.Errorf("bridge: close temp: %w", err)
	}
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		return 0, fmt.Errorf("bridge: chmod temp: %w", err)
	}
	if err := os.Rename(tmpPath, target); err != nil {
		return 0, fmt.Errorf("bridge: rename %s: %w", target, err)
	}
	cleanup = false
	return byteLen, nil
}

// Read returns the bridge note content and exact byte count for lineageID.
// When the note does not exist, os.ErrNotExist is returned.
func Read(stateDir, lineageID string) (string, int, error) {
	target, err := Path(stateDir, lineageID)
	if err != nil {
		return "", 0, err
	}
	data, err := os.ReadFile(target)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", 0, os.ErrNotExist
		}
		return "", 0, fmt.Errorf("bridge: read %s: %w", target, err)
	}
	return string(data), len(data), nil
}

// ReadRedacted returns the bridge note for lineageID with secret-boundary
// matches redacted (hooks.RedactSecrets, ADR-0017 item 4), so a respawn that
// copies a note or handoff never propagates a secret value. Redaction is
// deterministic and never prints a matched literal. The stored note itself is
// untouched; the returned byte count reflects the redacted content. When the
// note does not exist, os.ErrNotExist is returned.
func ReadRedacted(stateDir, lineageID string) (string, int, error) {
	content, _, err := Read(stateDir, lineageID)
	if err != nil {
		return "", 0, err
	}
	redacted := hooks.RedactSecrets(content)
	return redacted, len(redacted), nil
}

// CheckFile returns a four-state byte-budget diagnostic for path.
func CheckFile(path string, maxBytes int) CheckResult {
	if maxBytes <= 0 {
		maxBytes = MaxBytes
	}
	res := CheckResult{
		Path:     path,
		MaxBytes: maxBytes,
	}
	if strings.TrimSpace(path) == "" {
		res.State = StateUnknown
		res.Detail = "empty path"
		return res
	}
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			res.State = StateAbsent
			res.Detail = "file not found"
			return res
		}
		res.State = StateUnknown
		res.Detail = err.Error()
		return res
	}
	if info.IsDir() {
		res.State = StateUnknown
		res.Detail = "path is a directory"
		return res
	}
	res.ByteCount = int(info.Size())
	if res.ByteCount > maxBytes {
		res.State = StateOverCap
		res.Detail = fmt.Sprintf("exceeds %d-byte cap by %d bytes", maxBytes, res.ByteCount-maxBytes)
		return res
	}
	res.State = StateOK
	res.NearCap = IsNearCap(res.ByteCount, maxBytes)
	return res
}

// CheckAll inspects all *.md files under <stateDir>/bridge/.
// A missing bridge directory returns an empty slice and nil error.
func CheckAll(stateDir string, maxBytes int) ([]CheckResult, error) {
	if maxBytes <= 0 {
		maxBytes = MaxBytes
	}
	dir, err := Dir(stateDir)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return []CheckResult{}, nil
		}
		return nil, fmt.Errorf("bridge: read dir %s: %w", dir, err)
	}
	results := make([]CheckResult, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".md") {
			continue
		}
		p := filepath.Join(dir, entry.Name())
		r := CheckFile(p, maxBytes)
		r.Lineage = strings.TrimSuffix(entry.Name(), ".md")
		results = append(results, r)
	}
	sort.Slice(results, func(i, j int) bool {
		return results[i].Path < results[j].Path
	})
	return results, nil
}
