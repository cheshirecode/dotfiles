// Package servicehb records and checks per-service heartbeat freshness under
// <stateDir>/heartbeats/ using atomic JSON files (ADR-0018 §5).
package servicehb

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// HeartbeatsSubdir is the directory name under stateDir holding service heartbeats.
const HeartbeatsSubdir = "heartbeats"

// State represents the four-state freshness diagnostic for a service heartbeat.
type State string

const (
	// StateOK indicates a valid heartbeat within maxAge.
	StateOK State = "ok"
	// StateStale indicates a valid heartbeat older than maxAge.
	StateStale State = "stale"
	// StateAbsent indicates no heartbeat file exists for the service.
	StateAbsent State = "absent"
	// StateUnknown indicates the heartbeat could not be read or validated.
	StateUnknown State = "unknown"
)

var (
	// ErrInvalidService is returned when a service name is empty or unsafe.
	ErrInvalidService = errors.New("servicehb: invalid service name")
	// ErrInvalidStateDir is returned when stateDir is empty.
	ErrInvalidStateDir = errors.New("servicehb: invalid state dir")
	// ErrInvalidMaxAge is returned when maxAge is not positive.
	ErrInvalidMaxAge = errors.New("servicehb: maxAge must be positive")
)

// Record is the JSON payload stored per service heartbeat.
type Record struct {
	Service   string    `json:"service"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Status describes the result of checking a service heartbeat.
type Status struct {
	Service   string        `json:"service"`
	State     State         `json:"state"`
	UpdatedAt time.Time     `json:"updated_at,omitempty"`
	Age       time.Duration `json:"age,omitempty"`
	Path      string        `json:"path,omitempty"`
	Err       error         `json:"-"`
}

// Dir returns the heartbeat directory path under stateDir.
func Dir(stateDir string) string {
	return filepath.Join(stateDir, HeartbeatsSubdir)
}

// Path returns the heartbeat file path for service under stateDir.
func Path(stateDir, service string) (string, error) {
	if strings.TrimSpace(stateDir) == "" {
		return "", ErrInvalidStateDir
	}
	if !isValidService(service) {
		return "", fmt.Errorf("%w: %q", ErrInvalidService, service)
	}
	return filepath.Join(Dir(stateDir), service+".json"), nil
}

// RecordHeartbeat writes a heartbeat timestamp for service atomically under
// <stateDir>/heartbeats/<service>.json.
func RecordHeartbeat(stateDir, service string, now time.Time) error {
	finalPath, err := Path(stateDir, service)
	if err != nil {
		return err
	}
	if now.IsZero() {
		now = time.Now()
	}

	dir := Dir(stateDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("servicehb: mkdir %s: %w", dir, err)
	}

	rec := Record{
		Service:   service,
		UpdatedAt: now.UTC(),
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("servicehb: marshal: %w", err)
	}
	data = append(data, '\n')

	return writeAtomic(dir, finalPath, data)
}

// CheckHeartbeat inspects <stateDir>/heartbeats/<service>.json against maxAge
// at now and returns one of four states: ok, stale, absent, or unknown.
func CheckHeartbeat(stateDir, service string, maxAge time.Duration, now time.Time) Status {
	path, err := Path(stateDir, service)
	if err != nil {
		return Status{Service: service, State: StateUnknown, Err: err}
	}
	if maxAge <= 0 {
		return Status{Service: service, State: StateUnknown, Path: path, Err: ErrInvalidMaxAge}
	}
	if now.IsZero() {
		now = time.Now()
	}

	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return Status{Service: service, State: StateAbsent, Path: path}
		}
		return Status{
			Service: service,
			State:   StateUnknown,
			Path:    path,
			Err:     fmt.Errorf("servicehb: read %s: %w", path, err),
		}
	}

	var rec Record
	if err := json.Unmarshal(data, &rec); err != nil {
		return Status{
			Service: service,
			State:   StateUnknown,
			Path:    path,
			Err:     fmt.Errorf("servicehb: parse %s: %w", path, err),
		}
	}
	if rec.UpdatedAt.IsZero() {
		return Status{
			Service: service,
			State:   StateUnknown,
			Path:    path,
			Err:     errors.New("servicehb: missing updated_at"),
		}
	}
	if rec.Service != "" && rec.Service != service {
		return Status{
			Service: service,
			State:   StateUnknown,
			Path:    path,
			Err:     fmt.Errorf("servicehb: service mismatch: got %q, want %q", rec.Service, service),
		}
	}

	age := now.UTC().Sub(rec.UpdatedAt.UTC())
	state := StateOK
	if age > maxAge {
		state = StateStale
	}
	return Status{
		Service:   service,
		State:     state,
		UpdatedAt: rec.UpdatedAt.UTC(),
		Age:       age,
		Path:      path,
	}
}

func isValidService(service string) bool {
	if service == "" {
		return false
	}
	for i := 0; i < len(service); i++ {
		c := service[i]
		isAlnum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if i == 0 && !isAlnum {
			return false
		}
		if !isAlnum && c != '-' && c != '_' {
			return false
		}
	}
	return true
}

func writeAtomic(dir, finalPath string, data []byte) error {
	tmp, err := os.CreateTemp(dir, ".servicehb-*.tmp")
	if err != nil {
		return fmt.Errorf("servicehb: create temp: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("servicehb: write temp: %w", err)
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("servicehb: chmod temp: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("servicehb: close temp: %w", err)
	}
	if err := os.Rename(tmpPath, finalPath); err != nil {
		return fmt.Errorf("servicehb: rename %s -> %s: %w", tmpPath, finalPath, err)
	}
	cleanup = false
	return nil
}
