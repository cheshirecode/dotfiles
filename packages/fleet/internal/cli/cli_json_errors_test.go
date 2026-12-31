package cli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cheshirecode/fleet/internal/hc"
)

func loadSchemaErrorCodes(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "error_envelope.schema.json"))
	if err != nil {
		t.Fatalf("read error_envelope.schema.json: %v", err)
	}
	var schema struct {
		Properties struct {
			Error struct {
				Properties struct {
					Code struct {
						Enum []string `json:"enum"`
					} `json:"code"`
				} `json:"properties"`
			} `json:"error"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(data, &schema); err != nil {
		t.Fatalf("unmarshal error_envelope.schema.json: %v", err)
	}
	return schema.Properties.Error.Properties.Code.Enum
}

func assertJSONErrorEnvelope(t *testing.T, stdout, stderr string, wantCode ErrorCode) {
	t.Helper()
	if stderr != "" {
		t.Errorf("expected empty stderr with --json, got %q", stderr)
	}
	trimmed := strings.TrimSpace(stdout)
	if trimmed == "" {
		t.Fatalf("expected JSON error envelope on stdout, got empty string")
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(trimmed), &raw); err != nil {
		t.Fatalf("stdout is not valid JSON %q: %v", stdout, err)
	}
	if len(raw) != 1 {
		t.Fatalf("top-level keys = %v, want only [error]", raw)
	}
	errObj, ok := raw["error"].(map[string]any)
	if !ok {
		t.Fatalf("error field is %T, want object", raw["error"])
	}
	if len(errObj) != 2 {
		t.Fatalf("error keys = %v, want only [code message]", errObj)
	}
	code, ok := errObj["code"].(string)
	if !ok {
		t.Fatalf("error.code is %T, want string", errObj["code"])
	}
	msg, ok := errObj["message"].(string)
	if !ok || strings.TrimSpace(msg) == "" {
		t.Fatalf("error.message = %#v, want non-empty string", errObj["message"])
	}
	allowed := loadSchemaErrorCodes(t)
	if !slices.Contains(allowed, code) {
		t.Errorf("error.code %q not in error_envelope.schema.json enum %v", code, allowed)
	}
	if code != string(wantCode) {
		t.Errorf("error.code = %q, want %q (message=%q)", code, wantCode, msg)
	}
}

func TestCmdSend_JSONErrorsAndBackwardCompat(t *testing.T) {

	t.Run("usage error with --json", func(t *testing.T) {
		t.Parallel()
		deps, stdout, stderr := testDeps(newMockHC(), map[string]string{}, map[string]bool{"hc": true})
		rc := cmdSend(context.Background(), []string{"--json", "only-target"}, deps)
		if rc != 2 {
			t.Fatalf("rc=%d, want 2", rc)
		}
		assertJSONErrorEnvelope(t, stdout.String(), stderr.String(), ErrCodeUsage)
	})

	t.Run("invalid --wait-timeout with --json", func(t *testing.T) {
		t.Parallel()
		deps, stdout, stderr := testDeps(newMockHC(), map[string]string{}, map[string]bool{"hc": true})
		rc := cmdSend(context.Background(), []string{"--wait-timeout", "bogus", "--json", "t1", "hi"}, deps)
		if rc != 2 {
			t.Fatalf("rc=%d, want 2", rc)
		}
		assertJSONErrorEnvelope(t, stdout.String(), stderr.String(), ErrCodeUsage)
	})

	t.Run("secret detected with --json", func(t *testing.T) {
		t.Setenv("FLEET_TEST_SEND_SECRET", "send-secret-value-54321")
		deps, stdout, stderr := testDeps(newMockHC(), map[string]string{}, map[string]bool{"hc": true})
		rc := cmdSend(context.Background(), []string{"t1", "note with send-secret-value-54321", "--json"}, deps)
		if rc != 3 {
			t.Fatalf("rc=%d, want 3 (stdout=%q stderr=%q)", rc, stdout.String(), stderr.String())
		}
		assertJSONErrorEnvelope(t, stdout.String(), stderr.String(), ErrCodeSecretDetected)
	})

	t.Run("target not an agent with --json", func(t *testing.T) {
		t.Parallel()
		runner := fnRunner(func(_ context.Context, _ string, args ...string) ([]byte, []byte, int, error) {
			if len(args) > 0 && args[0] == "get" {
				return []byte(`{"address":"t1","name":"shell","state":"live","labels":{}}`), nil, 0, nil
			}
			return nil, nil, 0, nil
		})
		deps, stdout, stderr := sendTestDeps(runner)
		rc := cmdSend(context.Background(), []string{"--json", "t1", "hello"}, deps)
		if rc != 3 {
			t.Fatalf("rc=%d, want 3 (stdout=%q stderr=%q)", rc, stdout.String(), stderr.String())
		}
		assertJSONErrorEnvelope(t, stdout.String(), stderr.String(), ErrCodeNotAnAgent)
	})

	t.Run("target blocked with --json", func(t *testing.T) {
		t.Parallel()
		runner := fnRunner(func(_ context.Context, _ string, args ...string) ([]byte, []byte, int, error) {
			if len(args) > 0 && args[0] == "get" {
				return []byte(`{"address":"t1","name":"fl1-coder-1","state":"live","status":{"state":"blocked"},"labels":{"fleet":"1"}}`), nil, 0, nil
			}
			return nil, nil, 0, nil
		})
		deps, stdout, stderr := sendTestDeps(runner)
		rc := cmdSend(context.Background(), []string{"--json", "t1", "hello"}, deps)
		if rc != 3 {
			t.Fatalf("rc=%d, want 3 (stdout=%q stderr=%q)", rc, stdout.String(), stderr.String())
		}
		assertJSONErrorEnvelope(t, stdout.String(), stderr.String(), ErrCodeTargetBlocked)
	})

	t.Run("scope denied with --json", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		mock.getByID["t-caller"] = `{"address":"t-caller","name":"fl1-a","state":"live","labels":{"fleet":"1","fleet.scope":"repo-a"}}`
		mock.getByID["t-target"] = `{"address":"t-target","name":"fl1-b","state":"live","labels":{"fleet":"1","fleet.scope":"repo-b"}}`
		deps, stdout, stderr := testDeps(mock, map[string]string{"HC_TERMINAL_ID": "t-caller"}, map[string]bool{"hc": true})
		rc := cmdSend(context.Background(), []string{"--json", "t-target", "hello"}, deps)
		if rc != 3 {
			t.Fatalf("rc=%d, want 3 (stdout=%q stderr=%q)", rc, stdout.String(), stderr.String())
		}
		assertJSONErrorEnvelope(t, stdout.String(), stderr.String(), ErrCodeScopeDenied)
	})

	t.Run("wait-turn timeout with --json keeps exit 1 and emits timeout code", func(t *testing.T) {
		t.Parallel()
		runner := fnRunner(func(_ context.Context, _ string, args ...string) ([]byte, []byte, int, error) {
			if len(args) > 0 && args[0] == "get" {
				return []byte(`{"address":"t1","name":"fl1-coder-1","state":"live","status":{"state":"idle"},"labels":{"fleet":"1"},"turn":3}`), nil, 0, nil
			}
			return nil, nil, 0, nil
		})
		deps, stdout, stderr := sendTestDeps(runner)
		rc := cmdSend(context.Background(), []string{"--json", "--wait-turn", "--wait-timeout", "50ms", "t1", "hello"}, deps)
		if rc != 1 {
			t.Fatalf("rc=%d, want 1 (stdout=%q stderr=%q)", rc, stdout.String(), stderr.String())
		}
		assertJSONErrorEnvelope(t, stdout.String(), stderr.String(), ErrCodeTimeout)
	})

	t.Run("non-JSON keeps stderr text and empty stdout", func(t *testing.T) {
		t.Parallel()
		deps, stdout, stderr := testDeps(newMockHC(), map[string]string{}, map[string]bool{"hc": true})
		rc := cmdSend(context.Background(), []string{"only-target"}, deps)
		if rc != 2 {
			t.Fatalf("rc=%d, want 2", rc)
		}
		if stdout.Len() != 0 {
			t.Errorf("expected empty stdout without --json, got %q", stdout.String())
		}
		if !strings.Contains(stderr.String(), "fleet: send:") {
			t.Errorf("expected plain stderr text, got %q", stderr.String())
		}
	})

	t.Run("--json after -- is payload not flag", func(t *testing.T) {
		t.Parallel()
		deps, stdout, stderr := testDeps(newMockHC(), map[string]string{}, map[string]bool{"hc": true})
		rc := cmdSend(context.Background(), []string{"--", "--json"}, deps)
		if rc != 2 {
			t.Fatalf("rc=%d, want 2", rc)
		}
		if stdout.Len() != 0 {
			t.Errorf("expected empty stdout when --json follows --, got %q", stdout.String())
		}
		if !strings.Contains(stderr.String(), "fleet: send:") {
			t.Errorf("expected plain stderr text, got %q", stderr.String())
		}
	})
}

func TestCmdAwait_JSONErrorsAndBackwardCompat(t *testing.T) {

	t.Run("usage error with --json", func(t *testing.T) {
		t.Parallel()
		deps, stdout, stderr := testDeps(newMockHC(), map[string]string{}, map[string]bool{"hc": true})
		rc := cmdAwait(context.Background(), []string{"--then-send", "hi", "--json"}, deps)
		if rc != 2 {
			t.Fatalf("rc=%d, want 2", rc)
		}
		assertJSONErrorEnvelope(t, stdout.String(), stderr.String(), ErrCodeUsage)
	})

	t.Run("invalid --timeout with --json", func(t *testing.T) {
		t.Parallel()
		deps, stdout, stderr := testDeps(newMockHC(), map[string]string{}, map[string]bool{"hc": true})
		rc := cmdAwait(context.Background(), []string{"idle:t1", "--timeout", "nope", "--json"}, deps)
		if rc != 2 {
			t.Fatalf("rc=%d, want 2", rc)
		}
		assertJSONErrorEnvelope(t, stdout.String(), stderr.String(), ErrCodeUsage)
	})

	t.Run("secret detected in --then-send with --json", func(t *testing.T) {
		t.Setenv("FLEET_TEST_AWAIT_SECRET", "await-secret-value-54321")
		deps, stdout, stderr := testDeps(newMockHC(), map[string]string{}, map[string]bool{"hc": true})
		rc := cmdAwait(context.Background(), []string{"idle:t1", "--timeout", "100ms", "--then-send", "note with await-secret-value-54321", "--json"}, deps)
		if rc != 3 {
			t.Fatalf("rc=%d, want 3 (stdout=%q stderr=%q)", rc, stdout.String(), stderr.String())
		}
		assertJSONErrorEnvelope(t, stdout.String(), stderr.String(), ErrCodeSecretDetected)
	})

	t.Run("idle condition timeout with --json", func(t *testing.T) {
		t.Parallel()
		runner := fnRunner(func(_ context.Context, _ string, args ...string) ([]byte, []byte, int, error) {
			if len(args) > 0 && args[0] == "get" {
				return []byte(`{"address":"t1","name":"fl1-coder-1","state":"live","status":{"state":"working"},"labels":{"fleet":"1"},"turn":1}`), nil, 0, nil
			}
			return nil, nil, 0, nil
		})
		deps, stdout, stderr := sendTestDeps(runner)
		rc := cmdAwait(context.Background(), []string{"idle:t1", "--timeout", "40ms", "--json"}, deps)
		if rc != 1 {
			t.Fatalf("rc=%d, want 1", rc)
		}
		assertJSONErrorEnvelope(t, stdout.String(), stderr.String(), ErrCodeTimeout)
	})

	t.Run("fallback wait error with --json", func(t *testing.T) {
		t.Parallel()
		runner := fnRunner(func(_ context.Context, _ string, args ...string) ([]byte, []byte, int, error) {
			if len(args) > 0 && args[0] == "wait" {
				return nil, []byte("wait boom"), 1, errors.New("wait boom")
			}
			return nil, nil, 0, nil
		})
		deps, stdout, stderr := sendTestDeps(runner)
		rc := cmdAwait(context.Background(), []string{"--json", "t1"}, deps)
		if rc != 1 {
			t.Fatalf("rc=%d, want 1", rc)
		}
		assertJSONErrorEnvelope(t, stdout.String(), stderr.String(), ErrCodeInternal)
	})

	t.Run("non-JSON keeps stderr text and empty stdout", func(t *testing.T) {
		t.Parallel()
		deps, stdout, stderr := testDeps(newMockHC(), map[string]string{}, map[string]bool{"hc": true})
		rc := cmdAwait(context.Background(), []string{"--then-send", "hi"}, deps)
		if rc != 2 {
			t.Fatalf("rc=%d, want 2", rc)
		}
		if stdout.Len() != 0 {
			t.Errorf("expected empty stdout without --json, got %q", stdout.String())
		}
		if !strings.Contains(stderr.String(), "fleet: await:") {
			t.Errorf("expected plain stderr text, got %q", stderr.String())
		}
	})
}

func TestCmdClose_JSONErrorsAndBackwardCompat(t *testing.T) {
	t.Parallel()

	t.Run("missing target with --json", func(t *testing.T) {
		t.Parallel()
		deps, stdout, stderr := testDeps(newMockHC(), map[string]string{}, map[string]bool{"hc": true})
		rc := cmdClose(context.Background(), []string{"--json"}, deps)
		if rc != 2 {
			t.Fatalf("rc=%d, want 2", rc)
		}
		assertJSONErrorEnvelope(t, stdout.String(), stderr.String(), ErrCodeUsage)
	})

	t.Run("dry-run without --state with --json", func(t *testing.T) {
		t.Parallel()
		deps, stdout, stderr := testDeps(newMockHC(), map[string]string{}, map[string]bool{"hc": true})
		rc := cmdClose(context.Background(), []string{"--dry-run", "--json", "t1"}, deps)
		if rc != 2 {
			t.Fatalf("rc=%d, want 2", rc)
		}
		assertJSONErrorEnvelope(t, stdout.String(), stderr.String(), ErrCodeUsage)
	})

	t.Run("refuse non-fleet terminal with --json", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		mock.getByID["t1"] = `{"address":"t1","name":"user-shell","state":"live","labels":{}}`
		deps, stdout, stderr := testDeps(mock, map[string]string{}, map[string]bool{"hc": true})
		rc := cmdClose(context.Background(), []string{"--json", "t1"}, deps)
		if rc != 3 {
			t.Fatalf("rc=%d, want 3", rc)
		}
		assertJSONErrorEnvelope(t, stdout.String(), stderr.String(), ErrCodeTargetBlocked)
	})

	t.Run("kill failure with --json", func(t *testing.T) {
		t.Parallel()
		runner := fnRunner(func(_ context.Context, _ string, args ...string) ([]byte, []byte, int, error) {
			if len(args) > 0 && args[0] == "get" {
				return []byte(`{"address":"t1","name":"fl1-coder-1","state":"live","labels":{"fleet":"1","fleet.lineage":"lin-1"}}`), nil, 0, nil
			}
			if len(args) > 0 && args[0] == "ls" {
				return []byte(`{"terminals":[]}`), nil, 0, nil
			}
			if len(args) > 0 && args[0] == "kill" {
				return nil, []byte("kill failed"), 1, errors.New("kill failed")
			}
			return nil, nil, 0, nil
		})
		deps, stdout, stderr := sendTestDeps(runner)
		deps.Getenv = func(k string) string {
			if k == "XDG_STATE_HOME" {
				return t.TempDir()
			}
			return ""
		}
		rc := cmdClose(context.Background(), []string{"--json", "t1"}, deps)
		if rc != 1 {
			t.Fatalf("rc=%d, want 1", rc)
		}
		assertJSONErrorEnvelope(t, stdout.String(), stderr.String(), ErrCodeInternal)
	})

	t.Run("non-JSON keeps stderr text and empty stdout", func(t *testing.T) {
		t.Parallel()
		deps, stdout, stderr := testDeps(newMockHC(), map[string]string{}, map[string]bool{"hc": true})
		rc := cmdClose(context.Background(), []string{}, deps)
		if rc != 2 {
			t.Fatalf("rc=%d, want 2", rc)
		}
		if stdout.Len() != 0 {
			t.Errorf("expected empty stdout without --json, got %q", stdout.String())
		}
		if !strings.Contains(stderr.String(), "fleet: close:") {
			t.Errorf("expected plain stderr text, got %q", stderr.String())
		}
	})
}

func TestCmdReport_JSONErrorsAndBackwardCompat(t *testing.T) {

	t.Run("missing message with --json", func(t *testing.T) {
		t.Parallel()
		deps, stdout, stderr := testDeps(newMockHC(), map[string]string{}, map[string]bool{"hc": true})
		rc := cmdReport(context.Background(), []string{"--json"}, deps)
		if rc != 2 {
			t.Fatalf("rc=%d, want 2", rc)
		}
		assertJSONErrorEnvelope(t, stdout.String(), stderr.String(), ErrCodeUsage)
	})

	t.Run("secret detected with --json", func(t *testing.T) {
		t.Setenv("FLEET_TEST_REPORT_SECRET", "report-secret-value-54321")
		deps, stdout, stderr := testDeps(newMockHC(), map[string]string{"HC_TERMINAL_ID": "t1"}, map[string]bool{"hc": true})
		rc := cmdReport(context.Background(), []string{"--json", "done", "note with report-secret-value-54321"}, deps)
		if rc != 3 {
			t.Fatalf("rc=%d, want 3 (stdout=%q stderr=%q)", rc, stdout.String(), stderr.String())
		}
		assertJSONErrorEnvelope(t, stdout.String(), stderr.String(), ErrCodeSecretDetected)
	})

	t.Run("HC_TERMINAL_ID unset with --json", func(t *testing.T) {
		t.Parallel()
		deps, stdout, stderr := testDeps(newMockHC(), map[string]string{}, map[string]bool{"hc": true})
		rc := cmdReport(context.Background(), []string{"--json", "done", "ok"}, deps)
		if rc != 2 {
			t.Fatalf("rc=%d, want 2", rc)
		}
		assertJSONErrorEnvelope(t, stdout.String(), stderr.String(), ErrCodeUsage)
	})

	t.Run("no parent terminal with --json", func(t *testing.T) {
		t.Parallel()
		mock := newMockHC()
		mock.getByID["t1"] = `{"address":"t1","name":"fl1-coder-1","state":"live","labels":{"fleet":"1"}}`
		deps, stdout, stderr := testDeps(mock, map[string]string{"HC_TERMINAL_ID": "t1"}, map[string]bool{"hc": true})
		rc := cmdReport(context.Background(), []string{"--json", "done", "ok"}, deps)
		if rc != 3 {
			t.Fatalf("rc=%d, want 3", rc)
		}
		assertJSONErrorEnvelope(t, stdout.String(), stderr.String(), ErrCodeTargetBlocked)
	})

	t.Run("deliver error with --json", func(t *testing.T) {
		t.Parallel()
		runner := fnRunner(func(_ context.Context, _ string, args ...string) ([]byte, []byte, int, error) {
			if len(args) > 0 && args[0] == "get" && len(args) > 1 && args[1] == "t1" {
				return []byte(`{"address":"t1","name":"fl1-coder-1","state":"live","parent":"p1","labels":{"fleet":"1"}}`), nil, 0, nil
			}
			if len(args) > 0 && args[0] == "get" && len(args) > 1 && args[1] == "p1" {
				return []byte(`{"address":"p1","name":"fl1-orch","state":"live","labels":{"fleet":"1"}}`), nil, 0, nil
			}
			if len(args) > 0 && args[0] == "send" {
				return nil, []byte("deliver failed"), 1, errors.New("deliver failed")
			}
			return nil, nil, 0, nil
		})
		deps, stdout, stderr := sendTestDeps(runner)
		deps.Getenv = func(k string) string {
			if k == "HC_TERMINAL_ID" {
				return "t1"
			}
			return ""
		}
		rc := cmdReport(context.Background(), []string{"--json", "done", "ok"}, deps)
		if rc != 1 {
			t.Fatalf("rc=%d, want 1", rc)
		}
		assertJSONErrorEnvelope(t, stdout.String(), stderr.String(), ErrCodeInternal)
	})

	t.Run("non-JSON keeps stderr text and empty stdout", func(t *testing.T) {
		t.Parallel()
		deps, stdout, stderr := testDeps(newMockHC(), map[string]string{}, map[string]bool{"hc": true})
		rc := cmdReport(context.Background(), []string{}, deps)
		if rc != 2 {
			t.Fatalf("rc=%d, want 2", rc)
		}
		if stdout.Len() != 0 {
			t.Errorf("expected empty stdout without --json, got %q", stdout.String())
		}
		if !strings.Contains(stderr.String(), "fleet: report:") {
			t.Errorf("expected plain stderr text, got %q", stderr.String())
		}
	})
}

var _ = hc.ErrTargetBlocked
