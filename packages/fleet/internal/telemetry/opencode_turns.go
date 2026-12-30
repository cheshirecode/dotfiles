package telemetry

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// TurnState reports the four-state outcome of an opencode assistant-turn probe.
// Absent separates missing prerequisites (sqlite3 binary or opencode.db) from
// unknown session state so callers never collapse "not installed" into ok or 0.
type TurnState string

const (
	TurnStateOK      TurnState = "ok"
	TurnStateAbsent  TurnState = "absent"
	TurnStateUnknown TurnState = "unknown"
	TurnStateBroken  TurnState = "broken"
)

// TurnProbeResult holds the four-state result of querying opencode.db for a
// session's assistant turn count (ADR-0029 Pillar B).
type TurnProbeResult struct {
	State  TurnState `json:"state"`
	Turns  int       `json:"turns,omitempty"`
	Detail string    `json:"detail,omitempty"`
}

// SQLiteRunner abstracts locating and executing the sqlite3 CLI so tests can
// verify read-only URI construction and simulate missing binaries, errors, and
// edge-case outputs without CGO or an external sqlite driver dependency.
type SQLiteRunner interface {
	LookPath(file string) (string, error)
	Query(ctx context.Context, bin, uri, sql string) ([]byte, error)
}

const defaultSQLiteTimeout = 500 * time.Millisecond

// DefaultSQLiteRunner invokes the system sqlite3 binary via exec.CommandContext
// in read-only batch mode with a bounded timeout.
type DefaultSQLiteRunner struct {
	Timeout time.Duration
}

// LookPath resolves the sqlite3 binary using exec.LookPath.
func (r DefaultSQLiteRunner) LookPath(file string) (string, error) {
	return exec.LookPath(file)
}

// Query executes sql against uri using sqlite3 -readonly -noheader -batch with
// a busy timeout so WAL readers do not mutate or stall the database.
func (r DefaultSQLiteRunner) Query(ctx context.Context, bin, uri, sql string) ([]byte, error) {
	timeout := r.Timeout
	if timeout <= 0 {
		timeout = defaultSQLiteTimeout
	}
	qctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(
		qctx,
		bin,
		"-readonly",
		"-noheader",
		"-batch",
		"-cmd", ".timeout 500",
		uri,
		sql,
	)
	return cmd.Output()
}

// readOnlySQLiteURI constructs a WAL-safe read-only SQLite file URI.
// It deliberately omits immutable=1 so uncommitted WAL frames remain visible.
func readOnlySQLiteURI(dbPath string) string {
	abs, err := filepath.Abs(dbPath)
	if err == nil {
		dbPath = abs
	}
	u := url.URL{
		Scheme:   "file",
		Path:     filepath.ToSlash(dbPath),
		RawQuery: "mode=ro",
	}
	return u.String()
}

func opencodeTurnCountSQL(sessionID string) string {
	escaped := strings.ReplaceAll(sessionID, "'", "''")
	return fmt.Sprintf(
		"SELECT COUNT(*) FROM session_message WHERE session_id='%s' AND type='assistant';",
		escaped,
	)
}

// OpenCodeTurnCount probes opencode.db read-only for the assistant turn count
// of sessionID using a four-state contract:
//   - ok:      sqlite3 ran and returned a valid non-negative integer count.
//   - absent:  sqlite3 is not on PATH or dbPath does not exist.
//   - unknown: sessionID is empty or sqlite3 returned empty output (0 rows).
//   - broken:  stat failed unexpectedly, sqlite3 failed, or output is invalid.
//
// Additive helper for ADR-0029 Pillar B; existing term.Turn callers are left
// unchanged until RESPAWN_TURNS switches over.
func OpenCodeTurnCount(ctx context.Context, runner SQLiteRunner, dbPath, sessionID string) TurnProbeResult {
	if ctx == nil {
		ctx = context.Background()
	}
	if runner == nil {
		runner = DefaultSQLiteRunner{}
	}

	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return TurnProbeResult{
			State:  TurnStateUnknown,
			Detail: "missing opencode session id",
		}
	}
	if strings.ContainsRune(sid, '\x00') {
		return TurnProbeResult{
			State:  TurnStateBroken,
			Detail: "opencode session id contains NUL byte",
		}
	}

	path := strings.TrimSpace(dbPath)
	if path == "" {
		return TurnProbeResult{
			State:  TurnStateAbsent,
			Detail: "opencode db path is empty",
		}
	}
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return TurnProbeResult{
				State:  TurnStateAbsent,
				Detail: fmt.Sprintf("opencode db absent: %s", path),
			}
		}
		return TurnProbeResult{
			State:  TurnStateBroken,
			Detail: fmt.Sprintf("stat opencode db: %v", err),
		}
	}

	bin, err := runner.LookPath("sqlite3")
	if err != nil {
		return TurnProbeResult{
			State:  TurnStateAbsent,
			Detail: "sqlite3 not found on PATH",
		}
	}

	uri := readOnlySQLiteURI(path)
	sql := opencodeTurnCountSQL(sid)
	raw, err := runner.Query(ctx, bin, uri, sql)
	if err != nil {
		return TurnProbeResult{
			State:  TurnStateBroken,
			Detail: fmt.Sprintf("sqlite3 query failed: %v", err),
		}
	}

	out := strings.TrimSpace(string(raw))
	if out == "" {
		return TurnProbeResult{
			State:  TurnStateUnknown,
			Detail: "sqlite3 returned empty output (0 rows)",
		}
	}

	turns, err := strconv.Atoi(out)
	if err != nil || turns < 0 {
		return TurnProbeResult{
			State:  TurnStateBroken,
			Detail: fmt.Sprintf("invalid assistant turn count %q", out),
		}
	}

	return TurnProbeResult{
		State:  TurnStateOK,
		Turns:  turns,
		Detail: fmt.Sprintf("session=%s turns=%d", sid, turns),
	}
}
