package cli

import (
	"context"
	"strings"
	"testing"
)

func TestClose_NonFleetOwnershipGuard(t *testing.T) {
	t.Parallel()

	t.Run("refuses non-fleet terminal and names argv", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		mock.getByID["t77"] = `{
			"address":"t77",
			"name":"user-shell",
			"state":"live",
			"foreground":{"name":"vim","pid":1234,"argv":["vim","notes.md"],"cwd":"/home/user"},
			"labels":{"owner":"human"}
		}`
		mock.lsJSON = `{"terminals":[{"address":"t77","name":"user-shell","state":"live"}]}`
		deps, _, stderr := testDeps(mock, map[string]string{
			"XDG_STATE_HOME": t.TempDir(),
		}, map[string]bool{"hc": true})

		rc := Run(context.Background(), []string{"close", "t77"}, deps)
		if rc != 3 {
			t.Fatalf("close non-fleet rc=%d, want 3 (stderr=%q)", rc, stderr.String())
		}
		if mock.countCmd("kill") != 0 || mock.countCmd("rm") != 0 {
			t.Fatalf("expected no kill/rm on refused close, calls=%v", mock.calls)
		}
		out := stderr.String()
		if !strings.Contains(out, "vim notes.md") {
			t.Fatalf("expected refused terminal argv in stderr, got %q", out)
		}
		if !strings.Contains(out, "--force") {
			t.Fatalf("expected --force hint in stderr, got %q", out)
		}
	})

	t.Run("refuses non-fleet terminal and falls back to foreground name", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		mock.getByID["t78"] = `{
			"address":"t78",
			"name":"user-top",
			"state":"live",
			"foreground":{"name":"htop","pid":5678},
			"labels":{}
		}`
		mock.lsJSON = `{"terminals":[{"address":"t78","name":"user-top","state":"live"}]}`
		deps, _, stderr := testDeps(mock, map[string]string{
			"XDG_STATE_HOME": t.TempDir(),
		}, map[string]bool{"hc": true})

		rc := Run(context.Background(), []string{"close", "t78"}, deps)
		if rc != 3 {
			t.Fatalf("close non-fleet rc=%d, want 3 (stderr=%q)", rc, stderr.String())
		}
		if mock.countCmd("kill") != 0 || mock.countCmd("rm") != 0 {
			t.Fatalf("expected no kill/rm on refused close, calls=%v", mock.calls)
		}
		if !strings.Contains(stderr.String(), "htop") {
			t.Fatalf("expected foreground name in stderr, got %q", stderr.String())
		}
	})

	t.Run("force overrides non-fleet refusal", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		mock.getByID["t77"] = `{
			"address":"t77",
			"name":"user-shell",
			"state":"live",
			"foreground":{"name":"vim","pid":1234,"argv":["vim","notes.md"],"cwd":"/home/user"},
			"labels":{"owner":"human"}
		}`
		mock.lsJSON = `{"terminals":[{"address":"t77","name":"user-shell","state":"live"}]}`
		deps, _, stderr := testDeps(mock, map[string]string{
			"XDG_STATE_HOME": t.TempDir(),
		}, map[string]bool{"hc": true})

		rc := Run(context.Background(), []string{"close", "--force", "t77"}, deps)
		if rc != 0 {
			t.Fatalf("close --force non-fleet rc=%d, want 0 (stderr=%q)", rc, stderr.String())
		}
		if mock.countCmd("kill") != 1 || mock.countCmd("rm") != 1 {
			t.Fatalf("expected kill and rm calls with --force, calls=%v", mock.calls)
		}
	})

	t.Run("normal fleet=1 terminal closes without force", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		mock.getByID["t80"] = `{
			"address":"t80",
			"name":"fl1-coder-80",
			"state":"live",
			"foreground":{"name":"claude","pid":999,"argv":["claude","--print"]},
			"labels":{"fleet":"1","fleet.gen":"1","fleet.lane":"fleet-coder","fleet.lineage":"lin-80"}
		}`
		mock.lsJSON = `{"terminals":[{"address":"t80","name":"fl1-coder-80","state":"live"}]}`
		deps, _, stderr := testDeps(mock, map[string]string{
			"XDG_STATE_HOME": t.TempDir(),
		}, map[string]bool{"hc": true})

		rc := Run(context.Background(), []string{"close", "t80"}, deps)
		if rc != 0 {
			t.Fatalf("close fleet=1 rc=%d, want 0 (stderr=%q)", rc, stderr.String())
		}
		if mock.countCmd("kill") != 1 || mock.countCmd("rm") != 1 {
			t.Fatalf("expected kill and rm calls for fleet=1 close, calls=%v", mock.calls)
		}
	})

	t.Run("fleet.kind=cmd tab closes without force", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		mock.getByID["t19d"] = `{
			"address":"t19d",
			"name":"go-test-cmd",
			"state":"live",
			"labels":{"fleet.kind":"cmd","fleet.parent_lineage":"lin-orch"}
		}`
		mock.lsJSON = `{"terminals":[{"address":"t19d","name":"go-test-cmd","state":"live"}]}`
		deps, _, stderr := testDeps(mock, map[string]string{
			"XDG_STATE_HOME": t.TempDir(),
		}, map[string]bool{"hc": true})

		rc := Run(context.Background(), []string{"close", "t19d"}, deps)
		if rc != 0 {
			t.Fatalf("close fleet.kind=cmd rc=%d, want 0 (stderr=%q)", rc, stderr.String())
		}
		if mock.countCmd("kill") != 1 || mock.countCmd("rm") != 1 {
			t.Fatalf("expected kill and rm calls for fleet.kind=cmd close, calls=%v", mock.calls)
		}
	})
}
