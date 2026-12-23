// Package telemetry extracts per-harness context-budget and idle signals.
package telemetry

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/cheshirecode/fleet/internal/agent"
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
