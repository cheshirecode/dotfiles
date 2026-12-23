// Package lineage manages per-lineage respawn locks and atomic cycle history.
package lineage

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// ErrLocked is returned when another process already holds a lineage lock.
var ErrLocked = errors.New("lineage lock already held")

// CycleEntry records one stateless respawn event for a lineage.
type CycleEntry struct {
	OldAddress string `json:"old_address"`
	NewAddress string `json:"new_address"`
	Reason     string `json:"reason"`
	Tokens     int    `json:"tokens,omitempty"`
	Timestamp  string `json:"timestamp"`
	Worktree   string `json:"worktree,omitempty"`
}

// SanitizeID validates lineageID for safe use as a filename stem, rejecting
// empty values and any path-traversal or unsafe characters.
func SanitizeID(lineageID string) (string, error) {
	id := strings.TrimSpace(lineageID)
	if id == "" {
		return "", errors.New("lineage: empty lineage id")
	}
	if id == "." || id == ".." || strings.Contains(id, "..") ||
		strings.ContainsAny(id, `/\:`+"\x00") {
		return "", fmt.Errorf("lineage: invalid lineage id %q", lineageID)
	}
	for _, r := range id {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.') {
			return "", fmt.Errorf("lineage: invalid character in lineage id %q", lineageID)
		}
	}
	return id, nil
}

// Lock acquires a non-blocking exclusive flock on <stateDir>/lineage/<id>.lock.
// The returned unlock function is safe to call multiple times.
func Lock(stateDir, lineageID string) (func(), error) {
	if strings.TrimSpace(stateDir) == "" {
		return nil, errors.New("lineage: empty state dir")
	}
	id, err := SanitizeID(lineageID)
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(stateDir, "lineage")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("lineage: create dir %s: %w", dir, err)
	}
	lockPath := filepath.Join(dir, id+".lock")
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("lineage: open lock %s: %w", lockPath, err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, fmt.Errorf("lineage: lock %s: %w", id, ErrLocked)
		}
		return nil, fmt.Errorf("lineage: flock %s: %w", lockPath, err)
	}

	var once sync.Once
	unlock := func() {
		once.Do(func() {
			_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
			_ = f.Close()
		})
	}
	return unlock, nil
}

// ReadHistory reads all recorded CycleEntry records for lineageID.
// A missing history file returns an empty slice and nil error.
func ReadHistory(stateDir, lineageID string) ([]CycleEntry, error) {
	if strings.TrimSpace(stateDir) == "" {
		return nil, errors.New("lineage: empty state dir")
	}
	id, err := SanitizeID(lineageID)
	if err != nil {
		return nil, err
	}
	histPath := filepath.Join(stateDir, "lineage", id+".json")
	data, err := os.ReadFile(histPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return []CycleEntry{}, nil
		}
		return nil, fmt.Errorf("lineage: read history %s: %w", histPath, err)
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return []CycleEntry{}, nil
	}
	var entries []CycleEntry
	if err := json.Unmarshal(data, &entries); err != nil {
		return nil, fmt.Errorf("lineage: parse history %s: %w", histPath, err)
	}
	if entries == nil {
		return []CycleEntry{}, nil
	}
	return entries, nil
}

// RetiredAddresses returns the set of non-empty OldAddress values recorded in
// lineageID's cycle history. A missing history file returns an empty map.
func RetiredAddresses(stateDir, lineageID string) (map[string]bool, error) {
	entries, err := ReadHistory(stateDir, lineageID)
	if err != nil {
		return nil, err
	}
	retired := make(map[string]bool, len(entries))
	for _, entry := range entries {
		if addr := strings.TrimSpace(entry.OldAddress); addr != "" {
			retired[addr] = true
		}
	}
	return retired, nil
}

// RecordCycle appends entry to <stateDir>/lineage/<id>.json atomically via
// write-temp-and-rename.
func RecordCycle(stateDir, lineageID string, entry CycleEntry) error {
	if strings.TrimSpace(stateDir) == "" {
		return errors.New("lineage: empty state dir")
	}
	id, err := SanitizeID(lineageID)
	if err != nil {
		return err
	}
	dir := filepath.Join(stateDir, "lineage")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("lineage: create dir %s: %w", dir, err)
	}

	entries, err := ReadHistory(stateDir, id)
	if err != nil {
		return err
	}
	if entry.Timestamp == "" {
		entry.Timestamp = time.Now().UTC().Format(time.RFC3339)
	}
	entries = append(entries, entry)

	payload, err := json.MarshalIndent(entries, "", "  ")
	if err != nil {
		return fmt.Errorf("lineage: marshal history: %w", err)
	}
	payload = append(payload, '\n')

	tmp, err := os.CreateTemp(dir, id+".*.tmp")
	if err != nil {
		return fmt.Errorf("lineage: create temp history: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmp.Write(payload); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("lineage: write temp history: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("lineage: sync temp history: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("lineage: close temp history: %w", err)
	}
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		return fmt.Errorf("lineage: chmod temp history: %w", err)
	}

	histPath := filepath.Join(dir, id+".json")
	if err := os.Rename(tmpPath, histPath); err != nil {
		return fmt.Errorf("lineage: rename history %s: %w", histPath, err)
	}
	cleanup = false
	return nil
}
