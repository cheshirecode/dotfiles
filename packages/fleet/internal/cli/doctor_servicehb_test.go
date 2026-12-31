package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cheshirecode/fleet/internal/config"
	"github.com/cheshirecode/fleet/internal/servicehb"
)

func TestDoctor_ServiceHeartbeatRow(t *testing.T) {
	t.Parallel()

	newDoctorDeps := func(stateHome string) (Deps, *strings.Builder) {
		mock := newMockHC()
		var out strings.Builder
		env := map[string]string{
			"HOME":               t.TempDir(),
			"HERDR_FLEET_CONFIG": filepath.Join(t.TempDir(), "empty.cfg"),
			"XDG_STATE_HOME":     stateHome,
			"HERDR_OPENCODE_LOG": filepath.Join(t.TempDir(), "no-opencode.log"),
		}
		deps, _, _ := testDeps(mock, env, map[string]bool{"hc": true, "claude": true})
		deps.Stdout = &out
		deps.QuotaRunner = func(ctx context.Context) ([]byte, []byte, int, error) {
			return nil, nil, -1, errAgyMissing
		}
		return deps, &out
	}

	stateDirFor := func(stateHome string) string {
		return config.StateDir(func(k string) string {
			if k == "XDG_STATE_HOME" {
				return stateHome
			}
			return ""
		})
	}

	t.Run("absent does not fail doctor", func(t *testing.T) {
		stateHome := t.TempDir()
		deps, out := newDoctorDeps(stateHome)
		if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 0 {
			t.Fatalf("doctor rc=%d, want 0 on absent heartbeat (out=%s)", rc, out.String())
		}
		if !strings.Contains(out.String(), "; heartbeat: absent") {
			t.Fatalf("expected heartbeat: absent in output, got %s", out.String())
		}
	})

	t.Run("ok reports station freshness", func(t *testing.T) {
		stateHome := t.TempDir()
		if err := servicehb.RecordHeartbeat(stateDirFor(stateHome), "station", time.Now().UTC().Add(-10*time.Second)); err != nil {
			t.Fatalf("RecordHeartbeat: %v", err)
		}
		deps, out := newDoctorDeps(stateHome)
		if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 0 {
			t.Fatalf("doctor rc=%d, want 0 on ok heartbeat (out=%s)", rc, out.String())
		}
		if !strings.Contains(out.String(), "; heartbeat: ok (station ") {
			t.Fatalf("expected heartbeat: ok in output, got %s", out.String())
		}
	})

	t.Run("stale fails doctor", func(t *testing.T) {
		stateHome := t.TempDir()
		if err := servicehb.RecordHeartbeat(stateDirFor(stateHome), "station", time.Now().UTC().Add(-5*time.Minute)); err != nil {
			t.Fatalf("RecordHeartbeat: %v", err)
		}
		deps, out := newDoctorDeps(stateHome)
		if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 1 {
			t.Fatalf("doctor rc=%d, want 1 on stale heartbeat (out=%s)", rc, out.String())
		}
		if !strings.Contains(out.String(), "heartbeat: stale (station age ") {
			t.Fatalf("expected heartbeat: stale in output, got %s", out.String())
		}
	})

	t.Run("unknown fails doctor on corrupt file", func(t *testing.T) {
		stateHome := t.TempDir()
		hbPath, err := servicehb.Path(stateDirFor(stateHome), "station")
		if err != nil {
			t.Fatalf("servicehb.Path: %v", err)
		}
		if err := os.MkdirAll(filepath.Dir(hbPath), 0o700); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(hbPath, []byte("{corrupt"), 0o600); err != nil {
			t.Fatalf("write: %v", err)
		}
		deps, out := newDoctorDeps(stateHome)
		if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 1 {
			t.Fatalf("doctor rc=%d, want 1 on unknown heartbeat (out=%s)", rc, out.String())
		}
		if !strings.Contains(out.String(), "heartbeat: unknown (station:") {
			t.Fatalf("expected heartbeat: unknown in output, got %s", out.String())
		}
	})
}
