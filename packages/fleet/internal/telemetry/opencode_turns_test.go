package telemetry

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type fakeSQLiteRunner struct {
	lookPath    string
	lookPathErr error
	output      []byte
	queryErr    error

	called    bool
	gotFile   string
	gotBin    string
	gotURI    string
	gotSQL    string
	gotCtxSet bool
}

func (f *fakeSQLiteRunner) LookPath(file string) (string, error) {
	f.gotFile = file
	if f.lookPathErr != nil {
		return "", f.lookPathErr
	}
	if f.lookPath == "" {
		return "/usr/bin/sqlite3", nil
	}
	return f.lookPath, nil
}

func (f *fakeSQLiteRunner) Query(ctx context.Context, bin, uri, sql string) ([]byte, error) {
	f.called = true
	f.gotCtxSet = ctx != nil
	f.gotBin = bin
	f.gotURI = uri
	f.gotSQL = sql
	return f.output, f.queryErr
}

func TestOpenCodeTurnCount(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "opencode.db")
	if err := os.WriteFile(dbPath, []byte{}, 0o600); err != nil {
		t.Fatalf("create dummy db: %v", err)
	}
	missingDB := filepath.Join(tmpDir, "missing.db")

	tests := []struct {
		name       string
		dbPath     string
		sessionID  string
		runner     *fakeSQLiteRunner
		wantState  TurnState
		wantTurns  int
		wantCalled bool
	}{
		{
			name:       "ok non-zero count",
			dbPath:     dbPath,
			sessionID:  "ses_abc123",
			runner:     &fakeSQLiteRunner{output: []byte("17\n")},
			wantState:  TurnStateOK,
			wantTurns:  17,
			wantCalled: true,
		},
		{
			name:       "ok zero count",
			dbPath:     dbPath,
			sessionID:  "ses_zero",
			runner:     &fakeSQLiteRunner{output: []byte("0\n")},
			wantState:  TurnStateOK,
			wantTurns:  0,
			wantCalled: true,
		},
		{
			name:       "absent missing sqlite3 binary",
			dbPath:     dbPath,
			sessionID:  "ses_abc123",
			runner:     &fakeSQLiteRunner{lookPathErr: errors.New("executable file not found in $PATH")},
			wantState:  TurnStateAbsent,
			wantCalled: false,
		},
		{
			name:       "absent missing db file",
			dbPath:     missingDB,
			sessionID:  "ses_abc123",
			runner:     &fakeSQLiteRunner{output: []byte("5\n")},
			wantState:  TurnStateAbsent,
			wantCalled: false,
		},
		{
			name:       "absent empty db path",
			dbPath:     "   ",
			sessionID:  "ses_abc123",
			runner:     &fakeSQLiteRunner{output: []byte("5\n")},
			wantState:  TurnStateAbsent,
			wantCalled: false,
		},
		{
			name:       "unknown empty session id",
			dbPath:     dbPath,
			sessionID:  "  ",
			runner:     &fakeSQLiteRunner{output: []byte("5\n")},
			wantState:  TurnStateUnknown,
			wantCalled: false,
		},
		{
			name:       "unknown empty stdout (0 rows)",
			dbPath:     dbPath,
			sessionID:  "ses_empty",
			runner:     &fakeSQLiteRunner{output: []byte(" \n ")},
			wantState:  TurnStateUnknown,
			wantCalled: true,
		},
		{
			name:       "broken exec error",
			dbPath:     dbPath,
			sessionID:  "ses_err",
			runner:     &fakeSQLiteRunner{queryErr: errors.New("exit status 1: database is locked")},
			wantState:  TurnStateBroken,
			wantCalled: true,
		},
		{
			name:       "broken non-numeric stdout",
			dbPath:     dbPath,
			sessionID:  "ses_bad",
			runner:     &fakeSQLiteRunner{output: []byte("Error: no such table\n")},
			wantState:  TurnStateBroken,
			wantCalled: true,
		},
		{
			name:       "broken negative count",
			dbPath:     dbPath,
			sessionID:  "ses_neg",
			runner:     &fakeSQLiteRunner{output: []byte("-2\n")},
			wantState:  TurnStateBroken,
			wantCalled: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := OpenCodeTurnCount(context.Background(), tc.runner, tc.dbPath, tc.sessionID)
			if got.State != tc.wantState {
				t.Fatalf("State = %q, want %q (detail=%q)", got.State, tc.wantState, got.Detail)
			}
			if got.Turns != tc.wantTurns {
				t.Fatalf("Turns = %d, want %d", got.Turns, tc.wantTurns)
			}
			if tc.runner.called != tc.wantCalled {
				t.Fatalf("runner.called = %v, want %v", tc.runner.called, tc.wantCalled)
			}
			if tc.wantCalled {
				if !tc.runner.gotCtxSet {
					t.Fatal("expected non-nil context passed to Query")
				}
				if tc.runner.gotFile != "sqlite3" {
					t.Fatalf("LookPath file = %q, want %q", tc.runner.gotFile, "sqlite3")
				}
				if !strings.HasPrefix(tc.runner.gotURI, "file:") {
					t.Fatalf("URI %q must start with file:", tc.runner.gotURI)
				}
				if !strings.Contains(tc.runner.gotURI, "mode=ro") {
					t.Fatalf("URI %q must include mode=ro", tc.runner.gotURI)
				}
				if strings.Contains(tc.runner.gotURI, "immutable=1") {
					t.Fatalf("URI %q must not include immutable=1 (breaks WAL visibility)", tc.runner.gotURI)
				}
				if !strings.Contains(tc.runner.gotSQL, "SELECT COUNT(*)") || !strings.Contains(tc.runner.gotSQL, "type='assistant'") {
					t.Fatalf("SQL %q does not count assistant rows in session_message", tc.runner.gotSQL)
				}
			}
		})
	}
}
