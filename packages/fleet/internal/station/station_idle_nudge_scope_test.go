package station

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/cheshirecode/fleet/internal/board"
	"github.com/cheshirecode/fleet/internal/hc"
	"github.com/cheshirecode/fleet/internal/mail"
)

func seedReadyBoardCards(t *testing.T, stateDir string, ids ...string) {
	t.Helper()
	b, err := board.Open(stateDir)
	if err != nil {
		t.Fatalf("board.Open: %v", err)
	}
	for _, id := range ids {
		if _, err := b.Add(board.Card{
			ID:       id,
			Title:    "ready card " + id,
			Swimlane: board.SwimlaneStationCore,
			Column:   board.ColumnReady,
			Priority: board.PriorityP1,
			Impact:   3,
		}); err != nil {
			t.Fatalf("board.Add(%s): %v", id, err)
		}
	}
}

func TestStationIdleNudge_ScopeFiltersUnrelatedSpaceCoordinators(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	seedReadyBoardCards(t, dir, "b-0008", "b-0009", "b-0010")

	base := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	srv := NewServer(ServerConfig{
		StateDir: dir,
		Options: ServerOptions{
			Getenv: testEnv(map[string]string{
				IdleCoordinatorNudgeEnv:      "1",
				IdleCoordinatorNudgeAfterEnv: "30s",
			}),
			Now: func() time.Time { return base },
		},
	})

	snaps := []BudgetSnapshot{
		{
			Address: "t156",
			Name:    "worklog-orchestrator",
			Lineage: "lin-worklog",
			Lane:    "fleet-orchestrator",
			Cwd:     "/workspace/user/worklog",
			State:   "live",
			Status:  "idle",
		},
		{
			Address: "t157",
			Name:    "personal-tasks-orchestrator",
			Lineage: "lin-personal",
			Lane:    "fleet-orchestrator",
			Space:   "personal-tasks",
			Cwd:     "/workspace/user/personal-tasks",
			State:   "live",
			Status:  "idle",
		},
		{
			Address: "t158",
			Name:    "worklog-scoped-in-dotfiles-cwd",
			Lineage: "lin-worklog-scoped",
			Lane:    "fleet-orchestrator",
			Scope:   "worklog",
			Cwd:     "/workspace/user/projects/dotfiles",
			State:   "live",
			Status:  "idle",
		},
		{
			Address: "t159",
			Name:    "fl1-orchestrator-3",
			Lineage: "lin-dotfiles",
			Lane:    "fleet-orchestrator",
			Space:   "dotfiles",
			Cwd:     "/workspace/user/.worktrees/dotfiles/fl1-orch",
			State:   "live",
			Status:  "idle",
		},
	}

	// Start idle timer and advance past threshold.
	srv.checkIdleCoordinators(snaps, base)
	srv.checkIdleCoordinators(snaps, base.Add(30*time.Second))

	for _, lin := range []string{"lin-worklog", "lin-personal", "lin-worklog-scoped"} {
		msgs, err := mail.Inbox(dir, lin, false)
		if err != nil {
			t.Fatalf("mail.Inbox(%s): %v", lin, err)
		}
		if len(msgs) != 0 {
			t.Fatalf("unrelated coordinator %s got %d nudge(s) (%+v), want 0", lin, len(msgs), msgs)
		}
	}

	msgs, err := mail.Inbox(dir, "lin-dotfiles", false)
	if err != nil {
		t.Fatalf("mail.Inbox(lin-dotfiles): %v", err)
	}
	if len(msgs) != 1 {
		t.Fatalf("dotfiles coordinator got %d nudge(s) (%+v), want 1", len(msgs), msgs)
	}
	if !strings.Contains(msgs[0].Body, "3 ready board card(s)") {
		t.Fatalf("nudge body = %q, want '3 ready board card(s)'", msgs[0].Body)
	}
}

func TestIdleCoordinatorNudger_ScopeMatching(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		obs  IdleCoordinatorObservation
		want bool
	}{
		{name: "explicit dotfiles scope", obs: IdleCoordinatorObservation{Scope: "dotfiles"}, want: true},
		{name: "explicit dotfiles sub-scope", obs: IdleCoordinatorObservation{Scope: "dotfiles/station"}, want: true},
		{name: "explicit fleet scope", obs: IdleCoordinatorObservation{Scope: "fleet"}, want: true},
		{name: "explicit worklog scope overrides cwd", obs: IdleCoordinatorObservation{Scope: "worklog", Cwd: "/workspace/user/dotfiles"}, want: false},
		{name: "explicit personal-tasks scope", obs: IdleCoordinatorObservation{Scope: "personal-tasks"}, want: false},
		{name: "dotfiles space", obs: IdleCoordinatorObservation{Space: "dotfiles"}, want: true},
		{name: "sp_dotfiles space", obs: IdleCoordinatorObservation{Space: "sp_dotfiles"}, want: true},
		{name: "fleet space", obs: IdleCoordinatorObservation{Space: "fleet"}, want: true},
		{name: "worklog space overrides cwd", obs: IdleCoordinatorObservation{Space: "worklog", Cwd: "/workspace/user/projects/dotfiles"}, want: false},
		{name: "personal-tasks space", obs: IdleCoordinatorObservation{Space: "personal-tasks"}, want: false},
		{name: "dotfiles repo root cwd", obs: IdleCoordinatorObservation{Cwd: "/workspace/user/projects/dotfiles"}, want: true},
		{name: "dotfiles worktree cwd", obs: IdleCoordinatorObservation{Cwd: "/workspace/user/.worktrees/dotfiles/task-1"}, want: true},
		{name: "worklog absolute cwd", obs: IdleCoordinatorObservation{Cwd: "/workspace/user/worklog"}, want: false},
		{name: "worklog relative cwd", obs: IdleCoordinatorObservation{Cwd: "worklog"}, want: false},
		{name: "personal-tasks cwd", obs: IdleCoordinatorObservation{Cwd: "/workspace/user/personal-tasks"}, want: false},
		{name: "all empty legacy fixture", obs: IdleCoordinatorObservation{}, want: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := isDotfilesScopedCoordinator(tc.obs); got != tc.want {
				t.Fatalf("isDotfilesScopedCoordinator(%+v) = %v, want %v", tc.obs, got, tc.want)
			}
		})
	}
}

func TestStationIdleNudge_CollectBudgetsPropagatesScopeAndSpace(t *testing.T) {
	t.Parallel()

	srv := NewServer(ServerConfig{
		HC: hc.New(&fakeRunner{}),
	})
	ts := &tickSnapshot{
		terms: []hc.Terminal{
			{
				Address: "t156",
				Name:    "worklog-orchestrator",
				State:   "live",
				Cwd:     "/workspace/user/worklog",
				Labels: map[string]string{
					"fleet":         "1",
					"fleet.lineage": "lin-worklog",
					"fleet.lane":    "fleet-orchestrator",
					"fleet.scope":   "worklog",
					"herdr.space":   "worklog",
				},
			},
		},
		lifecycles: map[string]string{"t156": "independent"},
	}

	snaps := srv.collectBudgetsFromSnapshot(context.Background(), ts)
	if len(snaps) != 1 {
		t.Fatalf("got %d snapshots, want 1", len(snaps))
	}
	if snaps[0].Scope != "worklog" || snaps[0].Space != "worklog" || snaps[0].Cwd != "/workspace/user/worklog" {
		t.Fatalf("snapshot scope/space/cwd = (%q, %q, %q), want (worklog, worklog, /workspace/user/worklog)",
			snaps[0].Scope, snaps[0].Space, snaps[0].Cwd)
	}
}
