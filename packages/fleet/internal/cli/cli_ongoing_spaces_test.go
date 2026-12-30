package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cheshirecode/fleet/internal/hc"
)

type spaceDocRunner struct {
	docJSON   string
	templates []hc.Template
	terms     []hc.Terminal
	runTerm   hc.Terminal
	lastRun   []string
}

func (r *spaceDocRunner) RunWithInput(ctx context.Context, dir string, stdin []byte, args ...string) ([]byte, []byte, int, error) {
	if len(args) > 0 && args[0] == "connect" {
		var req struct {
			ID     int64  `json:"id"`
			Method string `json:"method"`
		}
		_ = json.Unmarshal(stdin, &req)
		if req.Method == "doc.get" {
			resp := map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"version": 1,
					"value":   json.RawMessage(r.docJSON),
				},
			}
			b, _ := json.Marshal(resp)
			return b, nil, 0, nil
		}
		if req.Method == "doc.set" {
			resp := map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  map[string]any{"version": 2},
			}
			b, _ := json.Marshal(resp)
			return b, nil, 0, nil
		}
	}
	return r.Run(ctx, dir, args...)
}

func (r *spaceDocRunner) Run(_ context.Context, _ string, args ...string) ([]byte, []byte, int, error) {
	if len(args) == 0 {
		return nil, nil, 0, nil
	}
	switch args[0] {
	case "templates":
		b, _ := json.Marshal(map[string]any{"templates": r.templates})
		return b, nil, 0, nil
	case "ls":
		b, _ := json.Marshal(map[string]any{"terminals": r.terms})
		return b, nil, 0, nil
	case "get":
		if len(args) >= 2 {
			for _, t := range r.terms {
				if t.Address == args[1] || t.Name == args[1] {
					b, _ := json.Marshal(t)
					return b, nil, 0, nil
				}
			}
			if r.runTerm.Address != "" && (args[1] == r.runTerm.Address || args[1] == r.runTerm.Name) {
				b, _ := json.Marshal(r.runTerm)
				return b, nil, 0, nil
			}
		}
		return []byte("{}"), nil, 0, nil
	case "run":
		r.lastRun = append([]string{}, args...)
		b, _ := json.Marshal(r.runTerm)
		return b, nil, 0, nil
	case "read":
		return []byte("> ready\n"), nil, 0, nil
	default:
		return []byte("{}"), nil, 0, nil
	}
}

func TestCmdNew_SpaceNameResolution(t *testing.T) {
	doc := `{"spaces":[
		{"id":"sp_personal","name":"personal-tasks","folder":""},
		{"id":"sp_dup1","name":"dup-space","folder":""},
		{"id":"sp_dup2","name":"dup-space","folder":""}
	]}`

	newDeps := func(r *spaceDocRunner) (Deps, *bytes.Buffer, *bytes.Buffer) {
		var out, errBuf bytes.Buffer
		tmp := t.TempDir()
		deps := Deps{
			Client:   hc.New(r),
			Stdout:   &out,
			Stderr:   &errBuf,
			Getwd:    func() (string, error) { return tmp, nil },
			LookPath: func(name string) (string, error) { return "/bin/" + name, nil },
			Getenv: func(k string) string {
				switch k {
				case "HOME":
					return tmp
				case "HERDR_FLEET_STATE":
					return filepath.Join(tmp, "state")
				case "HERDR_FLEET_CONFIG":
					return filepath.Join(tmp, "missing.toml")
				case "HC_TERMINAL_ID":
					return ""
				default:
					return ""
				}
			},
		}
		return deps, &out, &errBuf
	}

	t.Run("unique space name resolves to space ID", func(t *testing.T) {
		r := &spaceDocRunner{
			docJSON:   doc,
			templates: []hc.Template{{Name: "fleet-orchestrator"}},
			runTerm: hc.Terminal{
				Address:      "tNew1",
				Name:         "fl0-orchestrator-1",
				State:        "live",
				Status:       &hc.Status{State: "idle"},
				FirstMessage: &hc.FirstMessage{Sent: true},
				Labels:       map[string]string{"fleet": "1"},
			},
		}
		deps, _, errBuf := newDeps(r)
		rc := Run(context.Background(), []string{"new", "--detached", "--lane", "orchestrator", "--space", "personal-tasks", "--", "coord"}, deps)
		if rc != 0 {
			t.Fatalf("rc=%d, stderr=%s", rc, errBuf.String())
		}
		joined := strings.Join(r.lastRun, " ")
		if !strings.Contains(joined, "herdr.space=sp_personal") {
			t.Fatalf("expected herdr.space=sp_personal in hc run args, got: %s", joined)
		}
	})

	t.Run("duplicate space name fails closed with exit 2", func(t *testing.T) {
		r := &spaceDocRunner{
			docJSON:   doc,
			templates: []hc.Template{{Name: "fleet-orchestrator"}},
		}
		deps, _, errBuf := newDeps(r)
		rc := Run(context.Background(), []string{"new", "--detached", "--lane", "orchestrator", "--space", "dup-space", "--", "coord"}, deps)
		if rc != 2 {
			t.Fatalf("expected rc=2 on duplicate space name, got %d (stderr=%s)", rc, errBuf.String())
		}
		if !strings.Contains(errBuf.String(), "ambiguous") {
			t.Fatalf("expected ambiguous error, got: %s", errBuf.String())
		}
		if len(r.lastRun) != 0 {
			t.Fatalf("hc run must not execute on ambiguous space name, got: %v", r.lastRun)
		}
	})

	t.Run("missing space name fails closed with exit 2", func(t *testing.T) {
		r := &spaceDocRunner{
			docJSON:   doc,
			templates: []hc.Template{{Name: "fleet-orchestrator"}},
		}
		deps, _, errBuf := newDeps(r)
		rc := Run(context.Background(), []string{"new", "--detached", "--lane", "orchestrator", "--space", "nonexistent", "--", "coord"}, deps)
		if rc != 2 {
			t.Fatalf("expected rc=2 on missing space name, got %d (stderr=%s)", rc, errBuf.String())
		}
		if len(r.lastRun) != 0 {
			t.Fatalf("hc run must not execute on missing space name, got: %v", r.lastRun)
		}
	})
}

func TestCmdList_RendersSpaceName(t *testing.T) {
	doc := `{"spaces":[{"id":"sp_worklog","name":"worklog","folder":""}]}`
	r := &spaceDocRunner{
		docJSON: doc,
		terms: []hc.Terminal{
			{
				Address: "t1",
				Name:    "fl0-orchestrator-1",
				State:   "live",
				Labels: map[string]string{
					"fleet.gen":     "0",
					"fleet.lane":    "fleet-orchestrator",
					"fleet.harness": "agy",
					"herdr.space":   "sp_worklog",
				},
			},
		},
	}
	var out, errBuf bytes.Buffer
	deps := Deps{
		Client: hc.New(r),
		Stdout: &out,
		Stderr: &errBuf,
		Getenv: func(string) string { return "" },
	}
	if rc := Run(context.Background(), []string{"ls"}, deps); rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, errBuf.String())
	}
	if !strings.Contains(out.String(), "worklog") {
		t.Fatalf("expected resolved space name 'worklog' in fleet ls output, got:\n%s", out.String())
	}
}

func TestDoctorPinnedSpaces_FourStates(t *testing.T) {
	tmp := t.TempDir()
	mkDeps := func(script, docsJSON string) Deps {
		return Deps{
			Getenv: func(k string) string {
				switch k {
				case "HERDR_PINNED_SPACES_SCRIPT":
					return script
				case "HERDR_DOCS_JSON":
					return docsJSON
				case "HOME":
					return tmp
				default:
					return ""
				}
			},
			LookPath: func(string) (string, error) { return "", os.ErrNotExist },
			Getwd:    func() (string, error) { return tmp, nil },
		}
	}

	t.Run("absent when script missing", func(t *testing.T) {
		var out bytes.Buffer
		sum, broken := doctorPinnedSpaces(context.Background(), mkDeps("", ""), &out)
		if broken || sum != "; spaces: absent" {
			t.Fatalf("got sum=%q broken=%v, want absent/false", sum, broken)
		}
	})

	t.Run("ok when script reports ok", func(t *testing.T) {
		s := filepath.Join(tmp, "ok.sh")
		_ = os.WriteFile(s, []byte("#!/usr/bin/env bash\necho 'ok: pinned space (name=worklog)'\nexit 0\n"), 0o755)
		var out bytes.Buffer
		sum, broken := doctorPinnedSpaces(context.Background(), mkDeps(s, ""), &out)
		if broken || sum != "; spaces: ok" {
			t.Fatalf("got sum=%q broken=%v", sum, broken)
		}
	})

	t.Run("broken when script reports missing", func(t *testing.T) {
		s := filepath.Join(tmp, "broken.sh")
		_ = os.WriteFile(s, []byte("#!/usr/bin/env bash\necho 'missing: pinned space (name=worklog)'\nexit 1\n"), 0o755)
		var out bytes.Buffer
		sum, broken := doctorPinnedSpaces(context.Background(), mkDeps(s, ""), &out)
		if !broken || sum != "; spaces: broken" {
			t.Fatalf("got sum=%q broken=%v", sum, broken)
		}
	})

	t.Run("unknown when script exits unexpectedly", func(t *testing.T) {
		s := filepath.Join(tmp, "unk.sh")
		_ = os.WriteFile(s, []byte("#!/usr/bin/env bash\necho 'weird output'\nexit 0\n"), 0o755)
		var out bytes.Buffer
		sum, broken := doctorPinnedSpaces(context.Background(), mkDeps(s, ""), &out)
		if !broken || sum != "; spaces: unknown" {
			t.Fatalf("got sum=%q broken=%v", sum, broken)
		}
	})
}
