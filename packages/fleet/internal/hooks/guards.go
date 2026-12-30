// ADR-0017 hook guards: bounded stdin reads so a wedged harness cannot hang
// the pre-tool hook, and a secret boundary that keeps credentials out of shell
// commands and outbound text. Findings never echo secret values.
package hooks

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Errors callers can fail open on with a context notice.
var (
	// ErrHookTimeout means stdin did not arrive within the harness deadline.
	ErrHookTimeout = errors.New("hooks: stdin read exceeded deadline")
	// ErrStdinTooLarge means stdin exceeded the harness size cap.
	ErrStdinTooLarge = errors.New("hooks: stdin exceeded size limit")
)

// Read deadlines and stdin caps per harness. Package vars so tests can
// shorten them; production defaults are 2s/1MiB generally and 850ms/64KiB
// for codex.
var (
	readDeadlineDefault = 2 * time.Second
	readDeadlineCodex   = 850 * time.Millisecond
	stdinCapDefault     = 1 << 20 // 1 MiB
	stdinCapCodex       = 64 << 10
)

// ReadWithDeadline reads all of r bounded by the harness's deadline and stdin
// cap. It returns ErrHookTimeout on deadline and ErrStdinTooLarge when stdin
// exceeds the cap, so callers can fail open with a context notice instead of
// hanging an agent.
func ReadWithDeadline(r io.Reader, harness string) ([]byte, error) {
	deadline, cap := readDeadlineDefault, stdinCapDefault
	if normalizeHarness(harness) == "codex" {
		deadline, cap = readDeadlineCodex, stdinCapCodex
	}

	ctx, cancel := context.WithTimeout(context.Background(), deadline)
	defer cancel()

	type result struct {
		data []byte
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		data, err := io.ReadAll(io.LimitReader(r, int64(cap)+1))
		ch <- result{data: data, err: err}
	}()
	select {
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("%w (%s)", ErrHookTimeout, harness)
		}
		return nil, ctx.Err()
	case res := <-ch:
		if res.err != nil {
			return nil, fmt.Errorf("hooks: read stdin: %w", res.err)
		}
		if len(res.data) > cap {
			return nil, fmt.Errorf("%w: stdin is %d bytes, cap is %d (%s)", ErrStdinTooLarge, len(res.data), cap, harness)
		}
		return res.data, nil
	}
}

func normalizeHarness(harness string) string {
	return strings.ToLower(strings.TrimSpace(harness))
}

// ---- Secret boundary ----

// SecretFinding reports one suspected secret boundary violation. Detail names
// the rule and the offending env var NAME; it never contains a secret value.
type SecretFinding struct {
	// Kind is "env-var-echo" or "secret-literal".
	Kind string
	// Detail is a human-readable explanation safe to print.
	Detail string
}

const secretKindEnvEcho = "env-var-echo"
const secretKindLiteral = "secret-literal"

// Secret literal matches require at least this many characters, to skip short
// or human-word values.
const secretMinValueLen = 12

var (
	// secretEnvRefRe matches shell references ($VAR, ${VAR}); candidates are
	// filtered by isSecretEnvName.
	secretEnvRefRe = regexp.MustCompile(`\$\{?([A-Za-z_][A-Za-z0-9_]*)\}?`)
	// secretPrintenvRe matches env/printenv targeting a credential-shaped var name.
	secretPrintenvRe = regexp.MustCompile(`(?i)\b(env|printenv)\b(?:\s+-[A-Za-z0-9]+)*\s+[A-Za-z_0-9]*(secret|token|password|api[_-]?key)[A-Za-z_0-9]*`)
	// secretPipeDumpRe matches env-dump tools piped into a filter for credential names.
	secretPipeDumpRe = regexp.MustCompile(`(?i)\b(env|printenv|set|export|declare)\b[^;&\n]*\|\s*(?:grep|rg|zg|awk|sed)\b[^;&\n]*(secret|token|password|api[_-]?key)`)
	// secretAssignRe matches shell assignment/export forms targeting a credential-shaped var name.
	secretAssignRe = regexp.MustCompile(`(?i)\b(set|export|declare)\b(?:\s+-[A-Za-z0-9]+)*\s+[A-Za-z_0-9]*(?:secret|token|password|api[_-]?key)[A-Za-z0-9_]*=`)
	// isSecretEnvName reports whether a var name is credential-shaped.
	isSecretEnvName = regexp.MustCompile(`(?i)(secret|token|password|api_key)`).MatchString
)

// CheckSecrets scans text for secret boundary violations: shell references or
// dumps of credential-shaped env vars, and literal occurrences of loaded env
// secret values (>= 12 chars from vars matching SECRET/TOKEN/PASSWORD/API_KEY).
// Findings never echo secret values.
func CheckSecrets(text string) []SecretFinding {
	var findings []SecretFinding

	for _, m := range secretEnvRefRe.FindAllStringSubmatch(text, -1) {
		if isSecretEnvName(m[1]) {
			findings = append(findings, SecretFinding{
				Kind:   secretKindEnvEcho,
				Detail: fmt.Sprintf("shell command references credential-shaped env var $%s", m[1]),
			})
		}
	}
	for _, re := range []*regexp.Regexp{secretPrintenvRe, secretPipeDumpRe, secretAssignRe} {
		for _, m := range re.FindAllStringSubmatch(text, -1) {
			word := m[1]
			if len(m) > 2 && m[2] != "" {
				word = m[1] + " ... " + m[2]
			}
			findings = append(findings, SecretFinding{
				Kind:   secretKindEnvEcho,
				Detail: fmt.Sprintf("shell command dumps or filters the environment for credential-shaped names (%s)", word),
			})
		}
	}
	for _, m := range loadedSecretLiterals(text) {
		findings = append(findings, SecretFinding{
			Kind:   secretKindLiteral,
			Detail: fmt.Sprintf("text contains the loaded value of credential-shaped env var %s", m),
		})
	}
	return findings
}

// loadedSecretLiterals returns the env var NAMES whose values (>= 12 chars)
// appear in text.
func loadedSecretLiterals(text string) []string {
	var names []string
	for _, kv := range os.Environ() {
		eq := strings.IndexByte(kv, '=')
		if eq <= 0 {
			continue
		}
		name, value := kv[:eq], kv[eq+1:]
		if len(value) < secretMinValueLen || !isSecretEnvName(name) {
			continue
		}
		if strings.Contains(text, value) {
			names = append(names, name)
		}
	}
	return names
}

// secretsDenyReason renders findings into a deny reason. Only variable NAMES
// are included; values never are.
func secretsDenyReason(findings []SecretFinding) string {
	var parts []string
	for _, f := range findings {
		parts = append(parts, f.Detail)
	}
	return "possible secret exposure: " + strings.Join(parts, "; ")
}

// evaluateShellSecrets is wired into evaluateShell: a non-empty return value
// is a deny reason.
func evaluateShellSecrets(command string) string {
	if findings := CheckSecrets(command); len(findings) > 0 {
		return secretsDenyReason(findings)
	}
	return ""
}

// evaluateEditSecrets is wired into evaluateEdit: it scans all string values
// in the edit payload (recursively across maps/slices) with CheckSecrets so
// secret literals cannot bypass the guard on allowed scratch paths.
func evaluateEditSecrets(args map[string]any) string {
	var b strings.Builder
	collectArgStrings(args, &b)
	if b.Len() == 0 {
		return ""
	}
	if findings := CheckSecrets(b.String()); len(findings) > 0 {
		return secretsDenyReason(findings)
	}
	return ""
}

func collectArgStrings(v any, buf *strings.Builder) {
	switch x := v.(type) {
	case string:
		if x != "" {
			buf.WriteString(x)
			buf.WriteByte('\n')
		}
	case []any:
		for _, el := range x {
			collectArgStrings(el, buf)
		}
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			collectArgStrings(x[k], buf)
		}
	}
}

// ---- Deterministic redaction for copied notes (ADR-0017 item 4) ----

// Redaction placeholders carry at most the credential-shaped variable NAME,
// never a value: names are what findings already print, while values never
// reappear in any output.
const (
	redactedValueFmt = "[REDACTED:%s]"
	redactedRefFmt   = "[REDACTED-ENV-REF:%s]"
)

// RedactSecrets returns text with secret-boundary matches replaced by fixed,
// deterministic placeholders: every occurrence of a loaded credential-shaped
// env value (>= secretMinValueLen) becomes [REDACTED:<VARNAME>], and shell
// references to credential-shaped vars ($VAR, ${VAR}) become
// [REDACTED-ENV-REF:<VARNAME>]. No secret value survives in the output and
// the same input always yields the same output (no randomness). It is meant
// for copied bridge notes and respawn handoffs.
func RedactSecrets(text string) string {
	out := text
	for _, kv := range secretEnvValues() {
		out = strings.ReplaceAll(out, kv.value, fmt.Sprintf(redactedValueFmt, kv.name))
	}
	out = secretEnvRefRe.ReplaceAllStringFunc(out, func(match string) string {
		m := secretEnvRefRe.FindStringSubmatch(match)
		if len(m) < 2 || !isSecretEnvName(m[1]) {
			return match
		}
		return fmt.Sprintf(redactedRefFmt, m[1])
	})
	return out
}

type secretKV struct{ name, value string }

// secretEnvValues returns the loaded credential-shaped env values eligible
// for redaction, longest value first (name as tiebreak) so a value that
// contains another value is replaced wholly instead of leaving the shorter
// one to rewrite the placeholder.
func secretEnvValues() []secretKV {
	var out []secretKV
	for _, kv := range os.Environ() {
		eq := strings.IndexByte(kv, '=')
		if eq <= 0 {
			continue
		}
		name, value := kv[:eq], kv[eq+1:]
		if len(value) < secretMinValueLen || !isSecretEnvName(name) {
			continue
		}
		out = append(out, secretKV{name: name, value: value})
	}
	sort.Slice(out, func(i, j int) bool {
		if len(out[i].value) != len(out[j].value) {
			return len(out[i].value) > len(out[j].value)
		}
		return out[i].name < out[j].name
	})
	return out
}
