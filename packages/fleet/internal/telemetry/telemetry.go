// Package telemetry extracts per-harness context-budget and idle signals.
package telemetry

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/cheshirecode/fleet/internal/agent"
	"github.com/cheshirecode/fleet/internal/config"
	"github.com/cheshirecode/fleet/internal/hc"
)

// State reports whether a harness telemetry probe succeeded.
// Missing telemetry is StateUnknown — never collapsed into 0 or ok.
type State int

const (
	StateUnknown State = iota
	StateOK
	StateBroken
)

// String returns the canonical lowercase state label.
func (s State) String() string {
	switch s {
	case StateOK:
		return "ok"
	case StateBroken:
		return "broken"
	default:
		return "unknown"
	}
}

// Reason label values recorded on Result.Reason when a respawn cap trips.
const (
	ReasonTokens = "tokens"
	ReasonTurns  = "turns"
	ReasonSteps  = "steps"
)

// Caps holds the OR-combined respawn ceilings passed to a telemetry probe. A
// zero field disables that cap while leaving the others active: Tokens is the
// ADR-0008 context ceiling, Turns the opencode `hc get` turn ceiling, and Steps
// the agy PLANNER_RESPONSE step ceiling. Whichever ceiling trips first sets
// Result.NeedsCycle.
type Caps struct {
	Tokens int
	Turns  int
	Steps  int
}

// Result holds normalized context-budget and idle telemetry for one session.
type Result struct {
	Harness        string `json:"harness"`
	State          string `json:"state"`
	Tokens         int    `json:"tokens,omitempty"`
	HasTokens      bool   `json:"has_tokens"`
	Turns          int    `json:"turns,omitempty"`
	HasTurns       bool   `json:"has_turns"`
	TurnSource     string `json:"turn_source,omitempty"`
	TurnsThreshold int    `json:"turns_threshold,omitempty"`
	Steps          int    `json:"steps,omitempty"`
	HasSteps       bool   `json:"has_steps"`
	StepsThreshold int    `json:"steps_threshold,omitempty"`
	Idle           *bool  `json:"idle,omitempty"`
	Source         string `json:"source"`
	Threshold      int    `json:"threshold"`
	NeedsCycle     bool   `json:"needs_cycle"`
	// Reason names the highest-priority cap that tripped ("tokens", "turns", or
	// "steps"), so a cycle notice distinguishes a turn/step cap from tokens.
	Reason   string `json:"reason,omitempty"`
	CacheHit bool   `json:"cache_hit,omitempty"`
	Detail   string `json:"detail,omitempty"`
}

// markCycle records that a cap tripped, keeping the first (highest-priority)
// reason so the diagnostic names the primary ceiling that fired.
func markCycle(res *Result, reason string) {
	if !res.NeedsCycle {
		res.Reason = reason
	}
	res.NeedsCycle = true
}

// opencode footer examples:
//   "18.0K (2%) · $0.00 · 98% cache"
//   "152.3K (15%)"
//   "1.2M (60%)"
//   "850 (0%)"
var openCodeTokenRe = regexp.MustCompile(`(?i)\b(\d+(?:\.\d+)?)([KM])?\s*\(\d+%\)`)

// ParseOpenCodeFooter extracts the token count from an opencode TUI footer.
// The token ceiling (caps.Tokens) trips NeedsCycle; the opencode turn cap is
// applied later by ProbeTerminal, which is the only probe with the terminal's
// `hc get` turn count.
func ParseOpenCodeFooter(screen string, caps Caps) Result {
	res := Result{
		Harness:        "opencode",
		State:          StateUnknown.String(),
		Source:         "opencode-footer",
		Threshold:      caps.Tokens,
		TurnsThreshold: caps.Turns,
	}

	lines := strings.Split(screen, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		match := openCodeTokenRe.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		val, err := strconv.ParseFloat(match[1], 64)
		if err != nil {
			res.State = StateBroken.String()
			res.Detail = fmt.Sprintf("invalid token number %q", match[1])
			return res
		}
		switch strings.ToUpper(match[2]) {
		case "K":
			val *= 1000
		case "M":
			val *= 1_000_000
		}
		tokens := int(math.Round(val))
		res.State = StateOK.String()
		res.Tokens = tokens
		res.HasTokens = true
		if caps.Tokens > 0 && tokens >= caps.Tokens {
			markCycle(&res, ReasonTokens)
		}
		res.Detail = match[0]
		return res
	}

	res.Detail = "no token footer metric found"
	return res
}

// ParseAgyStatus parses `agy conversations list` output for idle status.
// agy does not expose interactive token counts, so HasTokens stays false
// and State stays "unknown" for context-budget decisions.
func ParseAgyStatus(convListOut string, threshold int) Result {
	res := Result{
		Harness:   "agy",
		State:     StateUnknown.String(),
		Source:    "agy-conversations",
		Threshold: threshold,
		Detail:    "agy exposes idle/size metadata only; no interactive token count",
	}

	for _, raw := range strings.Split(convListOut, "\n") {
		line := strings.ToLower(strings.TrimSpace(raw))
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		for _, f := range fields {
			if f == "idle" {
				v := true
				res.Idle = &v
				return res
			}
			if f == "active" || f == "running" {
				v := false
				res.Idle = &v
				return res
			}
		}
	}
	return res
}

// InferHarness resolves a terminal's canonical harness name from labels,
// foreground process name, or hc status app metadata.
func InferHarness(term hc.Terminal) string {
	if h := normalizeTelemetryHarness(term.Labels["fleet.harness"]); h != "" {
		return h
	}
	if term.Foreground != nil {
		if h := normalizeTelemetryHarness(term.Foreground.Name); h != "" {
			return h
		}
	}
	if term.Status != nil {
		if h := normalizeTelemetryHarness(term.Status.App); h != "" {
			return h
		}
	}
	return ""
}

func normalizeTelemetryHarness(raw string) string {
	h := strings.ToLower(strings.TrimSpace(raw))
	if h == "" {
		return ""
	}
	if h == "antigravity" {
		return "agy"
	}
	return agent.NormalizeHarness(h)
}

func agyAppDataDir(getenv func(string) string) string {
	if getenv == nil {
		getenv = os.Getenv
	}
	if dir := strings.TrimSpace(getenv("ANTIGRAVITY_APP_DATA_DIR")); dir != "" {
		return dir
	}
	home := strings.TrimSpace(getenv("HOME"))
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".gemini", "antigravity-cli")
}

func agyTranscriptPath(convID string, getenv func(string) string) string {
	base := agyAppDataDir(getenv)
	if base == "" || convID == "" {
		return ""
	}
	return filepath.Join(base, "brain", convID, ".system_generated", "logs", "transcript.jsonl")
}

type agyTranscriptLine struct {
	Type            string `json:"type"`
	InputTokens     int    `json:"input_tokens"`
	CacheReadTokens int    `json:"cache_read_tokens"`
	CreatedAt       string `json:"created_at"`
}

// ParseAgyTranscript scans an agy transcript.jsonl file for the latest JSON
// line carrying context tokens and counts PLANNER_RESPONSE steps. Missing,
// unreadable, or metric-free files return StateUnknown (never 0/ok). The token
// ceiling (caps.Tokens) and step ceiling (caps.Steps) are OR-combined: whichever
// trips first sets NeedsCycle, so RESPAWN_TOKENS keeps working on its own.
func ParseAgyTranscript(jsonlPath, convID string, caps Caps) Result {
	res := Result{
		Harness:        "agy",
		State:          StateUnknown.String(),
		Source:         "agy-transcript",
		Threshold:      caps.Tokens,
		StepsThreshold: caps.Steps,
	}
	if strings.TrimSpace(jsonlPath) == "" {
		res.Detail = "empty agy transcript path"
		return res
	}
	f, err := os.Open(jsonlPath)
	if err != nil {
		res.Detail = fmt.Sprintf("open transcript: %v", err)
		return res
	}
	defer func() { _ = f.Close() }()

	stat, err := f.Stat()
	if err != nil {
		res.Detail = fmt.Sprintf("stat transcript: %v", err)
		return res
	}
	if stat.Size() == 0 {
		res.Detail = "empty transcript"
		return res
	}

	// ReadBytes grows as needed, so an over-long or truncated line never
	// panics (unlike bufio.Scanner) and malformed lines are simply skipped.
	steps := 0
	reader := bufio.NewReaderSize(f, 64*1024)
	var readErr error
	for {
		raw, err := reader.ReadBytes('\n')
		if len(raw) > 0 {
			line := bytes.TrimSpace(raw)
			if len(line) > 0 && line[0] == '{' {
				var entry agyTranscriptLine
				if json.Unmarshal(line, &entry) == nil {
					if strings.EqualFold(strings.TrimSpace(entry.Type), "PLANNER_RESPONSE") {
						steps++
					}
					if entry.InputTokens > 0 || entry.CacheReadTokens > 0 {
						res.State = StateOK.String()
						res.Tokens = entry.InputTokens + entry.CacheReadTokens
						res.HasTokens = true
					}
				}
			}
		}
		if err != nil {
			readErr = err
			break
		}
	}
	if readErr != nil && readErr != io.EOF && !res.HasTokens {
		res.Detail = fmt.Sprintf("read transcript: %v", readErr)
		return res
	}

	res.Steps = steps
	res.HasSteps = steps > 0

	if res.HasTokens {
		if convID != "" {
			res.Detail = fmt.Sprintf("conv=%s tokens=%d steps=%d", convID, res.Tokens, res.Steps)
		} else {
			res.Detail = fmt.Sprintf("tokens=%d steps=%d", res.Tokens, res.Steps)
		}
	} else if convID != "" {
		res.Detail = fmt.Sprintf("no token metrics found in transcript for conv=%s", convID)
	} else {
		res.Detail = "no token metrics found in transcript"
	}

	// OR-combined caps: tokens first (ADR-0008), then PLANNER_RESPONSE steps.
	if res.HasTokens && caps.Tokens > 0 && res.Tokens >= caps.Tokens {
		markCycle(&res, ReasonTokens)
	}
	if caps.Steps > 0 && steps >= caps.Steps {
		markCycle(&res, ReasonSteps)
	}
	return res
}

// ConvBindingPath returns <stateDir>/conv/<addr> after rejecting empty or
// unsafe addr values (containing "/", "\", or ".."). Returns "" if invalid.
func ConvBindingPath(stateDir, addr string) string {
	dir := strings.TrimSpace(stateDir)
	a := strings.TrimSpace(addr)
	if dir == "" || a == "" {
		return ""
	}
	if strings.Contains(a, "/") || strings.Contains(a, `\`) || strings.Contains(a, "..") {
		return ""
	}
	return filepath.Join(dir, "conv", a)
}

// RecordAgyConversation atomically persists the mapping addr -> convID under
// <stateDir>/conv/<addr>. It is a no-op when inputs are empty/unsafe or when
// the existing file already matches trimmed convID.
func RecordAgyConversation(stateDir, addr, convID string) error {
	id := strings.TrimSpace(convID)
	if id == "" {
		return nil
	}
	path := ConvBindingPath(stateDir, addr)
	if path == "" {
		return nil
	}
	if existing, err := os.ReadFile(path); err == nil && strings.TrimSpace(string(existing)) == id {
		return nil
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("telemetry: mkdir %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".conv-*.tmp")
	if err != nil {
		return fmt.Errorf("telemetry: temp file in %s: %w", dir, err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.WriteString(id + "\n"); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("telemetry: write conv binding: %w", err)
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("telemetry: chmod conv binding: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("telemetry: close conv binding: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("telemetry: rename conv binding: %w", err)
	}
	cleanup = false
	return nil
}

// ReadAgyConversation reads and trims <stateDir>/conv/<addr>, returning "" on
// missing file or error.
func ReadAgyConversation(stateDir, addr string) string {
	path := ConvBindingPath(stateDir, addr)
	if path == "" {
		return ""
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// ResolveAgyConversationID resolves the agy conversation UUID for term using:
//  1. term.Labels["fleet.conversation"]
//  2. term.Foreground.Argv (--resume, --conversation, -r, separate or =value)
//  3. getenv("ANTIGRAVITY_CONVERSATION_ID") when term.Address == getenv("HC_TERMINAL_ID")
//  4. Persisted binding ReadAgyConversation(config.StateDir(getenv), term.Address)
//  5. Single unambiguous created_at match in brain/*/.system_generated/logs/transcript.jsonl
//     within [-5s, +60s] of term.CreatedMS.
func ResolveAgyConversationID(term hc.Terminal, getenv func(string) string) string {
	if getenv == nil {
		getenv = os.Getenv
	}
	if id := strings.TrimSpace(term.Labels["fleet.conversation"]); id != "" {
		return id
	}
	if term.Foreground != nil {
		if id := extractConvIDFromArgv(term.Foreground.Argv); id != "" {
			return id
		}
	}
	if term.Address != "" && term.Address == strings.TrimSpace(getenv("HC_TERMINAL_ID")) {
		if id := strings.TrimSpace(getenv("ANTIGRAVITY_CONVERSATION_ID")); id != "" {
			return id
		}
	}
	if term.Address != "" {
		if id := ReadAgyConversation(config.StateDir(getenv), term.Address); id != "" {
			return id
		}
	}
	if term.CreatedMS > 0 {
		return matchTranscriptByCreatedMS(term.CreatedMS, getenv)
	}
	return ""
}

func extractConvIDFromArgv(argv []string) string {
	for i := 0; i < len(argv); i++ {
		arg := argv[i]
		switch arg {
		case "--resume", "--conversation", "-r":
			if i+1 < len(argv) {
				if val := strings.TrimSpace(argv[i+1]); val != "" && !strings.HasPrefix(val, "-") {
					return val
				}
			}
		default:
			for _, prefix := range []string{"--resume=", "--conversation=", "-r="} {
				if strings.HasPrefix(arg, prefix) {
					if val := strings.TrimSpace(strings.TrimPrefix(arg, prefix)); val != "" {
						return val
					}
				}
			}
		}
	}
	return ""
}

func matchTranscriptByCreatedMS(createdMS int64, getenv func(string) string) string {
	base := agyAppDataDir(getenv)
	if base == "" {
		return ""
	}
	pattern := filepath.Join(base, "brain", "*", ".system_generated", "logs", "transcript.jsonl")
	matches, err := filepath.Glob(pattern)
	if err != nil || len(matches) == 0 {
		return ""
	}

	termTime := time.UnixMilli(createdMS)
	var found string
	for _, path := range matches {
		ts, ok := readFirstLineCreatedAt(path)
		if !ok {
			continue
		}
		diff := ts.Sub(termTime)
		if diff >= -5*time.Second && diff <= 60*time.Second {
			convID := filepath.Base(filepath.Dir(filepath.Dir(filepath.Dir(path))))
			if convID == "" || convID == "." || convID == string(filepath.Separator) {
				continue
			}
			if found != "" && found != convID {
				// Ambiguous match: refuse to guess.
				return ""
			}
			found = convID
		}
	}
	return found
}

func readFirstLineCreatedAt(path string) (time.Time, bool) {
	f, err := os.Open(path)
	if err != nil {
		return time.Time{}, false
	}
	defer func() { _ = f.Close() }()

	// Read up to 16KB to capture the first JSON line without loading huge transcripts.
	buf := make([]byte, 16*1024)
	n, err := f.Read(buf)
	if err != nil && err != io.EOF {
		return time.Time{}, false
	}
	data := buf[:n]
	if idx := bytes.IndexByte(data, '\n'); idx >= 0 {
		data = data[:idx]
	}
	data = bytes.TrimSpace(data)
	if len(data) == 0 {
		return time.Time{}, false
	}
	var entry agyTranscriptLine
	if err := json.Unmarshal(data, &entry); err != nil || strings.TrimSpace(entry.CreatedAt) == "" {
		return time.Time{}, false
	}
	if ts, err := time.Parse(time.RFC3339Nano, entry.CreatedAt); err == nil {
		return ts, true
	}
	if ts, err := time.Parse(time.RFC3339, entry.CreatedAt); err == nil {
		return ts, true
	}
	return time.Time{}, false
}

func openCodeDBPath(getenv func(string) string) string {
	if getenv == nil {
		getenv = os.Getenv
	}
	if explicit := strings.TrimSpace(getenv("OPENCODE_DB_PATH")); explicit != "" {
		return explicit
	}
	base := strings.TrimSpace(getenv("XDG_DATA_HOME"))
	if base == "" {
		home := strings.TrimSpace(getenv("HOME"))
		if home == "" {
			return ""
		}
		base = filepath.Join(home, ".local", "share")
	}
	return filepath.Join(base, "opencode", "opencode.db")
}

// resolveOpenCodeSessionID resolves an opencode session ID using:
//  1. term.Labels["fleet.session"]
//  2. -s / --session flags in term.Foreground.Argv
//  3. Persisted binding ReadAgyConversation(config.StateDir(getenv), term.Address)
func resolveOpenCodeSessionID(term hc.Terminal, getenv func(string) string) string {
	if getenv == nil {
		getenv = os.Getenv
	}
	if id := strings.TrimSpace(term.Labels["fleet.session"]); id != "" {
		return id
	}
	if term.Foreground != nil {
		if id := extractSessionIDFromArgv(term.Foreground.Argv); id != "" {
			return id
		}
	}
	if term.Address != "" {
		if id := ReadAgyConversation(config.StateDir(getenv), term.Address); id != "" {
			return id
		}
	}
	return ""
}

func extractSessionIDFromArgv(argv []string) string {
	for i := 0; i < len(argv); i++ {
		arg := argv[i]
		switch arg {
		case "-s", "--session":
			if i+1 < len(argv) {
				if val := strings.TrimSpace(argv[i+1]); val != "" && !strings.HasPrefix(val, "-") {
					return val
				}
			}
		default:
			for _, prefix := range []string{"--session=", "-s="} {
				if strings.HasPrefix(arg, prefix) {
					if val := strings.TrimSpace(strings.TrimPrefix(arg, prefix)); val != "" {
						return val
					}
				}
			}
		}
	}
	return ""
}

// ProbeTerminal infers the terminal harness and dispatches to the best probe.
// For agy, it resolves the conversation ID and parses transcript.jsonl; for
// opencode, it prefers OpenCodeTurnCount from opencode.db when available (ok),
// falls back to `hc get` term.Turn when absent or unknown, and surfaces broken
// probes without masking them.
func ProbeTerminal(ctx context.Context, client *hc.Client, term hc.Terminal, caps Caps, getenv func(string) string) Result {
	return probeTerminalWithSQLite(ctx, client, DefaultSQLiteRunner{}, term, caps, getenv)
}

func probeTerminalWithSQLite(ctx context.Context, client *hc.Client, runner SQLiteRunner, term hc.Terminal, caps Caps, getenv func(string) string) Result {
	harness := InferHarness(term)
	if harness == "agy" {
		convID := ResolveAgyConversationID(term, getenv)
		if convID == "" {
			return Result{
				Harness:        "agy",
				State:          StateUnknown.String(),
				Source:         "agy-transcript",
				Threshold:      caps.Tokens,
				StepsThreshold: caps.Steps,
				Detail:         "no unambiguous agy conversation id found",
			}
		}
		return probeAgyTranscriptCached(agyTranscriptPath(convID, getenv), convID, caps)
	}
	res := Probe(ctx, client, term.Address, harness, caps)
	if agent.NormalizeHarness(harness) == "opencode" {
		turnProbe := OpenCodeTurnCount(ctx, runner, openCodeDBPath(getenv), resolveOpenCodeSessionID(term, getenv))
		switch turnProbe.State {
		case TurnStateOK:
			res.TurnSource = "opencode-db"
			res = applyTurnCap(res, turnProbe.Turns, true, caps.Turns)
		case TurnStateBroken:
			res.State = StateBroken.String()
			res.Turns = 0
			res.HasTurns = false
			res.TurnSource = "opencode-db-broken"
			res.TurnsThreshold = caps.Turns
			if res.Detail == "" {
				res.Detail = turnProbe.Detail
			} else if turnProbe.Detail != "" {
				res.Detail = fmt.Sprintf("%s; %s", res.Detail, turnProbe.Detail)
			}
		default:
			res.TurnSource = "hc-turn"
			res = applyTurnCap(res, term.Turn, term.Turn > 0, caps.Turns)
		}
	}
	return res
}

func probeAgyTranscriptCached(path, convID string, caps Caps) Result {
	res := Result{
		Harness:        "agy",
		State:          StateUnknown.String(),
		Source:         "agy-transcript",
		Threshold:      caps.Tokens,
		StepsThreshold: caps.Steps,
	}
	cached, err := DefaultAgyTranscriptCache.Get(path)
	if err != nil {
		if errors.Is(err, ErrAgyTranscriptAbsent) {
			res.Detail = fmt.Sprintf("open transcript: %v", err)
		} else {
			res.Detail = err.Error()
		}
		return res
	}
	res.Steps = cached.Steps
	res.HasSteps = cached.HasSteps
	res.Tokens = cached.Tokens
	res.HasTokens = cached.HasTokens
	res.CacheHit = cached.CacheHit

	if cached.HasTokens {
		res.State = StateOK.String()
		if convID != "" {
			res.Detail = fmt.Sprintf("conv=%s tokens=%d steps=%d", convID, res.Tokens, res.Steps)
		} else {
			res.Detail = fmt.Sprintf("tokens=%d steps=%d", res.Tokens, res.Steps)
		}
	} else if cached.Size == 0 {
		res.Detail = "empty transcript"
	} else if convID != "" {
		res.Detail = fmt.Sprintf("no token metrics found in transcript for conv=%s", convID)
	} else {
		res.Detail = "no token metrics found in transcript"
	}

	// OR-combined caps: tokens first (ADR-0008), then PLANNER_RESPONSE steps.
	if res.HasTokens && caps.Tokens > 0 && res.Tokens >= caps.Tokens {
		markCycle(&res, ReasonTokens)
	}
	if caps.Steps > 0 && res.Steps >= caps.Steps {
		markCycle(&res, ReasonSteps)
	}
	return res
}

// applyTurnCap folds the opencode turn ceiling into an existing probe result as
// a secondary OR-cap: it never clears a token/step cycle, and a zero cap
// disables the turn check entirely.
func applyTurnCap(res Result, turns int, hasTurns bool, cap int) Result {
	res.Turns = turns
	res.HasTurns = hasTurns
	res.TurnsThreshold = cap
	if cap <= 0 || !hasTurns || turns < cap {
		return res
	}
	markCycle(&res, ReasonTurns)
	if res.Detail == "" {
		res.Detail = fmt.Sprintf("turns=%d", turns)
	} else {
		res.Detail = fmt.Sprintf("%s turns=%d", res.Detail, turns)
	}
	return res
}

// Probe reads target's recent screen output and dispatches to the harness parser.
func Probe(ctx context.Context, client *hc.Client, target, harness string, caps Caps) Result {
	norm := agent.NormalizeHarness(harness)
	switch norm {
	case "opencode":
		screen, err := client.Read(ctx, target, 40)
		if err != nil {
			return Result{
				Harness:        norm,
				State:          StateBroken.String(),
				Source:         "opencode-footer",
				Threshold:      caps.Tokens,
				TurnsThreshold: caps.Turns,
				Detail:         err.Error(),
			}
		}
		return ParseOpenCodeFooter(screen, caps)
	case "agy":
		return Result{
			Harness:        norm,
			State:          StateUnknown.String(),
			Source:         "agy-none",
			Threshold:      caps.Tokens,
			TurnsThreshold: caps.Turns,
			StepsThreshold: caps.Steps,
			Detail:         "agy exposes no interactive token count",
		}
	default:
		if norm == "" {
			norm = "unknown"
		}
		return Result{
			Harness:        norm,
			State:          StateUnknown.String(),
			Source:         "unsupported",
			Threshold:      caps.Tokens,
			TurnsThreshold: caps.Turns,
			StepsThreshold: caps.Steps,
			Detail:         fmt.Sprintf("no telemetry probe configured for harness %q", norm),
		}
	}
}
