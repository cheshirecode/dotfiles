package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cheshirecode/fleet/internal/mail"
	"github.com/cheshirecode/fleet/internal/station"
)

// w9OverBudgetTerminal returns a mock hc record for an idle opencode peer
// over the respawn threshold, with an optional parent lineage label.
func w9OverBudgetTerminal(lineage, parentLineage string) string {
	labels := `{"fleet.gen":"1","fleet.lane":"fleet-coder","fleet.lineage":"` + lineage + `","fleet.harness":"opencode"`
	if parentLineage != "" {
		labels += `,"fleet.parent_lineage":"` + parentLineage + `"`
	}
	labels += `}`
	return `{"address":"t4","name":"fl0-coder-1","parent":"t1","cwd":"/repo","status":{"state":"idle"},"labels":` + labels + `}`
}

// w9StartupCfg writes a fleet config with a small startup line and returns
// its path.
func w9StartupCfg(t *testing.T, dir string) string {
	t.Helper()
	path := filepath.Join(dir, "fleet.cfg")
	body := "STARTUP_TOKENS=1000\nFIRST_REPLY_TOKENS=2000\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write startup cfg: %v", err)
	}
	return path
}

// w9DoctorDeps builds doctor deps pointed at stateBase with an empty config.
func w9DoctorDeps(t *testing.T, stateBase string) (Deps, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	cfgPath := filepath.Join(stateBase, "empty.cfg")
	if err := os.WriteFile(cfgPath, []byte(""), 0o600); err != nil {
		t.Fatalf("write empty cfg: %v", err)
	}
	return testDeps(newMockHC(), map[string]string{
		"HERDR_FLEET_CONFIG": cfgPath,
		"XDG_STATE_HOME":     stateBase,
	}, map[string]bool{"hc": true, "claude": true})
}

// TestCycle_StartupTooBig covers the ADR-0016 item-4 pre-check: over the
// startup line the cycle refuses before spawning (no new tab, no retry
// loop), records the hold, and notifies the parent lineage else the lineage
// itself. Dry-run is unaffected, and a successful cycle clears the hold.
func TestCycle_StartupTooBig(t *testing.T) {
	t.Parallel()

	t.Run("refuses without spawning and notices the parent", func(t *testing.T) {
		t.Parallel()
		stateBase := t.TempDir()
		mock := newMockHC()
		mock.getByID["fl0-coder-1"] = w9OverBudgetTerminal("lin-big", "lin-parent")
		mock.getByID["t4"] = mock.getByID["fl0-coder-1"]
		mock.readByID["t4"] = "160.0K (16%) · $0.10\n"
		deps, out, stderr := testDeps(mock, map[string]string{
			"HERDR_FLEET_CONFIG": w9StartupCfg(t, stateBase),
			"XDG_STATE_HOME":     stateBase,
		}, map[string]bool{"hc": true})
		deps.ExecCmd = func(_ context.Context, _ string, _ ...string) ([]byte, []byte, int, error) {
			return nil, nil, 128, nil
		}

		rc := Run(context.Background(), []string{"cycle", "fl0-coder-1", "--force"}, deps)
		if rc != 3 {
			t.Fatalf("rc = %d, want 3 (stdout=%q stderr=%q)", rc, out.String(), stderr.String())
		}
		if !strings.Contains(stderr.String(), "startup_too_big") {
			t.Fatalf("stderr %q missing startup_too_big", stderr.String())
		}
		if !strings.Contains(stderr.String(), "no replacement started") {
			t.Fatalf("stderr %q must state that no replacement started", stderr.String())
		}
		if got := mock.countCmd("run"); got != 0 {
			t.Fatalf("run count = %d, want 0 (no new tab, no retry loop)", got)
		}
		if got := mock.countCmd("kill"); got != 0 {
			t.Fatalf("kill count = %d, want 0", got)
		}

		stateDir := filepath.Join(stateBase, "herdr-fleet")
		stops, err := station.LoadStops(stateDir, station.StopReasonStartupTooBig)
		if err != nil || len(stops) != 1 || stops[0].Lineage != "lin-big" {
			t.Fatalf("stops = %+v, %v; want one startup_too_big hold for lin-big", stops, err)
		}
		msgs, err := mail.Inbox(stateDir, "lin-parent", true)
		if err != nil || len(msgs) != 1 {
			t.Fatalf("parent inbox = %+v, %v; want exactly the startup notice", msgs, err)
		}
		if !strings.Contains(msgs[0].Body, "startup_too_big") || !strings.Contains(msgs[0].Body, "lin-big") {
			t.Fatalf("notice body %q must name the lineage and the reason", msgs[0].Body)
		}
	})

	t.Run("notice falls back to the lineage's own mailbox", func(t *testing.T) {
		t.Parallel()
		stateBase := t.TempDir()
		mock := newMockHC()
		mock.getByID["fl0-coder-1"] = w9OverBudgetTerminal("lin-big2", "")
		mock.getByID["t4"] = mock.getByID["fl0-coder-1"]
		mock.readByID["t4"] = "160.0K (16%) · $0.10\n"
		deps, _, _ := testDeps(mock, map[string]string{
			"HERDR_FLEET_CONFIG": w9StartupCfg(t, stateBase),
			"XDG_STATE_HOME":     stateBase,
		}, map[string]bool{"hc": true})
		deps.ExecCmd = func(_ context.Context, _ string, _ ...string) ([]byte, []byte, int, error) {
			return nil, nil, 128, nil
		}

		if rc := Run(context.Background(), []string{"cycle", "fl0-coder-1", "--force"}, deps); rc != 3 {
			t.Fatalf("rc = %d, want 3", rc)
		}
		stateDir := filepath.Join(stateBase, "herdr-fleet")
		msgs, err := mail.Inbox(stateDir, "lin-big2", true)
		if err != nil || len(msgs) != 1 || !strings.Contains(msgs[0].Body, "startup_too_big") {
			t.Fatalf("own inbox = %+v, %v; want exactly the startup notice", msgs, err)
		}
	})

	t.Run("dry-run is unaffected", func(t *testing.T) {
		t.Parallel()
		stateBase := t.TempDir()
		mock := newMockHC()
		mock.getByID["fl0-coder-1"] = w9OverBudgetTerminal("lin-dry", "lin-parent")
		mock.getByID["t4"] = mock.getByID["fl0-coder-1"]
		mock.readByID["t4"] = "160.0K (16%) · $0.10\n"
		deps, out, _ := testDeps(mock, map[string]string{
			"HERDR_FLEET_CONFIG": w9StartupCfg(t, stateBase),
			"XDG_STATE_HOME":     stateBase,
		}, map[string]bool{"hc": true})
		deps.ExecCmd = func(_ context.Context, _ string, _ ...string) ([]byte, []byte, int, error) {
			return nil, nil, 128, nil
		}

		if rc := Run(context.Background(), []string{"cycle", "fl0-coder-1", "--dry-run"}, deps); rc != 0 {
			t.Fatalf("dry-run rc = %d, want 0", rc)
		}
		if got := mock.countCmd("run"); got != 0 {
			t.Fatalf("dry-run run count = %d, want 0", got)
		}
		if _, err := os.Stat(filepath.Join(stateBase, "herdr-fleet", "respawn", "stops.json")); !os.IsNotExist(err) {
			t.Fatalf("dry-run must not record a hold (stat err = %v)", err)
		}
		if !strings.Contains(out.String(), "[dry-run]") {
			t.Fatalf("expected dry-run plan output, got %q", out.String())
		}
	})

	t.Run("a successful cycle clears the hold", func(t *testing.T) {
		t.Parallel()
		stateBase := t.TempDir()
		stateDir := filepath.Join(stateBase, "herdr-fleet")
		if err := station.SaveStop(stateDir, station.StopRecord{
			Lineage: "lin-clear",
			Reason:  station.StopReasonStartupTooBig,
			Detail:  "stale hold from an earlier refusal",
		}); err != nil {
			t.Fatalf("seed stop: %v", err)
		}

		mock := newMockHC()
		mock.runJSON = `{"address":"t12","name":"fl0-coder-1","state":"live"}`
		mock.getByID["fl0-coder-1"] = w9OverBudgetTerminal("lin-clear", "lin-parent")
		mock.getByID["t4"] = mock.getByID["fl0-coder-1"]
		mock.readByID["t4"] = "160.0K (16%) · $0.10\n"
		mock.getByID["t12"] = `{"address":"t12","state":"live","first_message":{"sent":true}}`
		mock.lsJSON = `{"terminals":[{"address":"t4","name":"fl0-coder-1","state":"live"}]}`
		deps, out, stderr := testDeps(mock, map[string]string{
			"HERDR_FLEET_CONFIG": filepath.Join(stateBase, "empty.cfg"),
			"XDG_STATE_HOME":     stateBase,
		}, map[string]bool{"hc": true})
		deps.ExecCmd = func(_ context.Context, _ string, _ ...string) ([]byte, []byte, int, error) {
			return nil, nil, 128, nil
		}

		if err := os.WriteFile(filepath.Join(stateBase, "empty.cfg"), []byte(""), 0o600); err != nil {
			t.Fatalf("write empty cfg: %v", err)
		}
		rc := Run(context.Background(), []string{"cycle", "fl0-coder-1", "--force", "--json"}, deps)
		if rc != 0 {
			t.Fatalf("cycle rc = %d, want 0 (stdout=%q stderr=%q)", rc, out.String(), stderr.String())
		}
		stops, err := station.LoadStops(stateDir, station.StopReasonStartupTooBig)
		if err != nil || len(stops) != 0 {
			t.Fatalf("stops after successful cycle = %+v, %v; want none", stops, err)
		}
	})
}

// TestDoctor_StormAndStartupRows covers the ADR-0016 doctor rows: absent
// never reads as ok, and broken rows name the stopped/held lineages and fail
// the doctor.
func TestDoctor_StormAndStartupRows(t *testing.T) {
	t.Parallel()

	stateBase := t.TempDir()

	// Absent: no storm.json, no stops.json.
	deps, out, _ := w9DoctorDeps(t, stateBase)
	if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 0 {
		t.Fatalf("doctor rc = %d, want 0 (out=%s)", rc, out.String())
	}
	if !strings.Contains(out.String(), "; respawn storms: absent") {
		t.Fatalf("output %q missing absent storm row", out.String())
	}
	if !strings.Contains(out.String(), "; startup holds: absent") {
		t.Fatalf("output %q missing absent startup-holds row", out.String())
	}

	// Ok: both files exist, nothing active.
	stateDir := filepath.Join(stateBase, "herdr-fleet")
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		t.Fatalf("mkdir state: %v", err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "storm.json"), []byte("{}\n"), 0o600); err != nil {
		t.Fatalf("seed storm.json: %v", err)
	}
	if err := station.SaveStop(stateDir, station.StopRecord{
		Lineage: "lin-gone",
		Reason:  station.StopReasonStorm,
	}); err != nil {
		t.Fatalf("seed non-startup stop: %v", err)
	}
	deps, out, _ = w9DoctorDeps(t, stateBase)
	if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 0 {
		t.Fatalf("doctor rc = %d, want 0 with no active stops (out=%s)", rc, out.String())
	}
	if !strings.Contains(out.String(), "; respawn storms: ok (0)") {
		t.Fatalf("output %q missing ok storm row", out.String())
	}
	if !strings.Contains(out.String(), "; startup holds: ok (0)") {
		t.Fatalf("output %q missing ok startup-holds row", out.String())
	}

	// Broken: a storm-stopped lineage and a startup hold.
	g := station.NewStormGuard(station.StormGuardOptions{StatePath: filepath.Join(stateDir, "storm.json")})
	for i := 0; i < 4; i++ {
		g.Record("lin-stormy", time.Now().UTC())
	}
	if err := station.SaveStop(stateDir, station.StopRecord{
		Lineage: "lin-big",
		Reason:  station.StopReasonStartupTooBig,
		Detail:  "estimated 90000 tokens (first reply 100 + handoff 269700 bytes/3) over startup line 1000",
	}); err != nil {
		t.Fatalf("seed startup hold: %v", err)
	}
	deps, out, _ = w9DoctorDeps(t, stateBase)
	if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 1 {
		t.Fatalf("doctor rc = %d, want 1 with broken rows (out=%s)", rc, out.String())
	}
	if !strings.Contains(out.String(), "respawn storms: broken (1): lin-stormy") {
		t.Fatalf("output %q missing broken storm row", out.String())
	}
	if !strings.Contains(out.String(), "fleet cycle --clear lin-stormy") {
		t.Fatalf("output %q must name the clear command", out.String())
	}
	if !strings.Contains(out.String(), "startup holds: broken (1): lin-big") {
		t.Fatalf("output %q missing broken startup-holds row", out.String())
	}
	if !strings.Contains(out.String(), "startup hold: lin-big refused with startup_too_big") {
		t.Fatalf("output %q missing the per-lineage startup hold line", out.String())
	}
}

// TestDoctor_CorruptStormJSON proves doctor reports unknown and exits 1 when
// storm.json contains corrupt JSON instead of silently reporting ok (0).
func TestDoctor_CorruptStormJSON(t *testing.T) {
	t.Parallel()

	stateBase := t.TempDir()
	stateDir := filepath.Join(stateBase, "herdr-fleet")
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		t.Fatalf("mkdir state: %v", err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "storm.json"), []byte("{corrupt"), 0o600); err != nil {
		t.Fatalf("write corrupt storm.json: %v", err)
	}
	deps, out, _ := w9DoctorDeps(t, stateBase)
	if rc := Run(context.Background(), []string{"doctor"}, deps); rc != 1 {
		t.Fatalf("doctor rc = %d, want 1 with corrupt storm.json (out=%s)", rc, out.String())
	}
	if !strings.Contains(out.String(), "respawn storms: unknown") {
		t.Fatalf("output %q missing unknown storm row for corrupt storm.json", out.String())
	}
	if strings.Contains(out.String(), "respawn storms: ok") {
		t.Fatalf("output %q must not report ok for corrupt storm.json", out.String())
	}
}
