package cli

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cheshirecode/fleet/internal/station"
)

func TestCmdStationReload_ConfigReloadAndBuildIDSkewWarning(t *testing.T) {
	origBuildID := BuildID
	t.Cleanup(func() { BuildID = origBuildID })

	var reloadCalls atomic.Int32
	var servedBuildID string
	var sockPath string
	rtDir, sp := startStubStation(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/health":
			_ = json.NewEncoder(w).Encode(station.HealthResponse{
				SchemaVersion: station.SchemaVersion,
				OK:            true,
				PID:           4242,
				Socket:        sockPath,
				Peers:         3,
				BuildID:       servedBuildID,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/reload":
			reloadCalls.Add(1)
			_ = json.NewEncoder(w).Encode(station.ReloadResponse{
				SchemaVersion:  station.SchemaVersion,
				OK:             true,
				PID:            4242,
				BuildID:        servedBuildID,
				AutoRespawn:    true,
				RespawnTokens:  150000,
				CheckInterval:  "15s",
				IdleGrace:      "10s",
				IdleCloseGrace: "10m0s",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	sockPath = sp

	cfgPath := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(cfgPath, []byte("RESPAWN_TOKENS=150000\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{
		"XDG_RUNTIME_DIR":   rtDir,
		"XDG_STATE_HOME":    t.TempDir(),
		"HERDR_FLEET_CONFIG": cfgPath,
	}

	t.Run("matching build_id reloads in place without warning", func(t *testing.T) {
		BuildID = "match1"
		servedBuildID = "match1"
		reloadCalls.Store(0)
		deps, out, errOut := testDeps(newMockHC(), env, map[string]bool{})
		rc := Run(context.Background(), []string{"station", "reload", "--json"}, deps)
		if rc != 0 {
			t.Fatalf("reload rc=%d, want 0 (stderr=%q)", rc, errOut.String())
		}
		if errOut.String() != "" {
			t.Fatalf("unexpected stderr warning: %q", errOut.String())
		}
		if reloadCalls.Load() != 1 {
			t.Fatalf("reloadCalls=%d, want 1", reloadCalls.Load())
		}
		var resp station.ReloadResponse
		if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if !resp.OK || resp.PID != 4242 {
			t.Fatalf("unexpected resp: %+v", resp)
		}
	})

	t.Run("mismatched build_id warns and points to restart", func(t *testing.T) {
		BuildID = "new222"
		servedBuildID = "old111"
		reloadCalls.Store(0)
		deps, _, errOut := testDeps(newMockHC(), env, map[string]bool{})
		rc := Run(context.Background(), []string{"station", "reload"}, deps)
		if rc != 0 {
			t.Fatalf("reload rc=%d, want 0 (stderr=%q)", rc, errOut.String())
		}
		if reloadCalls.Load() != 1 {
			t.Fatalf("reloadCalls=%d, want 1", reloadCalls.Load())
		}
		if !strings.Contains(errOut.String(), "build_id mismatch") || !strings.Contains(errOut.String(), "fleet station restart") {
			t.Fatalf("expected build_id mismatch warning naming restart, got %q", errOut.String())
		}
	})
}

func TestCmdStationReload_StoppedStationFailsCleanly(t *testing.T) {
	env := map[string]string{
		"XDG_RUNTIME_DIR": t.TempDir(),
		"XDG_STATE_HOME":  t.TempDir(),
	}
	deps, _, errOut := testDeps(newMockHC(), env, map[string]bool{})
	rc := Run(context.Background(), []string{"station", "reload"}, deps)
	if rc != 1 {
		t.Fatalf("reload rc=%d, want 1", rc)
	}
	if !strings.Contains(errOut.String(), "fleet station start") {
		t.Fatalf("expected hint to start station, got %q", errOut.String())
	}
}

func TestCmdStationReload_InvalidConfigRefusesBeforeCallingStation(t *testing.T) {
	var reloadCalls atomic.Int32
	var sockPath string
	rtDir, sp := startStubStation(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/reload" {
			reloadCalls.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(station.HealthResponse{
			SchemaVersion: station.SchemaVersion,
			OK:            true,
			PID:           4242,
			Socket:        sockPath,
		})
	}))
	sockPath = sp

	badCfgDir := filepath.Join(t.TempDir(), "cfgdir")
	if err := os.MkdirAll(badCfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{
		"XDG_RUNTIME_DIR":    rtDir,
		"XDG_STATE_HOME":     t.TempDir(),
		"HERDR_FLEET_CONFIG": badCfgDir,
	}
	deps, _, errOut := testDeps(newMockHC(), env, map[string]bool{})
	rc := Run(context.Background(), []string{"station", "reload"}, deps)
	if rc != 1 {
		t.Fatalf("reload rc=%d, want 1", rc)
	}
	if reloadCalls.Load() != 0 {
		t.Fatalf("expected 0 /reload calls on invalid config, got %d", reloadCalls.Load())
	}
	if !strings.Contains(errOut.String(), "invalid config") {
		t.Fatalf("expected invalid config error, got %q", errOut.String())
	}
}

func TestCmdStationReload_LegacyStationWithoutReloadEndpoint(t *testing.T) {
	var sockPath string
	rtDir, sp := startStubStation(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(station.HealthResponse{
				SchemaVersion: station.SchemaVersion,
				OK:            true,
				PID:           4242,
				Socket:        sockPath,
				BuildID:       BuildID,
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	sockPath = sp

	env := map[string]string{
		"XDG_RUNTIME_DIR": rtDir,
		"XDG_STATE_HOME":  t.TempDir(),
	}
	deps, _, errOut := testDeps(newMockHC(), env, map[string]bool{})
	rc := Run(context.Background(), []string{"station", "reload"}, deps)
	if rc != 1 {
		t.Fatalf("reload rc=%d, want 1", rc)
	}
	if !strings.Contains(errOut.String(), "fleet station restart") {
		t.Fatalf("expected restart guidance, got %q", errOut.String())
	}
}

func TestCmdStationRestart_InvalidConfigRefusesBeforeStopping(t *testing.T) {
	badCfgDir := filepath.Join(t.TempDir(), "cfgdir")
	if err := os.MkdirAll(badCfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{
		"XDG_RUNTIME_DIR":    t.TempDir(),
		"XDG_STATE_HOME":     t.TempDir(),
		"HERDR_FLEET_CONFIG": badCfgDir,
	}
	deps, _, errOut := testDeps(newMockHC(), env, map[string]bool{})
	rc := Run(context.Background(), []string{"station", "restart"}, deps)
	if rc != 1 {
		t.Fatalf("restart rc=%d, want 1", rc)
	}
	if !strings.Contains(errOut.String(), "invalid config") {
		t.Fatalf("expected invalid config error, got %q", errOut.String())
	}
}
