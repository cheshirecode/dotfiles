package station

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/cheshirecode/fleet/internal/hc"
	"github.com/cheshirecode/fleet/internal/servicehb"
)

func TestCheckBudgets_RecordsStationHeartbeat(t *testing.T) {
	t.Parallel()

	stateDir := t.TempDir()
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	runner := &fakeRunner{}
	srv := NewServer(ServerConfig{
		SocketPath: filepath.Join(t.TempDir(), "station.sock"),
		StateDir:   stateDir,
		HC:         hc.New(runner),
		Options: ServerOptions{
			Now: func() time.Time { return now },
		},
	})

	if err := srv.CheckBudgets(context.Background()); err != nil {
		t.Fatalf("CheckBudgets() error: %v", err)
	}

	st := servicehb.CheckHeartbeat(stateDir, "station", 2*time.Minute, now.Add(5*time.Second))
	if st.State != servicehb.StateOK {
		t.Fatalf("CheckHeartbeat state = %q, want %q (err=%v)", st.State, servicehb.StateOK, st.Err)
	}
	if !st.UpdatedAt.Equal(now) {
		t.Fatalf("UpdatedAt = %v, want %v", st.UpdatedAt, now)
	}
}

func TestCheckBudgets_RecordsStationHeartbeatOnListError(t *testing.T) {
	t.Parallel()

	stateDir := t.TempDir()
	now := time.Date(2026, 12, 31, 12, 5, 0, 0, time.UTC)
	runner := &fakeRunner{failList: true}
	srv := NewServer(ServerConfig{
		SocketPath: filepath.Join(t.TempDir(), "station.sock"),
		StateDir:   stateDir,
		HC:         hc.New(runner),
		Options: ServerOptions{
			Now: func() time.Time { return now },
		},
	})

	if err := srv.CheckBudgets(context.Background()); err == nil {
		t.Fatalf("CheckBudgets() expected error when hc list fails")
	}

	st := servicehb.CheckHeartbeat(stateDir, "station", 2*time.Minute, now.Add(5*time.Second))
	if st.State != servicehb.StateOK {
		t.Fatalf("CheckHeartbeat state = %q, want %q (err=%v)", st.State, servicehb.StateOK, st.Err)
	}
	if !st.UpdatedAt.Equal(now) {
		t.Fatalf("UpdatedAt = %v, want %v", st.UpdatedAt, now)
	}
}

func TestServe_RecordsStationHeartbeatOnStartup(t *testing.T) {
	t.Parallel()

	stateDir := t.TempDir()
	sockDir := t.TempDir()
	sockPath := filepath.Join(sockDir, "s.sock")
	now := time.Date(2026, 12, 31, 12, 10, 0, 0, time.UTC)
	srv := NewServer(ServerConfig{
		SocketPath: sockPath,
		StateDir:   stateDir,
		Options: ServerOptions{
			Now: func() time.Time { return now },
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.Serve(ctx)
	}()

	deadline := time.Now().Add(2 * time.Second)
	var st servicehb.Status
	for time.Now().Before(deadline) {
		st = servicehb.CheckHeartbeat(stateDir, "station", 2*time.Minute, now.Add(5*time.Second))
		if st.State == servicehb.StateOK {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("Serve() error: %v", err)
	}

	if st.State != servicehb.StateOK {
		t.Fatalf("CheckHeartbeat state = %q, want %q (err=%v)", st.State, servicehb.StateOK, st.Err)
	}
	if !st.UpdatedAt.Equal(now) {
		t.Fatalf("UpdatedAt = %v, want %v", st.UpdatedAt, now)
	}
}
