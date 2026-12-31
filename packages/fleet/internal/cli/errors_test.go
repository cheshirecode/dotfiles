package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"testing"

	"github.com/cheshirecode/fleet/internal/brief"
	"github.com/cheshirecode/fleet/internal/hc"
)

var errorCodePattern = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

func TestErrorCodesUniqueAndValid(t *testing.T) {
	if len(ErrorCodes) == 0 {
		t.Fatal("ErrorCodes registry must not be empty")
	}
	seen := make(map[ErrorCode]struct{}, len(ErrorCodes))
	for _, spec := range ErrorCodes {
		if spec.Code == "" {
			t.Fatalf("empty error code in ErrorCodes")
		}
		if !errorCodePattern.MatchString(string(spec.Code)) {
			t.Errorf("code %q must match %s", spec.Code, errorCodePattern)
		}
		if _, dup := seen[spec.Code]; dup {
			t.Errorf("duplicate error code %q in ErrorCodes", spec.Code)
		}
		seen[spec.Code] = struct{}{}

		switch spec.ExitCode {
		case ExitError, ExitTimeout, ExitBlocked:
		default:
			t.Errorf("code %q has invalid ADR-0015 exit code %d (want 1, 2, or 3)", spec.Code, spec.ExitCode)
		}
		if spec.Description == "" {
			t.Errorf("code %q has empty description", spec.Code)
		}
		if got := ExitCodeFor(spec.Code); got != spec.ExitCode {
			t.Errorf("ExitCodeFor(%q) = %d, want %d", spec.Code, got, spec.ExitCode)
		}
	}
	if got := ExitCodeFor("unknown_code_xyz"); got != ExitError {
		t.Errorf("ExitCodeFor(unknown) = %d, want %d", got, ExitError)
	}
}

func TestJSONErrorShapeAllCodes(t *testing.T) {
	for _, spec := range ErrorCodes {
		t.Run(string(spec.Code), func(t *testing.T) {
			msg := fmt.Sprintf("detail for %s", spec.Code)
			env := JSONError(spec.Code, msg)
			if env.Error.Code != spec.Code || env.Error.Message != msg {
				t.Fatalf("JSONError(%q, %q) = %+v", spec.Code, msg, env)
			}

			var buf bytes.Buffer
			if err := WriteJSONError(&buf, spec.Code, msg); err != nil {
				t.Fatalf("WriteJSONError(%q): %v", spec.Code, err)
			}

			var raw map[string]any
			if err := json.Unmarshal(buf.Bytes(), &raw); err != nil {
				t.Fatalf("unmarshal %q: %v", buf.String(), err)
			}
			if len(raw) != 1 {
				t.Fatalf("top-level keys = %d (%v), want 1 (error)", len(raw), raw)
			}
			inner, ok := raw["error"].(map[string]any)
			if !ok {
				t.Fatalf("error field is %T, want object", raw["error"])
			}
			if len(inner) != 2 {
				t.Fatalf("error keys = %d (%v), want 2 (code, message)", len(inner), inner)
			}
			if inner["code"] != string(spec.Code) {
				t.Errorf("error.code = %v, want %q", inner["code"], spec.Code)
			}
			if inner["message"] != msg {
				t.Errorf("error.message = %v, want %q", inner["message"], msg)
			}
		})
	}
}

func TestErrorEnvelopeSchemaMatchesRegistry(t *testing.T) {
	schemaPath := filepath.Join("testdata", "error_envelope.schema.json")
	data, err := os.ReadFile(schemaPath)
	if err != nil {
		t.Fatalf("read %s: %v", schemaPath, err)
	}

	var schema struct {
		Type                 string   `json:"type"`
		Required             []string `json:"required"`
		AdditionalProperties bool     `json:"additionalProperties"`
		Properties           struct {
			Error struct {
				Type                 string   `json:"type"`
				Required             []string `json:"required"`
				AdditionalProperties bool     `json:"additionalProperties"`
				Properties           struct {
					Code struct {
						Type string   `json:"type"`
						Enum []string `json:"enum"`
					} `json:"code"`
					Message struct {
						Type string `json:"type"`
					} `json:"message"`
				} `json:"properties"`
			} `json:"error"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(data, &schema); err != nil {
		t.Fatalf("unmarshal schema: %v", err)
	}
	if schema.Type != "object" || schema.AdditionalProperties || !slices.Equal(schema.Required, []string{"error"}) {
		t.Fatalf("unexpected top-level schema constraints: %+v", schema)
	}
	errObj := schema.Properties.Error
	if errObj.Type != "object" || errObj.AdditionalProperties || !slices.Equal(errObj.Required, []string{"code", "message"}) {
		t.Fatalf("unexpected error object schema constraints: %+v", errObj)
	}
	if errObj.Properties.Code.Type != "string" || errObj.Properties.Message.Type != "string" {
		t.Fatalf("unexpected code/message schema types: %+v", errObj.Properties)
	}

	want := make([]string, len(ErrorCodes))
	for i, spec := range ErrorCodes {
		want[i] = string(spec.Code)
	}
	if !slices.Equal(errObj.Properties.Code.Enum, want) {
		t.Fatalf("schema code enum %v != ErrorCodes %v", errObj.Properties.Code.Enum, want)
	}
}

func TestErrorCodeFor(t *testing.T) {
	tests := []struct {
		name   string
		err    error
		want   ErrorCode
		wantOK bool
	}{
		{"nil", nil, "", false},
		{"target_blocked", hc.ErrTargetBlocked, ErrCodeTargetBlocked, true},
		{"wrapped_target_blocked", fmt.Errorf("send: %w", hc.ErrTargetBlocked), ErrCodeTargetBlocked, true},
		{"not_an_agent", hc.ErrNotAnAgent, ErrCodeNotAnAgent, true},
		{"bad_brief", brief.ErrBadBrief, ErrCodeBadBrief, true},
		{"deadline_exceeded", context.DeadlineExceeded, ErrCodeTimeout, true},
		{"unknown", fmt.Errorf("something else"), "", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := ErrorCodeFor(tc.err)
			if got != tc.want || ok != tc.wantOK {
				t.Errorf("ErrorCodeFor(%v) = (%q, %v), want (%q, %v)", tc.err, got, ok, tc.want, tc.wantOK)
			}
		})
	}
}

func TestResolveExitCodePrecedence(t *testing.T) {
	tests := []struct {
		name  string
		codes []int
		want  int
	}{
		{"empty", nil, ExitOK},
		{"all_ok", []int{ExitOK, ExitOK}, ExitOK},
		{"timeout_over_ok", []int{ExitOK, ExitTimeout}, ExitTimeout},
		{"blocked_over_timeout", []int{ExitTimeout, ExitBlocked}, ExitBlocked},
		{"error_over_blocked", []int{ExitBlocked, ExitError}, ExitError},
		{"error_over_all", []int{ExitOK, ExitTimeout, ExitBlocked, ExitError}, ExitError},
		{"unknown_nonzero_as_error", []int{ExitTimeout, 4}, ExitError},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := ResolveExitCode(tc.codes...); got != tc.want {
				t.Errorf("ResolveExitCode(%v) = %d, want %d", tc.codes, got, tc.want)
			}
		})
	}
}
