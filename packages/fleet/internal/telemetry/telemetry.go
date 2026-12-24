// Package telemetry extracts per-harness context-budget and idle signals.
package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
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

// Result holds normalized context-budget and idle telemetry for one session.
type Result struct {
	Harness    string `json:"harness"`
	State      string `json:"state"`
	Tokens     int    `json:"tokens,omitempty"`
	HasTokens  bool   `json:"has_tokens"`
	Idle       *bool  `json:"idle,omitempty"`
	Source     string `json:"source"`
	Threshold  int    `json:"threshold"`
	NeedsCycle bool   `json:"needs_cycle"`
	Detail     string `json:"detail,omitempty"`
}

// opencode footer examples:
//   "18.0K (2%) · $0.00 · 98% cache"
//   "152.3K (15%)"
//   "1.2M (60%)"
//   "850 (0%)"
var openCodeTokenRe = regexp.MustCompile(`(?i)\b(\d+(?:\.\d+)?)([KM])?\s*\(\d+%\)`)

// ParseOpenCodeFooter extracts the token count from an opencode TUI footer.
func ParseOpenCodeFooter(screen string, threshold int) Result {
	res := Result{
		Harness:   "opencode",
		State:     StateUnknown.String(),
		Source:    "opencode-footer",
		Threshold: threshold,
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
		if threshold > 0 && tokens >= threshold {
			res.NeedsCycle = true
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
	InputTokens     int    `json:"input_tokens"`
	CacheReadTokens int    `json:"cache_read_tokens"`
	CreatedAt       string `json:"created_at"`
}

// ParseAgyTranscript scans an agy transcript.jsonl file from the end for the
// latest JSON line containing input_tokens > 0 or cache_read_tokens > 0.
// Missing, unreadable, or metric-free files return StateUnknown (never 0/ok).
func ParseAgyTranscript(jsonlPath, convID string, threshold int) Result {
	res := Result{
		Harness:   "agy",
		State:     StateUnknown.String(),
		Source:    "agy-transcript",
		Threshold: threshold,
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

	const chunkSize int64 = 64 * 1024
	var carry []byte
	pos := stat.Size()

	checkLine := func(raw []byte) bool {
		line := bytes.TrimSpace(raw)
		if len(line) == 0 || line[0] != '{' {
			return false
		}
		var entry agyTranscriptLine
		if err := json.Unmarshal(line, &entry); err != nil {
			return false
		}
		if entry.InputTokens <= 0 && entry.CacheReadTokens <= 0 {
			return false
		}
		tokens := entry.InputTokens + entry.CacheReadTokens
		res.State = StateOK.String()
		res.Tokens = tokens
		res.HasTokens = true
		res.NeedsCycle = threshold > 0 && tokens >= threshold
		if convID != "" {
			res.Detail = fmt.Sprintf("conv=%s tokens=%d", convID, tokens)
		} else {
			res.Detail = fmt.Sprintf("tokens=%d", tokens)
		}
		return true
	}

	for pos > 0 {
		readSize := chunkSize
		if pos < readSize {
			readSize = pos
		}
		pos -= readSize
		buf := make([]byte, readSize)
		n, err := f.ReadAt(buf, pos)
		if err != nil && err != io.EOF {
			res.Detail = fmt.Sprintf("read transcript: %v", err)
			return res
		}
		data := buf[:n]
		if len(carry) > 0 {
			data = append(data, carry...)
			carry = nil
		}
		lines := bytes.Split(data, []byte("\n"))
		startIdx := 0
		if pos > 0 {
			// Preserve partial first line for the previous chunk.
			carry = append([]byte(nil), lines[0]...)
			startIdx = 1
		}
		for i := len(lines) - 1; i >= startIdx; i-- {
			if checkLine(lines[i]) {
				return res
			}
		}
	}
	if len(carry) > 0 && checkLine(carry) {
		return res
	}

	if convID != "" {
		res.Detail = fmt.Sprintf("no token metrics found in transcript for conv=%s", convID)
	} else {
		res.Detail = "no token metrics found in transcript"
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

// ProbeTerminal infers the terminal harness and dispatches to the best probe.
// For agy, it resolves the conversation ID and parses transcript.jsonl.
func ProbeTerminal(ctx context.Context, client *hc.Client, term hc.Terminal, threshold int, getenv func(string) string) Result {
	harness := InferHarness(term)
	if harness == "agy" {
		convID := ResolveAgyConversationID(term, getenv)
		if convID == "" {
			return Result{
				Harness:   "agy",
				State:     StateUnknown.String(),
				Source:    "agy-transcript",
				Threshold: threshold,
				Detail:    "no unambiguous agy conversation id found",
			}
		}
		return ParseAgyTranscript(agyTranscriptPath(convID, getenv), convID, threshold)
	}
	return Probe(ctx, client, term.Address, harness, threshold)
}

// Probe reads target's recent screen output and dispatches to the harness parser.
func Probe(ctx context.Context, client *hc.Client, target, harness string, threshold int) Result {
	norm := agent.NormalizeHarness(harness)
	switch norm {
	case "opencode":
		screen, err := client.Read(ctx, target, 40)
		if err != nil {
			return Result{
				Harness:   norm,
				State:     StateBroken.String(),
				Source:    "opencode-footer",
				Threshold: threshold,
				Detail:    err.Error(),
			}
		}
		return ParseOpenCodeFooter(screen, threshold)
	case "agy":
		return Result{
			Harness:   norm,
			State:     StateUnknown.String(),
			Source:    "agy-none",
			Threshold: threshold,
			Detail:    "agy exposes no interactive token count",
		}
	default:
		if norm == "" {
			norm = "unknown"
		}
		return Result{
			Harness:   norm,
			State:     StateUnknown.String(),
			Source:    "unsupported",
			Threshold: threshold,
			Detail:    fmt.Sprintf("no telemetry probe configured for harness %q", norm),
		}
	}
}
