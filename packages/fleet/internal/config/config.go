// Package config resolves XDG directories and parses fleet KEY=VALUE configs safely.
package config

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// DefaultHarnessOrder is the canonical ADR-0023/ADR-0025 auto-detection and
// PATH fallback order for agent harnesses. Kept aligned with
// router.DefaultHarnessOrder (verified by config_order_test.go and
// station_seamless_harness_test.go).
var DefaultHarnessOrder = []string{"opencode", "agy", "claude", "codex", "gemini"}

// DefaultRespawnTokens is the default context-token ceiling before cycling a session.
const DefaultRespawnTokens = 150000

// DefaultRespawnTurns is the default opencode turn ceiling reported by `hc get`.
// It is a secondary OR-cap alongside RESPAWN_TOKENS: whichever trips first
// recommends a cycle. A literal RESPAWN_TURNS=0 disables the turn cap.
const DefaultRespawnTurns = 25

// DefaultRespawnSteps is the default agy PLANNER_RESPONSE step ceiling parsed
// from transcript.jsonl. It is a secondary OR-cap alongside RESPAWN_TOKENS:
// whichever trips first recommends a cycle. A literal RESPAWN_STEPS=0 disables
// the step cap.
const DefaultRespawnSteps = 40

// DefaultRespawnCheckInterval is how often the station checks peer context budgets.
const DefaultRespawnCheckInterval = 15 * time.Second

// DefaultRespawnIdleGrace is the default continuous-idle dwell required before
// ADR-0010 auto-respawn fires. A literal RESPAWN_IDLE_GRACE=0 disables the dwell.
const DefaultRespawnIdleGrace = 10 * time.Second

// DefaultIdleCloseGrace is the default continuous-idle duration before the
// ADR-0024 idle-close gate may advise and close a finished leaf worker.
const DefaultIdleCloseGrace = 10 * time.Minute

// Config holds parsed fleet configuration entries.
type Config struct {
	values map[string]string
}

// NewEmpty returns an empty Config.
func NewEmpty() *Config {
	return &Config{values: map[string]string{}}
}

// ConfigDir returns the XDG configuration directory for fleet.
func ConfigDir(getenv func(string) string) string {
	if base := getenv("XDG_CONFIG_HOME"); base != "" {
		return filepath.Join(base, "herdr-fleet")
	}
	return filepath.Join(getenv("HOME"), ".config", "herdr-fleet")
}

// ConfigFile returns the active config file path, honoring HERDR_FLEET_CONFIG.
func ConfigFile(getenv func(string) string) string {
	if explicit := getenv("HERDR_FLEET_CONFIG"); explicit != "" {
		return explicit
	}
	return filepath.Join(ConfigDir(getenv), "config")
}

// StateDir returns the XDG state directory for fleet.
func StateDir(getenv func(string) string) string {
	if base := getenv("XDG_STATE_HOME"); base != "" {
		return filepath.Join(base, "herdr-fleet")
	}
	return filepath.Join(getenv("HOME"), ".local", "state", "herdr-fleet")
}

// TemplateDir returns herdr-core's template directory.
func TemplateDir(getenv func(string) string) string {
	if explicit := getenv("HERDR_TEMPLATE_DIR"); explicit != "" {
		return explicit
	}
	if base := getenv("XDG_CONFIG_HOME"); base != "" {
		return filepath.Join(base, "herdr-core", "templates")
	}
	return filepath.Join(getenv("HOME"), ".config", "herdr-core", "templates")
}

// Load reads and parses path without executing shell code.
// A missing file returns an empty Config with a nil error.
func Load(path string) (*Config, error) {
	if path == "" {
		return NewEmpty(), nil
	}
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return NewEmpty(), nil
		}
		return nil, fmt.Errorf("open config %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()

	cfg := NewEmpty()
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		key, val, ok := parseLine(scanner.Text())
		if !ok {
			continue
		}
		cfg.values[key] = val
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read config %s: %w", path, err)
	}
	return cfg, nil
}

func parseLine(raw string) (string, string, bool) {
	line := strings.TrimRight(raw, "\r")
	line = strings.TrimLeft(line, " \t")
	if line == "" || strings.HasPrefix(line, "#") {
		return "", "", false
	}
	eq := strings.IndexByte(line, '=')
	if eq <= 0 {
		return "", "", false
	}
	key := strings.TrimSpace(line[:eq])
	if key == "" {
		return "", "", false
	}
	val := stripUnquotedComment(strings.TrimLeft(line[eq+1:], " \t"))
	val = strings.TrimRight(val, " \t")
	if len(val) >= 2 {
		first, last := val[0], val[len(val)-1]
		if (first == '"' && last == '"') || (first == '\'' && last == '\'') {
			val = val[1 : len(val)-1]
		}
	}
	return key, val, true
}

func stripUnquotedComment(val string) string {
	var inQuote byte
	var b strings.Builder
	for i := 0; i < len(val); i++ {
		ch := val[i]
		if inQuote != 0 {
			b.WriteByte(ch)
			if ch == inQuote {
				inQuote = 0
			}
			continue
		}
		if ch == '"' || ch == '\'' {
			inQuote = ch
			b.WriteByte(ch)
			continue
		}
		if ch == '#' {
			break
		}
		b.WriteByte(ch)
	}
	return b.String()
}

// Get returns the raw value for key.
func (c *Config) Get(key string) string {
	if c == nil || c.values == nil {
		return ""
	}
	return c.values[key]
}

// DefaultHarness returns DEFAULT_HARNESS from config.
func (c *Config) DefaultHarness() string {
	return c.Get("DEFAULT_HARNESS")
}

// DefaultModel returns DEFAULT_MODEL from config.
func (c *Config) DefaultModel() string {
	return c.Get("DEFAULT_MODEL")
}

// HarnessOrder returns the configured HARNESS_ORDER split on whitespace.
func (c *Config) HarnessOrder() []string {
	raw := c.Get("HARNESS_ORDER")
	if raw == "" {
		return []string{}
	}
	return strings.Fields(raw)
}

// LaneKey normalizes a lane or role name (e.g. "fleet-reviewer" -> "REVIEWER").
func LaneKey(lane string) string {
	short := strings.TrimPrefix(lane, "fleet-")
	short = strings.ReplaceAll(short, "-", "_")
	return strings.ToUpper(short)
}

// LaneHarness returns LANE_<KEY>_HARNESS from config.
func (c *Config) LaneHarness(lane string) string {
	key := LaneKey(lane)
	if key == "" {
		return ""
	}
	return c.Get("LANE_" + key + "_HARNESS")
}

// LaneModel returns LANE_<KEY>_MODEL from config.
func (c *Config) LaneModel(lane string) string {
	key := LaneKey(lane)
	if key == "" {
		return ""
	}
	return c.Get("LANE_" + key + "_MODEL")
}

// MaxTabs returns MAX_TABS as a positive integer, or 0 when unset/invalid.
func (c *Config) MaxTabs() int {
	raw := c.Get("MAX_TABS")
	if raw == "" {
		return 0
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// HarnessKey normalizes a harness name or alias (e.g. "oc" -> "OPENCODE").
func HarnessKey(harness string) string {
	h := strings.TrimSpace(harness)
	if h == "oc" {
		h = "opencode"
	}
	h = strings.ReplaceAll(h, "-", "_")
	return strings.ToUpper(h)
}

// HarnessSettle returns HARNESS_<KEY>_SETTLE and whether a valid non-negative value was set.
func (c *Config) HarnessSettle(harness string) (int, bool) {
	key := HarnessKey(harness)
	if key == "" {
		return 0, false
	}
	raw := c.Get("HARNESS_" + key + "_SETTLE")
	if raw == "" {
		return 0, false
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

// HarnessArgs returns HARNESS_<KEY>_ARGS split on whitespace.
func (c *Config) HarnessArgs(harness string) []string {
	key := HarnessKey(harness)
	if key == "" {
		return []string{}
	}
	raw := c.Get("HARNESS_" + key + "_ARGS")
	if raw == "" {
		return []string{}
	}
	return strings.Fields(raw)
}

// HarnessModel returns HARNESS_<KEY>_MODEL from config.
func (c *Config) HarnessModel(harness string) string {
	key := HarnessKey(harness)
	if key == "" {
		return ""
	}
	return c.Get("HARNESS_" + key + "_MODEL")
}

// RespawnTokens returns RESPAWN_TOKENS or DefaultRespawnTokens when unset/invalid.
func (c *Config) RespawnTokens() int {
	raw := c.Get("RESPAWN_TOKENS")
	if raw == "" {
		return DefaultRespawnTokens
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return DefaultRespawnTokens
	}
	return n
}

// RespawnTurns returns RESPAWN_TURNS (the opencode `hc get` turn ceiling) or
// DefaultRespawnTurns when unset. A literal 0 disables the turn cap; any other
// invalid value falls back to the default so RESPAWN_TOKENS alone keeps working.
func (c *Config) RespawnTurns() int {
	return nonNegativeOr(c.Get("RESPAWN_TURNS"), DefaultRespawnTurns)
}

// RespawnSteps returns RESPAWN_STEPS (the agy PLANNER_RESPONSE step ceiling) or
// DefaultRespawnSteps when unset. A literal 0 disables the step cap; any other
// invalid value falls back to the default so RESPAWN_TOKENS alone keeps working.
func (c *Config) RespawnSteps() int {
	return nonNegativeOr(c.Get("RESPAWN_STEPS"), DefaultRespawnSteps)
}

// nonNegativeOr parses raw as a non-negative integer: empty or invalid input
// returns def, while a literal 0 is preserved as the cap's off switch.
func nonNegativeOr(raw string, def int) int {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return def
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return def
	}
	return n
}

// AutoRespawn returns AUTO_RESPAWN (default true).
// Values "0", "false", and "off" (case-insensitive) disable it.
func (c *Config) AutoRespawn() bool {
	raw := strings.ToLower(strings.TrimSpace(c.Get("AUTO_RESPAWN")))
	switch raw {
	case "0", "false", "off":
		return false
	default:
		return true
	}
}

// RespawnCheckInterval returns RESPAWN_CHECK_INTERVAL or DefaultRespawnCheckInterval when unset/invalid.
// Accepts a Go duration string (e.g. "15s", "1m") or an integer number of seconds.
func (c *Config) RespawnCheckInterval() time.Duration {
	raw := strings.TrimSpace(c.Get("RESPAWN_CHECK_INTERVAL"))
	if raw == "" {
		return DefaultRespawnCheckInterval
	}
	if d, err := time.ParseDuration(raw); err == nil && d > 0 {
		return d
	}
	if secs, err := strconv.Atoi(raw); err == nil && secs > 0 {
		return time.Duration(secs) * time.Second
	}
	return DefaultRespawnCheckInterval
}

// RespawnIdleGrace returns RESPAWN_IDLE_GRACE or DefaultRespawnIdleGrace when unset/invalid (ADR-0010).
// Accepts a Go duration string (e.g. "10s", "0s") or a non-negative integer number of seconds.
// Zero explicitly disables the idle dwell.
func (c *Config) RespawnIdleGrace() time.Duration {
	raw := strings.TrimSpace(c.Get("RESPAWN_IDLE_GRACE"))
	if raw == "" {
		return DefaultRespawnIdleGrace
	}
	if d, err := time.ParseDuration(raw); err == nil && d >= 0 {
		return d
	}
	if secs, err := strconv.Atoi(raw); err == nil && secs >= 0 {
		return time.Duration(secs) * time.Second
	}
	return DefaultRespawnIdleGrace
}

// IdleCloseGrace returns IDLE_CLOSE_GRACE or DefaultIdleCloseGrace when unset/invalid (ADR-0024).
// Accepts a Go duration string (e.g. "10m") or an integer number of seconds.
func (c *Config) IdleCloseGrace() time.Duration {
	raw := strings.TrimSpace(c.Get("IDLE_CLOSE_GRACE"))
	if raw == "" {
		return DefaultIdleCloseGrace
	}
	if d, err := time.ParseDuration(raw); err == nil && d > 0 {
		return d
	}
	if secs, err := strconv.Atoi(raw); err == nil && secs > 0 {
		return time.Duration(secs) * time.Second
	}
	return DefaultIdleCloseGrace
}

// HarnessMemoryFiles returns configured HARNESS_MEMORY_FILES split on ':'.
// Entries are trimmed, empty entries are skipped, and a leading "~/" is
// expanded using HOME when set.
func (c *Config) HarnessMemoryFiles() []string {
	raw := c.Get("HARNESS_MEMORY_FILES")
	if raw == "" {
		return []string{}
	}
	home := os.Getenv("HOME")
	parts := strings.Split(raw, ":")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if strings.HasPrefix(p, "~/") && home != "" {
			p = filepath.Join(home, p[2:])
		}
		out = append(out, p)
	}
	return out
}
