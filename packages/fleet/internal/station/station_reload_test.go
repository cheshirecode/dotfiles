package station

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestServerReloadConfig_ValidatesAndAppliesWithoutDroppingSocket(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "fl-reload-srv-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	cfgPath := filepath.Join(dir, "config")
	if err := os.WriteFile(cfgPath, []byte("AUTO_RESPAWN=1\nRESPAWN_TOKENS=100000\nRESPAWN_TURNS=10\nRESPAWN_STEPS=20\nRESPAWN_CHECK_INTERVAL=30s\nRESPAWN_IDLE_GRACE=5s\nIDLE_CLOSE_GRACE=2m\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	sockPath := filepath.Join(dir, "station.sock")
	srv := NewServer(ServerConfig{
		SocketPath: sockPath,
		StateDir:   filepath.Join(dir, "state"),
		Options: ServerOptions{
			AutoRespawn:    true,
			RespawnTokens:  100000,
			RespawnTurns:   10,
			RespawnSteps:   20,
			BudgetInterval: 30 * time.Second,
			IdleGrace:      5 * time.Second,
			IdleCloseGrace: 2 * time.Minute,
			Getenv: func(k string) string {
				if k == "HERDR_FLEET_CONFIG" {
					return cfgPath
				}
				return ""
			},
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errCh := make(chan error, 1)
	go func() { errCh <- srv.Serve(ctx) }()

	client := NewClient(sockPath)
	var h1 HealthResponse
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if h, err := client.Health(ctx); err == nil && h.OK {
			h1 = h
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !h1.OK || h1.PID <= 0 {
		t.Fatalf("station did not become healthy: %+v", h1)
	}

	// Update config and reload in place.
	if err := os.WriteFile(cfgPath, []byte("AUTO_RESPAWN=0\nRESPAWN_TOKENS=222000\nRESPAWN_TURNS=42\nRESPAWN_STEPS=55\nRESPAWN_CHECK_INTERVAL=45s\nRESPAWN_IDLE_GRACE=12s\nIDLE_CLOSE_GRACE=7m\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	resp, err := client.Reload(ctx)
	if err != nil {
		t.Fatalf("Reload: %v", err)
	}
	if !resp.OK || resp.PID != h1.PID {
		t.Fatalf("unexpected reload response: %+v (want pid %d)", resp, h1.PID)
	}
	if resp.AutoRespawn {
		t.Fatalf("expected AutoRespawn=false after reload, got true")
	}
	if resp.RespawnTokens != 222000 || resp.RespawnTurns != 42 || resp.RespawnSteps != 55 {
		t.Fatalf("unexpected caps after reload: %+v", resp)
	}
	if resp.CheckInterval != "45s" || resp.IdleGrace != "12s" || resp.IdleCloseGrace != "7m0s" {
		t.Fatalf("unexpected durations after reload: %+v", resp)
	}
	if resp.RestartRequired {
		t.Fatalf("unexpected RestartRequired=true: %+v", resp)
	}

	// Socket and PID remain live after reload.
	h2, err := client.Health(ctx)
	if err != nil {
		t.Fatalf("Health after reload: %v", err)
	}
	if h2.PID != h1.PID {
		t.Fatalf("PID changed across in-place reload: %d -> %d", h1.PID, h2.PID)
	}

	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("Serve exit: %v", err)
	}
}

func TestServerReloadConfig_InvalidConfigLeavesRunningStateUnchanged(t *testing.T) {
	dir := t.TempDir()
	badCfgDir := filepath.Join(dir, "config-is-a-dir")
	if err := os.MkdirAll(badCfgDir, 0o700); err != nil {
		t.Fatal(err)
	}

	srv := NewServer(ServerConfig{
		SocketPath: filepath.Join(dir, "station.sock"),
		StateDir:   filepath.Join(dir, "state"),
		Options: ServerOptions{
			AutoRespawn:    true,
			RespawnTokens:  123456,
			RespawnTurns:   17,
			RespawnSteps:   29,
			BudgetInterval: 20 * time.Second,
			IdleGrace:      9 * time.Second,
			IdleCloseGrace: 4 * time.Minute,
		},
	})

	if _, err := srv.ReloadConfig(badCfgDir); err == nil {
		t.Fatal("expected error reloading directory as config file")
	}

	srv.budgetMu.Lock()
	defer srv.budgetMu.Unlock()
	if srv.respawnCaps.Tokens != 123456 || srv.respawnCaps.Turns != 17 || srv.respawnCaps.Steps != 29 {
		t.Fatalf("caps mutated on failed reload: %+v", srv.respawnCaps)
	}
	if !srv.autoRespawn || srv.idleGrace != 9*time.Second || srv.idleCloseGrace != 4*time.Minute {
		t.Fatalf("state mutated on failed reload")
	}
}

func TestServerReloadConfig_EnablingAutoRespawnFlagsRestartRequired(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config")
	if err := os.WriteFile(cfgPath, []byte("AUTO_RESPAWN=1\nRESPAWN_TOKENS=150000\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	srv := NewServer(ServerConfig{
		SocketPath: filepath.Join(dir, "station.sock"),
		StateDir:   filepath.Join(dir, "state"),
		Options: ServerOptions{
			AutoRespawn: false,
		},
	})

	resp, err := srv.ReloadConfig(cfgPath)
	if err != nil {
		t.Fatalf("ReloadConfig: %v", err)
	}
	if !resp.RestartRequired || !strings.Contains(resp.RestartReason, "fleet station restart") {
		t.Fatalf("expected RestartRequired with restart hint, got %+v", resp)
	}
}
