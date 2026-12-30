// Package quota probes account-level Gemini quota (the agy `usage` surface)
// and reports a four-state snapshot consumed by the station failover/handback
// loop and the `fleet doctor` `quota:` row.
//
// The probe reads `agy usage --output-format json` (the only programmatic
// surface; no file carries account quota today). It parses
// `command.data.groups[]` and keeps the buckets whose group name starts with
// "Gemini" (case-insensitive) OR whose bucket id starts with "gemini-". The
// signal is min(remaining_fraction) across the matched Gemini buckets only —
// the Claude/GPT (`3p-*`) buckets are ignored, so a Claude/GPT exhaustion
// never trips a Gemini failover.
//
// Four states per repo rules (a diagnostic must separate absent from ok):
//   - ok      — agy ran, JSON parsed, >=1 gemini bucket found.
//   - broken  — agy ran but exited non-zero or returned unparseable JSON.
//   - absent  — agy not on PATH (a machine without agy has no Gemini quota).
//   - unknown — agy ran and parsed but yielded no gemini group/buckets.
//
// The runner is injectable (Runner interface) so tests are hermetic; the
// default runner shells out to `agy` with a 5s timeout and never triggers live
// failover from inside a test.
package quota

import (
	"context"
	"encoding/json"
	"os/exec"
	"strings"
	"time"
)

// State values reported by ProbeGeminiQuota and the doctor `quota:` row.
const (
	StateOK      = "ok"
	StateBroken  = "broken"
	StateAbsent  = "absent"
	StateUnknown = "unknown"
)

// FailoverThreshold is the remaining-fraction edge at (or below) which the
// station fails the agy coordinator over to the opencode stand-in.
const FailoverThreshold = 0.10

// HandbackThreshold is the remaining-fraction edge above which (with the 5pt
// hysteresis gap) the station hands the coordinator back to agy.
const HandbackThreshold = 0.15

// HysteresisGap is HandbackThreshold - FailoverThreshold; bounds flapping to
// at most one failover+handback per refill cycle.
const HysteresisGap = HandbackThreshold - FailoverThreshold

// ProbeTimeout caps a single `agy usage` probe; a slow agy never blocks the
// station loop longer than this.
const ProbeTimeout = 5 * time.Second

// Bucket is one quota bucket from `agy usage --output-format json`.
type Bucket struct {
	ID                string  `json:"id"`
	Name              string  `json:"name"`
	Window            string  `json:"window"`
	RemainingFraction float64 `json:"remaining_fraction"`
	ResetTime         string  `json:"reset_time"`
}

// QuotaSnapshot is one probe's result: the four-state verdict plus the
// min remaining_fraction across the matched Gemini buckets.
type QuotaSnapshot struct {
	When              time.Time `json:"when"`
	GeminiMinFraction float64   `json:"gemini_min_fraction"`
	GeminiBuckets     []Bucket  `json:"gemini_buckets"`
	Source            string    `json:"source"` // "agy-usage-json" | "absent" | "unknown"
	State             string    `json:"state"`  // ok | broken | absent | unknown
	Detail            string    `json:"detail,omitempty"`
}

// Runner executes the agy usage command and returns its stdout, stderr, exit
// code, and error. The default runner shells out; tests inject a fake.
type Runner func(ctx context.Context) (stdout, stderr []byte, exitCode int, err error)

// DefaultRunner resolves `agy` via lookPath and runs
// `agy usage --output-format json` with a ProbeTimeout. A missing agy binary
// (lookPath error) returns exitCode -1 and the lookup error so the probe
// reports StateAbsent. lookPath is injectable so tests that mock PATH see
// agy absent without the real host binary leaking in.
func DefaultRunner(lookPath func(string) (string, error), getenv func(string) string) Runner {
	return func(ctx context.Context) ([]byte, []byte, int, error) {
		if lookPath == nil {
			lookPath = exec.LookPath
		}
		path, err := lookPath("agy")
		if err != nil {
			return nil, nil, -1, err
		}
		cctx, cancel := context.WithTimeout(ctx, ProbeTimeout)
		defer cancel()
		cmd := exec.CommandContext(cctx, path, "usage", "--output-format", "json")
		var stdout, stderr strings.Builder
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		runErr := cmd.Run()
		code := 0
		if runErr != nil {
			if ee, ok := runErr.(*exec.ExitError); ok {
				code = ee.ExitCode()
			} else {
				return nil, []byte(stderr.String()), -1, runErr
			}
		}
		return []byte(stdout.String()), []byte(stderr.String()), code, nil
	}
}

// agyUsagePayload mirrors the relevant slice of `agy usage --output-format
// json`. Field names only — never print values that could carry tokens.
type agyUsagePayload struct {
	Command struct {
		Data struct {
			Groups []struct {
				Name    string `json:"name"`
				Buckets []struct {
					ID                string  `json:"id"`
					Name              string  `json:"name"`
					Window            string  `json:"window"`
					RemainingFraction float64 `json:"remaining_fraction"`
					ResetTime         string  `json:"reset_time"`
				} `json:"buckets"`
			} `json:"groups"`
		} `json:"data"`
	} `json:"command"`
}

// isGeminiBucket reports whether a bucket belongs to the Gemini quota set:
// its group name starts with "Gemini" (case-insensitive) OR its bucket id
// starts with "gemini-". The `3p-*` (Claude/GPT) buckets are excluded.
func isGeminiBucket(groupName, bucketID string) bool {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(groupName)), "gemini") {
		return true
	}
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(bucketID)), "gemini-")
}

// ProbeGeminiQuota runs the agy usage probe via runner and returns a
// QuotaSnapshot with a four-state verdict. getenv is reserved for future
// override hooks (e.g. HERDR_FLEET_AGY_BIN); nil is safe.
func ProbeGeminiQuota(ctx context.Context, getenv func(string) string, runner Runner) QuotaSnapshot {
	now := time.Now().UTC()
	if runner == nil {
		runner = DefaultRunner(nil, getenv)
	}
	stdout, stderr, code, err := runner(ctx)
	switch {
	case err != nil && (code < 0 || isLookupErr(err)):
		// agy not on PATH: a machine without agy has no Gemini quota to drain.
		return QuotaSnapshot{When: now, Source: "absent", State: StateAbsent, Detail: err.Error()}
	case err != nil:
		return QuotaSnapshot{When: now, Source: "agy-usage-json", State: StateBroken, Detail: err.Error()}
	case code != 0:
		return QuotaSnapshot{When: now, Source: "agy-usage-json", State: StateBroken, Detail: strings.TrimSpace(string(stderr))}
	}

	var payload agyUsagePayload
	if err := json.Unmarshal(stdout, &payload); err != nil {
		return QuotaSnapshot{When: now, Source: "agy-usage-json", State: StateBroken, Detail: "unparseable json: " + err.Error()}
	}

	var buckets []Bucket
	for _, g := range payload.Command.Data.Groups {
		for _, b := range g.Buckets {
			if !isGeminiBucket(g.Name, b.ID) {
				continue
			}
			buckets = append(buckets, Bucket{
				ID:                b.ID,
				Name:              b.Name,
				Window:            b.Window,
				RemainingFraction: b.RemainingFraction,
				ResetTime:         b.ResetTime,
			})
		}
	}
	if len(buckets) == 0 {
		// agy ran and parsed but yielded no gemini buckets (tier change).
		return QuotaSnapshot{When: now, Source: "unknown", State: StateUnknown, Detail: "no gemini buckets in agy usage payload"}
	}

	min := buckets[0].RemainingFraction
	for _, b := range buckets[1:] {
		if b.RemainingFraction < min {
			min = b.RemainingFraction
		}
	}
	return QuotaSnapshot{
		When:              now,
		GeminiMinFraction: min,
		GeminiBuckets:     buckets,
		Source:            "agy-usage-json",
		State:             StateOK,
	}
}

// isLookupErr reports whether err is an exec.LookPath failure (PathError or a
// wrapper around "executable file not found"). Used to separate StateAbsent
// (no agy binary) from StateBroken (agy present but failed).
func isLookupErr(err error) bool {
	if err == nil {
		return false
	}
	s := err.Error()
	return strings.Contains(s, "executable file not found") ||
		strings.Contains(s, "no such file or directory")
}
