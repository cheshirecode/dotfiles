package station

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/cheshirecode/fleet/internal/hc"
)

// TestHasLiveBoundChildren_FailsClosedOnError is the ADR-0014 review F1 red:
// when hc Get (or List) fails, hasLiveBoundChildren must fail closed (report
// live bound children and defer auto-cycle) instead of failing open.
func TestHasLiveBoundChildren_FailsClosedOnError(t *testing.T) {
	t.Parallel()

	newRunner := func() *fakeRunner {
		return &fakeRunner{
			terms: []hc.Terminal{
				{
					Address: "tOwner", Name: "fl1-coder-1", State: "live",
					Status: &hc.Status{State: "idle"},
					Labels: map[string]string{
						"fleet":         "1",
						"fleet.lineage": "lin-owner",
						"fleet.harness": "opencode",
					},
				},
				{
					// Lifecycle label empty in `ls`, so the server must `get`
					// this child to classify it.
					Address: "tChild", Name: "fl2-coder-2", Parent: "tOwner", State: "live",
				},
			},
			readByID: map[string]string{
				"tOwner": "160.0K (16%)",
			},
			failGet: map[string]bool{"tChild": true},
		}
	}

	t.Run("get error defers auto-cycle", func(t *testing.T) {
		runner := newRunner()
		srv := newTestAutoCycleServer(t, runner)

		if err := srv.CheckBudgets(context.Background()); err != nil {
			t.Fatalf("CheckBudgets() error: %v", err)
		}
		if got := runner.cycledList(); len(got) != 0 {
			t.Fatalf("cycled = %v, want none (fail-closed must defer the cycle)", got)
		}
	})

	t.Run("list error fails closed", func(t *testing.T) {
		runner := newRunner()
		runner.failList = true
		srv := newTestAutoCycleServer(t, runner)

		got := srv.hasLiveBoundChildren(context.Background(), "tOwner")
		if !got {
			t.Fatalf("hasLiveBoundChildren with failing List = false, want true (fail closed)")
		}
	})

	t.Run("get error fails closed", func(t *testing.T) {
		runner := newRunner()
		srv := newTestAutoCycleServer(t, runner)

		got := srv.hasLiveBoundChildren(context.Background(), "tOwner")
		if !got {
			t.Fatalf("hasLiveBoundChildren with failing Get = false, want true (fail closed)")
		}
	})

	t.Run("control: without failing child the cycle proceeds", func(t *testing.T) {
		runner := newRunner()
		runner.failGet = nil
		srv := newTestAutoCycleServer(t, runner)

		if err := srv.CheckBudgets(context.Background()); err != nil {
			t.Fatalf("CheckBudgets() error: %v", err)
		}
		got := runner.cycledList()
		if len(got) != 1 || got[0] != "tOwner" {
			t.Fatalf("cycled = %v, want [tOwner]", got)
		}
	})
}

func newTestAutoCycleServer(t *testing.T, runner *fakeRunner) *Server {
	t.Helper()
	var mu sync.Mutex
	runner.cycleRecord = &mu
	srv := NewServer(ServerConfig{
		HC:       hc.New(runner),
		StateDir: t.TempDir(),
		Options: ServerOptions{
			AutoRespawn:   true,
			RespawnTokens: 150000,
			StateDir:      "",
			Now:           func() time.Time { return time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC) },
			CycleFunc: func(_ context.Context, addr string) error {
				runner.recordCycle(addr)
				return nil
			},
		},
	})
	return srv
}

var errFakeGet = errors.New("fake get failure")
