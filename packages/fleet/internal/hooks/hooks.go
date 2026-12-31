// Package hooks implements the fleet-orchestrator guard: a policy that blocks
// hands-on file edits and mutating shell commands in fleet-orchestrator
// sessions, per-harness pre-tool payload adapters, and an idempotent
// multi-harness installer.
package hooks

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

const (
	// LaneOrchestrator is the only lane the guard restricts.
	LaneOrchestrator = "fleet-orchestrator"

	// EnvAllowDirect bypasses the guard for the calling session.
	EnvAllowDirect = "FLEET_ALLOW_DIRECT"
	// EnvLane carries the session's resolved fleet lane (see agent.Exec).
	EnvLane = "FLEET_LANE"
	// EnvTerminalID carries the herdr terminal id inside fleet sessions.
	EnvTerminalID = "HC_TERMINAL_ID"

	// HookName identifies the guard hook group in installed configs.
	HookName = "fleet-orchestrator-guard"

	// DecisionAllow / DecisionDeny are the two policy verdicts.
	DecisionAllow = "allow"
	DecisionDeny  = "deny"
)

// Input is the harness-agnostic pre-tool call.
type Input struct {
	Tool string
	Args map[string]any
}

// Decision is the policy verdict for one tool call.
type Decision struct {
	Decision string `json:"decision"`
	Reason   string `json:"reason,omitempty"`
}

// PolicyEnv supplies environment lookups so evaluation is unit-testable.
// LaneLookup optionally resolves the caller's lane via hc when FLEET_LANE is
// unset; it must return "" when the lane cannot be determined.
type PolicyEnv struct {
	Getenv     func(string) string
	LaneLookup func(ctx context.Context, termID string) (string, error)
}

// Evaluate applies the orchestrator guard policy to one tool call.
//
// Non-orchestrator sessions pass through with zero subprocesses: FLEET_LANE
// settles it, and only an unset lane plus a set HC_TERMINAL_ID triggers the
// optional hc lookup.
func Evaluate(ctx context.Context, in Input, env PolicyEnv) Decision {
	getenv := env.Getenv
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	if getenv(EnvAllowDirect) == "1" {
		return Decision{Decision: DecisionAllow}
	}

	lane := strings.TrimSpace(getenv(EnvLane))
	if lane == "" {
		if termID := strings.TrimSpace(getenv(EnvTerminalID)); termID != "" && env.LaneLookup != nil {
			if resolved, err := env.LaneLookup(ctx, termID); err == nil {
				lane = strings.TrimSpace(resolved)
			}
		}
	}
	if lane != LaneOrchestrator {
		return Decision{Decision: DecisionAllow}
	}

	switch classifyTool(in.Tool) {
	case kindEdit:
		return evaluateEdit(in.Args)
	case kindRead:
		return evaluateRead(in.Args)
	case kindShell:
		return evaluateShell(in.Args)
	case kindWeb:
		return Decision{
			Decision: DecisionDeny,
			Reason:   fmt.Sprintf("fleet-orchestrator guard: direct web-research tool %q is blocked. %s", in.Tool, delegationHint()),
		}
	case kindUnknownTool:
		return Decision{Decision: DecisionDeny, Reason: unparseablePayloadReason}
	default:
		return Decision{Decision: DecisionAllow}
	}
}

const unparseablePayloadReason = "fleet-orchestrator guard: could not parse the tool name from this hook payload; failing closed for " + LaneOrchestrator + " sessions (set " + EnvAllowDirect + "=1 to override, or report this as a fleet bug)"

func delegationHint() string {
	return "orchestrator sessions must delegate hands-on work: spawn a lane session with `fleet new` (use `--role mechanic|coder` for LLM work) or message one with `fleet send`, or use `fleet run -- <cmd...>` for deterministic zero-LLM shell tasks. To bypass this guard, set " + EnvAllowDirect + "=1"
}

// Tool classification.

type toolKind int

const (
	kindEdit toolKind = iota
	kindShell
	kindRead // read tools — allowed for direct read-only inspection (repo, config, /tmp, ~/.gemini)
	kindWeb
	kindOther
	kindUnknownTool
)

var editTools = map[string]bool{
	"write_file":                 true,
	"edit_file":                  true,
	"replace_file_content":       true,
	"multi_replace_file_content": true,
	"write_to_file":              true,
	"write":                      true,
	"edit":                       true,
	"multiedit":                  true,
	"notebookedit":               true,
	"replace":                    true,
	"patch":                      true,
}

var shellTools = map[string]bool{
	"run_command":       true,
	"bash":              true,
	"run_shell_command": true,
}

// readTools are read-only inspection tools allowed directly in orchestrator
// sessions (including /tmp, ~/.config, ~/.gemini, and repo paths). Mutating
// writes/edits remain restricted via kindEdit and pathAllowed.
var readTools = map[string]bool{
	"read_file": true,
	"read":      true,
	"readfile":  true,
	"view_file": true,
	"view":      true,
	"cat_file":  true,
	"grep":      true,
	"glob":      true,
	"search":    true,
}

var webTools = map[string]bool{
	"search_web":       true,
	"websearch":        true,
	"webfetch":         true,
	"read_url_content": true,
	"web_search":       true,
	"web_fetch":        true,
}

func classifyTool(tool string) toolKind {
	name := strings.ToLower(strings.TrimSpace(tool))
	if name == "" {
		return kindUnknownTool
	}
	switch {
	case editTools[name]:
		return kindEdit
	case shellTools[name]:
		return kindShell
	case readTools[name]:
		return kindRead
	case webTools[name]:
		return kindWeb
	default:
		return kindOther
	}
}

// Edit policy.

func evaluateEdit(args map[string]any) Decision {
	if reason := evaluateEditSecrets(args); reason != "" {
		return Decision{
			Decision: DecisionDeny,
			Reason:   "fleet-orchestrator guard: " + reason + ". " + delegationHint(),
		}
	}
	path := argPath(args)
	if path == "" {
		return Decision{
			Decision: DecisionDeny,
			Reason:   "fleet-orchestrator guard: could not determine the target path of this file edit; failing closed. " + delegationHint(),
		}
	}
	if pathAllowed(path) {
		return Decision{Decision: DecisionAllow}
	}
	return Decision{
		Decision: DecisionDeny,
		Reason:   fmt.Sprintf("fleet-orchestrator guard: direct edit of %q is blocked. %s", path, delegationHint()),
	}
}

// evaluateRead permits direct read-only inspection tools (read_file,
// view_file, grep, glob, search, ...) across /tmp, local config (~/.config,
// ~/.gemini), and repo paths. Mutating writes and edits stay restricted by
// evaluateEdit.
func evaluateRead(_ map[string]any) Decision {
	return Decision{Decision: DecisionAllow}
}

// pathAllowed reports whether an edit or read target is in a permitted scratch
// area: /tmp, the fleet state directory, or an Antigravity brain directory.
func pathAllowed(path string) bool {
	p := filepath.Clean(path)
	if p == "/tmp" || strings.HasPrefix(p, "/tmp/") {
		return true
	}
	if strings.Contains(p, "/.local/state/herdr-fleet/") || strings.HasSuffix(p, "/.local/state/herdr-fleet") {
		return true
	}
	if idx := strings.Index(p, "/.gemini/antigravity"); idx >= 0 {
		rest := p[idx+len("/.gemini/antigravity"):]
		// rest looks like "<suffix>/brain..." with the suffix (if any) not
		// itself a path: e.g. "-1/brain/x" or "/brain/x".
		if rest == "/brain" {
			return true
		}
		if brainIdx := strings.Index(rest, "/brain/"); brainIdx >= 0 && !strings.Contains(rest[:brainIdx], "/") {
			return true
		}
	}
	return false
}

// argPath extracts the edit target from common tool-argument spellings.
func argPath(args map[string]any) string {
	for _, key := range []string{
		"file_path", "filePath",
		"notebook_path", "notebookPath",
		"target_file", "targetFile", "TargetFile",
		"path", "Path", "filename", "file",
	} {
		if v, ok := args[key]; ok {
			if s, ok := v.(string); ok && s != "" {
				return s
			}
		}
	}
	return ""
}

// Shell policy.

func evaluateShell(args map[string]any) Decision {
	command := argCommand(args)
	if command == "" {
		return Decision{
			Decision: DecisionDeny,
			Reason:   "fleet-orchestrator guard: could not parse the shell command from this hook payload; failing closed. " + delegationHint(),
		}
	}
	if reason := checkSubstitution(command); reason != "" {
		return Decision{
			Decision: DecisionDeny,
			Reason:   "fleet-orchestrator guard: " + reason + ". " + delegationHint(),
		}
	}
	if reason := evaluateShellSecrets(command); reason != "" {
		return Decision{
			Decision: DecisionDeny,
			Reason:   "fleet-orchestrator guard: " + reason + ". " + delegationHint(),
		}
	}
	for _, seg := range splitSegments(command) {
		if allowed, reason := segmentAllowed(seg); !allowed {
			return Decision{
				Decision: DecisionDeny,
				Reason:   "fleet-orchestrator guard: " + reason + ". " + delegationHint(),
			}
		}
	}
	return Decision{Decision: DecisionAllow}
}

// checkSubstitution denies command substitution ($(...), backticks) and
// process substitution (<(...), >(...)) outside single quotes: their payload
// executes and would be invisible to the per-segment allowlist. Inside double
// quotes substitution still executes, so only single quotes are safe.
// Backslash escapes are modeled like bash: outside single quotes (including
// inside double quotes) a backslash makes the next byte literal, so \' is a
// literal quote and never toggles the single-quote state.
func checkSubstitution(cmd string) string {
	inSingle, inDouble := false, false
	for i := 0; i < len(cmd); i++ {
		c := cmd[i]
		if c == '\'' && !inDouble {
			inSingle = !inSingle
			continue
		}
		if inSingle {
			continue
		}
		if c == '\\' {
			i++ // escaped byte is literal (\' does not quote; \$ does not substitute)
			continue
		}
		if c == '"' {
			inDouble = !inDouble
			continue
		}
		switch {
		case !inDouble && c == '$' && i+1 < len(cmd) && cmd[i+1] == '\'':
			return "ANSI-C quoting $'...' is not allowed"
		case c == '$' && i+1 < len(cmd) && cmd[i+1] == '(':
			return "command substitution $(...) is not allowed"
		case c == '`':
			return "backtick command substitution is not allowed"
		case (c == '<' || c == '>') && i+1 < len(cmd) && cmd[i+1] == '(':
			return "process substitution is not allowed"
		}
	}
	return ""
}

// argCommand extracts the command string from common shell-argument spellings.
func argCommand(args map[string]any) string {
	for _, key := range []string{
		"command", "cmd", "script", "shell_command", "shellCommand",
		"commandLine", "CommandLine",
	} {
		if v, ok := args[key]; ok {
			if s, ok := v.(string); ok && s != "" {
				return s
			}
		}
	}
	return ""
}

// approvedStandalone are non-mutating, read-only shell commands a coordinator
// may run directly. tail, find, and zg are handled in segmentAllowed so
// blocking (tail -f) and mutating (find -delete/-exec, zg index) forms stay
// denied.
var approvedStandalone = map[string]bool{
	"ls": true, "which": true,
	"pwd": true, "stat": true, "file": true, "test": true, "[": true,
	"echo": true, "printf": true, "true": true, "false": true,
	"cat": true, "head": true, "wc": true,
	"grep": true, "rg": true,
}

var knownDenials = map[string]string{
	"hc":         "raw hc commands are not allowed here — orchestrate with fleet (new/send/read/stop/close/report) instead",
	"sleep":      "foreground waits block the coordinator turn — dispatch async via fleet new/send and yield the turn",
	"watch":      "foreground waits block the coordinator turn — dispatch async via fleet new/send and yield the turn",
	"rm":         "file deletion is hands-on work",
	"mv":         "file moves are hands-on work",
	"cp":         "file copies are hands-on work",
	"mkdir":      "file creation is hands-on work",
	"touch":      "file creation is hands-on work",
	"sed":        "in-place text editing (e.g. sed -i) is hands-on work",
	"tee":        "writing files from the shell is hands-on work",
	"chmod":      "permission changes are hands-on work",
	"chown":      "ownership changes are hands-on work",
	"ln":         "link creation is hands-on work",
	"tar":        "archive mutation is hands-on work",
	"curl":       "network fetches from the shell are hands-on work",
	"wget":       "network fetches from the shell are hands-on work",
	"gh":         "forge commands are hands-on work",
	"go":         "build/test commands are hands-on work",
	"npm":        "build/test commands are hands-on work",
	"pnpm":       "build/test commands are hands-on work",
	"yarn":       "build/test commands are hands-on work",
	"pytest":     "test commands are hands-on work",
	"cargo":      "build/test commands are hands-on work",
	"make":       "build commands are hands-on work",
	"python":     "script execution is hands-on work",
	"python3":    "script execution is hands-on work",
	"pip":        "package mutation is hands-on work",
	"ruff":       "lint/fix commands are hands-on work",
	"shellcheck": "lint commands are hands-on work",
}

var fleetOrchestratorAllowed = map[string]bool{
	"new": true, "send": true, "read": true, "stop": true, "close": true,
	"cycle": true, "ls": true, "status": true, "get": true, "tree": true,
	"telemetry": true, "who": true, "discover": true, "gen": true,
	"mail": true, "report": true, "busy": true, "bridge": true,
	"ready-to-cycle": true, "ready-to-close": true, "doctor": true, "sweep": true,
	"layout": true, "merge": true,
	"board":   true, // ADR-0026: internal fleet kanban board
	"help":    true, // P0-1: CLI usage discovery
	"route":   true, // B1: ADR-0025 §4 zero-LLM deterministic router probe
	"run":     true, // ADR-0021: non-LLM command tabs (fleet.kind=cmd)
	"station": true, // Owner directive: allow orchestrators to manage/reload station daemon
}

var fleetOrchestratorDenials = map[string]string{
	"await":      "fleet await blocks the coordinator turn; dispatch async with fleet new/send and yield the turn so fleet report wakes you",
	"agent-exec": "fleet agent-exec starts an interactive agent session directly; delegate with fleet new instead",
	"setup":      "fleet setup mutates harness configuration and is not allowed in orchestrator sessions",
	"hook":       "fleet hook is an internal hook handler and is not an orchestrator control command",
}

var gitReadOnly = map[string]bool{
	"status": true, "diff": true, "log": true, "show": true,
	"branch": true, "rev-parse": true, "ls-files": true,
}

var dockerReadOnly = map[string]bool{
	"ps": true, "images": true, "inspect": true, "logs": true,
}

var findMutating = map[string]bool{
	"-delete": true, "-exec": true, "-execdir": true, "-ok": true, "-okdir": true,
	"-fprint": true, "-fprint0": true, "-fprintf": true, "-fls": true,
}

var gitBranchDenyFlags = map[string]bool{
	"-d": true, "-D": true, "-m": true, "-M": true, "-c": true, "-C": true,
	"-u": true, "--delete": true, "--move": true, "--copy": true,
	"--set-upstream-to": true, "--unset-upstream": true,
}

var gitBranchReadOnlyFlags = map[string]bool{
	"-a": true, "--all": true, "-r": true, "--remotes": true,
	"-v": true, "-vv": true, "--list": true, "--show-current": true,
	"--contains": true, "--merged": true, "--no-merged": true,
	"--format": true, "--sort": true, "--points-at": true, "--color": true,
}

// gitBranchAllowed accepts only read-only `git branch` invocations: no
// arguments at all (plain listing), read-only flags, or value-taking read-only
// flags. A bare branch name creates a branch, so it is denied.
func gitBranchAllowed(args []string) (bool, string) {
	valueFlags := map[string]bool{
		"--format": true, "--sort": true, "--contains": true,
		"--merged": true, "--no-merged": true, "--points-at": true,
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "-") {
			if idx := strings.Index(a, "="); idx > 0 {
				if gitBranchDenyFlags[a[:idx]] {
					return false, fmt.Sprintf("git branch flag %q is mutating", a[:idx])
				}
				continue
			}
			if gitBranchDenyFlags[a] {
				return false, fmt.Sprintf("git branch flag %q is mutating", a)
			}
			if !gitBranchReadOnlyFlags[a] {
				return false, fmt.Sprintf("git branch flag %q is not on the read-only allowlist", a)
			}
			if valueFlags[a] && i+1 < len(args) {
				i++ // consume the flag's value (a ref or format string)
			}
			continue
		}
		return false, fmt.Sprintf("git branch %q would create or modify a branch", a)
	}
	return true, ""
}

// tailHasFollow reports whether tail args request follow mode (-f, -F,
// --follow, --follow=..., or combined short flags containing f/F).
// Scanning stops at "--".
func tailHasFollow(args []string) (bool, string) {
	for _, a := range args {
		unquoted := strings.Trim(a, `'"`)
		if unquoted == "--" {
			break
		}
		if unquoted == "-" || !strings.HasPrefix(unquoted, "-") {
			continue
		}
		if unquoted == "-f" || unquoted == "-F" || unquoted == "--follow" || strings.HasPrefix(unquoted, "--follow=") {
			return true, unquoted
		}
		if !strings.HasPrefix(unquoted, "--") && strings.ContainsAny(unquoted[1:], "fF") {
			return true, unquoted
		}
	}
	return false, ""
}

// segmentAllowed checks one chained/piped shell segment. It reports the raw
// failing token in the reason so the deny message names the offending command.
func segmentAllowed(seg string) (bool, string) {
	if reason := checkRedirect(seg); reason != "" {
		return false, reason
	}
	fields := stripRedirectTokens(strings.Fields(seg))
	i := 0
	for i < len(fields) && isEnvAssignment(fields[i]) {
		i++
	}
	if i >= len(fields) {
		return true, "" // empty segment or pure env assignment
	}
	name := filepath.Base(fields[i])
	args := fields[i+1:]
	switch name {
	case "fleet":
		if len(args) == 0 {
			return false, `fleet subcommand "" is not on the orchestrator fast/async allowlist`
		}
		sub := args[0]
		if strings.HasPrefix(sub, "-") {
			if (sub == "--help" || sub == "-h") && len(args) == 1 {
				return true, ""
			}
			return false, fmt.Sprintf("fleet flags before subcommand (%q) are not allowed on the orchestrator allowlist", sub)
		}
		if reason, denied := fleetOrchestratorDenials[sub]; denied {
			return false, reason
		}
		if fleetOrchestratorAllowed[sub] {
			if sub == "run" {
				if reason := checkFleetRunPayload(args[1:]); reason != "" {
					return false, reason
				}
			}
			return true, ""
		}
		return false, fmt.Sprintf("fleet subcommand %q is not on the orchestrator fast/async allowlist", sub)
	case "tail":
		if follow, flag := tailHasFollow(args); follow {
			return false, fmt.Sprintf("tail %s blocks the coordinator turn — dispatch async via fleet new/send and yield the turn", flag)
		}
		return true, ""
	case "git":
		gargs := args
		for len(gargs) > 0 && gargs[0] == "-C" {
			if len(gargs) < 2 {
				return false, "git -C requires a directory argument"
			}
			gargs = gargs[2:]
		}
		if len(gargs) == 0 {
			return false, "git requires a read-only subcommand"
		}
		if !gitReadOnly[gargs[0]] {
			return false, fmt.Sprintf("git subcommand %q is mutating or not read-only", gargs[0])
		}
		if gargs[0] == "branch" {
			if allowed, reason := gitBranchAllowed(gargs[1:]); !allowed {
				return false, reason
			}
		}
		return true, ""
	case "docker":
		if len(args) > 0 && dockerReadOnly[args[0]] {
			return true, ""
		}
		sub := "-"
		if len(args) > 0 {
			sub = args[0]
		}
		return false, fmt.Sprintf("docker subcommand %q is mutating or not read-only", sub)
	case "find":
		for _, a := range args {
			if findMutating[a] {
				return false, fmt.Sprintf("find primary %q mutates the filesystem", a)
			}
		}
		return true, ""
	case "zg":
		if len(args) > 0 && args[0] == "index" {
			return false, "zg index mutates the workspace index (.zvec-grep/); delegate indexing to a worker lane"
		}
		return true, ""
	}
	if approvedStandalone[name] {
		return true, ""
	}
	if hint, ok := knownDenials[name]; ok {
		return false, fmt.Sprintf("command %q is not allowed: %s", name, hint)
	}
	return false, fmt.Sprintf("command %q is not on the orchestrator read-only allowlist", name)
}

// checkFleetRunPayload applies a minimal fail-closed check to the payload
// after `fleet run ... -- <cmd...>`. evaluateShell already runs
// checkSubstitution, evaluateShellSecrets, splitSegments, and checkRedirect on
// the full command line; this closes two remaining bypasses inside the quoted
// or trailing argv after `--`:
//   1. direct references to the machine-local secret file `.env.secrets`, and
//   2. delegating to a denied fleet subcommand (agent-exec, setup, hook, await).
//
// Legitimate zero-LLM command tabs (e.g. `sh -c "bin/fleet-push-ci.sh"`,
// `python3 fleet_retro.py`, `go test ./...`) remain allowed.
func checkFleetRunPayload(args []string) string {
	dd := -1
	for i, a := range args {
		if a == "--" {
			dd = i
			break
		}
	}
	if dd < 0 || dd+1 >= len(args) {
		return ""
	}
	payload := args[dd+1:]
	joined := strings.Join(payload, " ")
	if strings.Contains(joined, ".env.secrets") {
		return "fleet run payload must not reference .env.secrets directly"
	}
	if filepath.Base(payload[0]) == "fleet" && len(payload) > 1 {
		sub := payload[1]
		if reason, denied := fleetOrchestratorDenials[sub]; denied {
			return fmt.Sprintf("fleet run cannot invoke denied subcommand %q: %s", sub, reason)
		}
	}
	return ""
}

func isEnvAssignment(field string) bool {
	eq := strings.Index(field, "=")
	return eq > 0 && !strings.ContainsAny(field[:eq], "/$")
}

type redirectTokenKind int

const (
	redirectNone redirectTokenKind = iota
	redirectStandalone
	redirectNeedsTarget
)

// classifyRedirectToken reports whether tok is a shell redirection operator or
// attached fd-dup/file-redirect token (e.g. 2>&1, 2>/dev/null, >&2, &>/tmp/x,
// or bare >/2>). Callers must run checkRedirect on the segment first.
func classifyRedirectToken(tok string) redirectTokenKind {
	if tok == "" {
		return redirectNone
	}
	i := 0
	if tok[0] == '&' {
		i = 1
		if i >= len(tok) || tok[i] != '>' {
			return redirectNone
		}
	} else {
		for i < len(tok) && tok[i] >= '0' && tok[i] <= '9' {
			i++
		}
	}
	if i >= len(tok) {
		return redirectNone
	}
	switch {
	case strings.HasPrefix(tok[i:], ">>"):
		if i+2 == len(tok) {
			return redirectNeedsTarget
		}
		return redirectStandalone
	case strings.HasPrefix(tok[i:], ">&"):
		rest := tok[i+2:]
		if rest == "-" {
			return redirectStandalone
		}
		if rest != "" {
			allDigits := true
			for j := 0; j < len(rest); j++ {
				if rest[j] < '0' || rest[j] > '9' {
					allDigits = false
					break
				}
			}
			if allDigits {
				return redirectStandalone
			}
		}
		return redirectNone
	case tok[i] == '>' || tok[i] == '<':
		if i+1 == len(tok) {
			return redirectNeedsTarget
		}
		return redirectStandalone
	default:
		return redirectNone
	}
}

// stripRedirectTokens removes validated shell redirection tokens from fields
// before command/subcommand extraction.
func stripRedirectTokens(fields []string) []string {
	out := make([]string, 0, len(fields))
	skipNext := false
	for _, f := range fields {
		if skipNext {
			skipNext = false
			continue
		}
		switch classifyRedirectToken(f) {
		case redirectNeedsTarget:
			skipNext = true
		case redirectStandalone:
		default:
			out = append(out, f)
		}
	}
	return out
}

// checkRedirect returns a non-empty deny reason when the segment redirects
// output (>, >>, &>) anywhere outside /tmp (and /dev/null). File-descriptor
// duplication (2>&1, 1>&2, >&2, >&-) redirects between fds and is allowed.
func checkRedirect(seg string) string {
	inSingle, inDouble := false, false
	for i := 0; i < len(seg); i++ {
		switch c := seg[i]; {
		case c == '\'' && !inDouble:
			inSingle = !inSingle
		case c == '"' && !inSingle:
			inDouble = !inDouble
		case inSingle || inDouble:
		case c == '\\':
			// escaped byte is literal outside single quotes (\> does not
			// redirect, \& does not split): skip it
			i++
		case c == '&' && i+1 < len(seg) && seg[i+1] == '>':
			// &> or &>>: redirect stdout+stderr like > or >>
			j := i + 2
			if j < len(seg) && seg[j] == '>' {
				j++
			}
			reason, next := validateRedirectTarget(seg, j)
			if reason != "" {
				return reason
			}
			i = next - 1
		case c == '>':
			j := i + 1
			if j < len(seg) && seg[j] == '>' {
				j++
			}
			if j < len(seg) && seg[j] == '&' {
				// >&N / >&- : fd duplication, not a file redirect
				k := j + 1
				if k < len(seg) && seg[k] == '-' {
					k++
				}
				for k < len(seg) && seg[k] >= '0' && seg[k] <= '9' {
					k++
				}
				i = k - 1
				continue
			}
			reason, next := validateRedirectTarget(seg, j)
			if reason != "" {
				return reason
			}
			i = next - 1
		}
	}
	return ""
}

// validateRedirectTarget checks the redirect target starting at index start.
// It returns a deny reason ("" when allowed) and the index just past the
// target so the caller can keep scanning for further redirects.
func validateRedirectTarget(seg string, start int) (string, int) {
	rest := strings.TrimLeft(seg[start:], " \t")
	if rest == "" {
		return "output redirection without a target path", start
	}
	target := rest
	end := strings.IndexAny(rest, " \t")
	if end >= 0 {
		target = rest[:end]
	}
	clean := strings.Trim(target, "'\"")
	if clean == "/tmp" || strings.HasPrefix(clean, "/tmp/") || clean == "/dev/null" {
		return "", start + (len(seg[start:]) - len(rest)) + len(target)
	}
	return fmt.Sprintf("output redirection to %q is not allowed (only /tmp)", target), start
}

// splitSegments splits a shell command on &&, ||, ;, |, &, and newlines
// outside quotes. Redirect operators that contain & or | (&>, 2>&1, >&2) are
// kept inside their segment for the redirect check instead of splitting.
func splitSegments(cmd string) []string {
	var segs []string
	var cur strings.Builder
	inSingle, inDouble, inANSI := false, false, false
	for i := 0; i < len(cmd); i++ {
		c := cmd[i]
		switch {
		case inANSI:
			cur.WriteByte(c)
			if c == '\\' && i+1 < len(cmd) {
				i++
				cur.WriteByte(cmd[i])
			} else if c == '\'' {
				inANSI = false
			}
		case inSingle:
			cur.WriteByte(c)
			if c == '\'' {
				inSingle = false
			}
		case inDouble:
			cur.WriteByte(c)
			if c == '\\' && i+1 < len(cmd) {
				i++
				cur.WriteByte(cmd[i])
			} else if c == '"' {
				inDouble = false
			}
		case c == '$' && i+1 < len(cmd) && cmd[i+1] == '\'':
			inANSI = true
			cur.WriteString("$'")
			i++
		case c == '\\' && i+1 < len(cmd):
			// Outside single quotes an escaped byte is literal: \' does not
			// quote, \& and \; do not separate. Inside single quotes the
			// backslash is handled by the inSingle case above.
			cur.WriteByte(c)
			i++
			cur.WriteByte(cmd[i])
		case c == '\'':
			inSingle = true
			cur.WriteByte(c)
		case c == '"':
			inDouble = true
			cur.WriteByte(c)
		case c == '\n' || c == '\r':
			// newline-separated statements are separate commands
			segs = append(segs, cur.String())
			cur.Reset()
		case c == '&' && i+1 < len(cmd) && cmd[i+1] == '&':
			segs = append(segs, cur.String())
			cur.Reset()
			i++
		case c == '|' && i+1 < len(cmd) && cmd[i+1] == '|':
			segs = append(segs, cur.String())
			cur.Reset()
			i++
		case c == '&' && i+1 < len(cmd) && cmd[i+1] == '>':
			// &> / &>> file redirect: keep for the redirect check
			cur.WriteString("&>")
			i++
		case c == '&':
			last := byte(0)
			if s := cur.String(); len(s) > 0 {
				last = s[len(s)-1]
			}
			if i+1 < len(cmd) && cmd[i+1] >= '0' && cmd[i+1] <= '9' && last == '>' {
				// fd duplication (2>&1, >&2): part of the command
				cur.WriteByte(c)
				continue
			}
			segs = append(segs, cur.String())
			cur.Reset()
		case c == ';' || c == '|':
			segs = append(segs, cur.String())
			cur.Reset()
		default:
			cur.WriteByte(c)
		}
	}
	segs = append(segs, cur.String())

	out := make([]string, 0, len(segs))
	for _, seg := range segs {
		seg = strings.TrimSpace(seg)
		if seg != "" {
			out = append(out, seg)
		}
	}
	if len(out) == 0 {
		return []string{""}
	}
	return out
}

// Payload adapters.

// ParseInput converts harness-specific pre-tool stdin JSON into Input.
// Supported harnesses: agy (protojson camelCase toolCall), claude and gemini
// (tool_name/tool_input), opencode (tool/args). Any payload shape that yields
// no tool name produces an Input with an empty Tool, which Evaluate fails
// closed on for orchestrator sessions.
func ParseInput(harness string, raw []byte) (Input, error) {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return Input{}, nil
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return Input{}, fmt.Errorf("parse %s hook payload: %w", harness, err)
	}
	var tool string
	var args map[string]any
	switch strings.ToLower(strings.TrimSpace(harness)) {
	case "agy":
		call, _ := doc["toolCall"].(map[string]any)
		tool, _ = call["name"].(string)
		args = argsFromAny(call["args"])
	case "claude", "gemini":
		tool, _ = doc["tool_name"].(string)
		args = argsFromAny(doc["tool_input"])
	default: // opencode and tolerant fallbacks
		tool = stringFromAny(doc["tool"], doc["tool_name"])
		args = argsFromAny(firstOf(doc, "args", "tool_input", "arguments", "input"))
	}
	return Input{Tool: tool, Args: args}, nil
}

func firstOf(doc map[string]any, keys ...string) any {
	for _, k := range keys {
		if v, ok := doc[k]; ok {
			return v
		}
	}
	return nil
}

func stringFromAny(vals ...any) string {
	for _, v := range vals {
		if s, ok := v.(string); ok && s != "" {
			return s
		}
	}
	return ""
}

// argsFromAny decodes an args payload that may arrive as an object or as a
// JSON string (protojson Struct round-trips and some harness encodings).
func argsFromAny(v any) map[string]any {
	switch typed := v.(type) {
	case map[string]any:
		return typed
	case string:
		var m map[string]any
		if err := json.Unmarshal([]byte(typed), &m); err == nil {
			return m
		}
	}
	return map[string]any{}
}

// FormatOutput renders a Decision in the harness's expected JSON shape.
func FormatOutput(harness string, d Decision) string {
	switch strings.ToLower(strings.TrimSpace(harness)) {
	case "claude":
		if d.Decision == DecisionDeny {
			out := map[string]any{
				"hookSpecificOutput": map[string]any{
					"hookEventName":            "PreToolUse",
					"permissionDecision":       "deny",
					"permissionDecisionReason": d.Reason,
				},
			}
			b, _ := json.Marshal(out)
			return string(b)
		}
		return "{}"
	default: // agy, gemini, opencode
		b, _ := json.Marshal(d)
		return string(b)
	}
}

// PromptEnv supplies lookups and callbacks for evaluating a prompt hook event
// (ADR-0017 §6). All fields are optional; errors degrade silently so a human
// prompt is never blocked.
type PromptEnv struct {
	Getenv       func(string) string
	LabelsLookup func(ctx context.Context, termID string) (map[string]string, error)
	SendSteer    func(ctx context.Context, notice SteerNotice) error
	Now          func() time.Time
}

// EvaluatePrompt runs best-effort prompt hook processing for human steer
// notices (ADR-0017 §6). It calls EvaluateSteerNotice and delivers the notice
// via env.SendSteer when applicable. It always returns DecisionAllow and never
// blocks a human prompt, even if label lookup or notice delivery fails.
func EvaluatePrompt(ctx context.Context, prompt string, env PromptEnv) Decision {
	if env.SendSteer == nil {
		return Decision{Decision: DecisionAllow}
	}
	getenv := env.Getenv
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	termID := strings.TrimSpace(getenv(EnvTerminalID))
	if termID == "" || env.LabelsLookup == nil {
		return Decision{Decision: DecisionAllow}
	}
	labels, err := env.LabelsLookup(ctx, termID)
	if err != nil {
		return Decision{Decision: DecisionAllow}
	}
	now := time.Now().UTC()
	if env.Now != nil {
		now = env.Now().UTC()
	}
	notice := EvaluateSteerNotice(prompt, labels, now)
	if !notice.Send {
		return Decision{Decision: DecisionAllow}
	}
	_ = env.SendSteer(ctx, notice)
	return Decision{Decision: DecisionAllow}
}
