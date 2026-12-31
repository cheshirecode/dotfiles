package station

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cheshirecode/fleet/internal/mail"
)

func writeTestBoard(t *testing.T, stateDir, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(stateDir, "board.json"), []byte(content), 0o600); err != nil {
		t.Fatalf("write board.json: %v", err)
	}
}

func TestStationPendingWire_NudgerSeesAllThreeSources(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	// One ready unblocked card, one blocked ready card (must be ignored by pending.Scan),
	// and one ready card whose dependency is not done (must be ignored by pending.Scan).
	writeTestBoard(t, dir, `{
		"schema_version": 1,
		"cards": {
			"c-ready": {"id":"c-ready","title":"ready","column":"ready"},
			"c-blocked": {"id":"c-blocked","title":"blocked","column":"ready","blockers":["waiting"]},
			"c-dep": {"id":"c-dep","title":"dep","column":"ready","depends_on":["c-todo"]},
			"c-todo": {"id":"c-todo","title":"todo","column":"todo"}
		}
	}`)
	writeTestStartQueue(t, dir, "1-start.json", `{"id":"s1","buckets":["default"]}`)
	writeTestMergeQueue(t, dir, "repo.json", `[{"status":"queued"},{"status":"merged"}]`)

	base := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	srv := NewServer(ServerConfig{
		StateDir: dir,
		Options: ServerOptions{
			Getenv: testEnv(map[string]string{
				IdleCoordinatorNudgeEnv:      "1",
				IdleCoordinatorNudgeAfterEnv: "10s",
			}),
			Now: func() time.Time { return base },
		},
	})

	snaps := []BudgetSnapshot{{
		Address: "tOrch",
		Name:    "fl1-orch",
		Lineage: "lin-orch",
		Lane:    "fleet-orchestrator",
		State:   "live",
		Status:  "idle",
	}}
	srv.checkIdleCoordinators(snaps, base)
	srv.checkIdleCoordinators(snaps, base.Add(10*time.Second))

	msgs, err := mail.Inbox(dir, "lin-orch", false)
	if err != nil {
		t.Fatalf("mail.Inbox: %v", err)
	}
	if len(msgs) != 1 {
		t.Fatalf("got %d nudge messages (%+v), want 1", len(msgs), msgs)
	}
	body := msgs[0].Body
	for _, want := range []string{"1 queued merge(s)", "1 queued start(s)", "1 ready board card(s)"} {
		if !strings.Contains(body, want) {
			t.Fatalf("nudge body = %q, want substring %q", body, want)
		}
	}
}

func TestStationPendingWire_LogsAndSurfacesCorruptErrors(t *testing.T) {
	t.Parallel()

	t.Run("corrupt only logs error without false nudge", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		writeTestBoard(t, dir, `{not-json`)

		var logged []string
		has, reason := hasPendingQueueWorkWithLog(dir, func(format string, args ...any) {
			logged = append(logged, fmt.Sprintf(format, args...))
		})
		if has || reason != "" {
			t.Fatalf("got (%v, %q), want (false, \"\")", has, reason)
		}
		if len(logged) != 1 || !strings.Contains(logged[0], "board:") {
			t.Fatalf("logged = %q, want board scan error", logged)
		}
	})

	t.Run("valid work plus corrupt entry logs and surfaces in reason", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		writeTestMergeQueue(t, dir, "repo.json", `[{"status":"queued"}]`)
		writeTestStartQueue(t, dir, "bad.json", `{invalid`)

		var logged []string
		has, reason := hasPendingQueueWorkWithLog(dir, func(format string, args ...any) {
			logged = append(logged, fmt.Sprintf(format, args...))
		})
		if !has {
			t.Fatalf("got has=false, want true")
		}
		if !strings.Contains(reason, "1 queued merge(s)") {
			t.Fatalf("reason = %q, want queued merge count", reason)
		}
		if !strings.Contains(reason, "scan error(s)") || !strings.Contains(reason, "startqueue:") {
			t.Fatalf("reason = %q, want surfaced startqueue scan error", reason)
		}
		if len(logged) != 1 || !strings.Contains(logged[0], "startqueue:") {
			t.Fatalf("logged = %q, want startqueue scan error", logged)
		}
	})

	t.Run("nudger advisory body surfaces corrupt scan error alongside pending work", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		writeTestMergeQueue(t, dir, "repo.json", `[{"status":"queued"}]`)
		writeTestStartQueue(t, dir, "bad.json", `{"id":"missing-buckets"}`)

		base := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
		srv := NewServer(ServerConfig{
			StateDir: dir,
			Options: ServerOptions{
				Getenv: testEnv(map[string]string{
					IdleCoordinatorNudgeEnv:      "1",
					IdleCoordinatorNudgeAfterEnv: "5s",
				}),
				Now: func() time.Time { return base },
			},
		})
		snaps := []BudgetSnapshot{{
			Address: "tOrch",
			Name:    "fl1-orch",
			Lineage: "lin-orch",
			Lane:    "fleet-orchestrator",
			State:   "live",
			Status:  "idle",
		}}
		srv.checkIdleCoordinators(snaps, base)
		srv.checkIdleCoordinators(snaps, base.Add(5*time.Second))

		msgs, err := mail.Inbox(dir, "lin-orch", false)
		if err != nil {
			t.Fatalf("mail.Inbox: %v", err)
		}
		if len(msgs) != 1 {
			t.Fatalf("got %d nudge messages (%+v), want 1", len(msgs), msgs)
		}
		if !strings.Contains(msgs[0].Body, "1 queued merge(s)") || !strings.Contains(msgs[0].Body, "scan error(s)") {
			t.Fatalf("nudge body = %q, want merge count and surfaced scan error", msgs[0].Body)
		}
	})
}
