package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/cheshirecode/fleet/internal/brief"
	"github.com/cheshirecode/fleet/internal/hc"
)

// ADR-0015 §1 exit codes. Across multiple targets, 1 wins over 3, then 2.
const (
	ExitOK      = 0
	ExitError   = 1
	ExitTimeout = 2
	ExitBlocked = 3
)

// ErrorCode is a stable, machine-readable CLI error identifier per ADR-0015 §§1,6.
type ErrorCode string

// Canonical ADR-0015 error codes. Every constant added here must also be listed
// in ErrorCodes and testdata/error_envelope.schema.json.
const (
	ErrCodeUsage          ErrorCode = "usage_error"
	ErrCodeInternal       ErrorCode = "internal_error"
	ErrCodeNotFound       ErrorCode = "not_found"
	ErrCodeNotAnAgent     ErrorCode = "not_an_agent"
	ErrCodeTargetBlocked  ErrorCode = "target_blocked"
	ErrCodeUnavailable    ErrorCode = "unavailable"
	ErrCodeTimeout        ErrorCode = "timeout"
	ErrCodeBadBrief       ErrorCode = "bad_brief"
	ErrCodeSecretDetected ErrorCode = "secret_detected"
	ErrCodeScopeDenied    ErrorCode = "scope_denied"
)

// ErrorCodeSpec describes one entry in the canonical ErrorCodes table.
type ErrorCodeSpec struct {
	Code        ErrorCode
	ExitCode    int
	Description string
}

// ErrorCodes is the single canonical registry of ADR-0015 error codes.
// Tests verify every entry is unique, well-formed, exercised through JSONError,
// and matches testdata/error_envelope.schema.json.
var ErrorCodes = []ErrorCodeSpec{
	{
		Code:        ErrCodeUsage,
		ExitCode:    ExitError,
		Description: "Invalid command syntax, flag, or argument.",
	},
	{
		Code:        ErrCodeInternal,
		ExitCode:    ExitError,
		Description: "Unexpected internal error.",
	},
	{
		Code:        ErrCodeNotFound,
		ExitCode:    ExitError,
		Description: "Requested target or resource was not found.",
	},
	{
		Code:        ErrCodeNotAnAgent,
		ExitCode:    ExitError,
		Description: "Target terminal is not a fleet-managed agent tab (ADR-0015 §2).",
	},
	{
		Code:        ErrCodeTargetBlocked,
		ExitCode:    ExitBlocked,
		Description: "Target terminal is blocked and refused delivery (ADR-0015 §§1,2).",
	},
	{
		Code:        ErrCodeUnavailable,
		ExitCode:    ExitError,
		Description: "Required backend or station daemon is unavailable (ADR-0015 §2).",
	},
	{
		Code:        ErrCodeTimeout,
		ExitCode:    ExitTimeout,
		Description: "Command deadline expired before completion (ADR-0015 §1).",
	},
	{
		Code:        ErrCodeBadBrief,
		ExitCode:    ExitError,
		Description: "Task brief failed validation or exceeded size cap (ADR-0015 §5).",
	},
	{
		Code:        ErrCodeSecretDetected,
		ExitCode:    ExitBlocked,
		Description: "Payload was refused because a secret pattern was detected.",
	},
	{
		Code:        ErrCodeScopeDenied,
		ExitCode:    ExitBlocked,
		Description: "Caller scope cannot reach the target terminal.",
	},
}

// ErrorDetail is the inner object of an ADR-0015 §1 JSON error envelope.
type ErrorDetail struct {
	Code    ErrorCode `json:"code"`
	Message string    `json:"message"`
}

// ErrorEnvelope is the ADR-0015 §1 JSON error shape: {"error":{"code","message"}}.
type ErrorEnvelope struct {
	Error ErrorDetail `json:"error"`
}

// JSONError builds an ADR-0015 §1 error envelope for code and message.
func JSONError(code ErrorCode, message string) ErrorEnvelope {
	return ErrorEnvelope{
		Error: ErrorDetail{
			Code:    code,
			Message: message,
		},
	}
}

// WriteJSONError writes an ADR-0015 §1 error envelope as a single JSON line to w.
func WriteJSONError(w io.Writer, code ErrorCode, message string) error {
	return json.NewEncoder(w).Encode(JSONError(code, message))
}

// hasJSONFlag reports whether args contain --json before "--".
func hasJSONFlag(args []string) bool {
	for _, arg := range args {
		if arg == "--" {
			return false
		}
		if arg == "--json" {
			return true
		}
	}
	return false
}

// errorCodeOrDefault returns ErrorCodeFor(err) when known, else fallback.
func errorCodeOrDefault(err error, fallback ErrorCode) ErrorCode {
	if code, ok := ErrorCodeFor(err); ok {
		return code
	}
	return fallback
}

// emitCmdError writes a canonical JSONError envelope on stdout when jsonOut is
// true, or msg verbatim on stderr otherwise, returning exitCode in both cases.
func emitCmdError(deps Deps, jsonOut bool, code ErrorCode, msg string, exitCode int) int {
	if jsonOut {
		_ = WriteJSONError(deps.Stdout, code, msg)
		return exitCode
	}
	_, _ = fmt.Fprintln(deps.Stderr, msg)
	return exitCode
}

// ExitCodeFor returns the ADR-0015 §1 exit code registered for code, defaulting
// to ExitError (1) if code is unknown.
func ExitCodeFor(code ErrorCode) int {
	for _, spec := range ErrorCodes {
		if spec.Code == code {
			return spec.ExitCode
		}
	}
	return ExitError
}

// ErrorCodeFor maps known sentinel errors to their canonical ErrorCode.
func ErrorCodeFor(err error) (ErrorCode, bool) {
	switch {
	case err == nil:
		return "", false
	case errors.Is(err, hc.ErrTargetBlocked):
		return ErrCodeTargetBlocked, true
	case errors.Is(err, hc.ErrNotAnAgent):
		return ErrCodeNotAnAgent, true
	case errors.Is(err, brief.ErrBadBrief):
		return ErrCodeBadBrief, true
	case errors.Is(err, context.DeadlineExceeded):
		return ErrCodeTimeout, true
	default:
		return "", false
	}
}

// ResolveExitCode combines per-target exit codes according to ADR-0015 §1:
// 1 wins over 3, then 2, then 0.
func ResolveExitCode(codes ...int) int {
	best := ExitOK
	for _, c := range codes {
		switch c {
		case ExitError:
			return ExitError
		case ExitBlocked:
			best = ExitBlocked
		case ExitTimeout:
			if best == ExitOK {
				best = ExitTimeout
			}
		case ExitOK:
		default:
			return ExitError
		}
	}
	return best
}
