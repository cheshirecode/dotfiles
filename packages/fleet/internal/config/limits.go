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
)

// Limits holds person-owned read-only caps parsed from limits.toml.
// Pointer fields distinguish an explicit 0 cap from an unset key.
type Limits struct {
	Depth     *int
	MemoryMB  *int
	Money     *float64
	Children  *int
	LocalTabs *int
}

// Budgets holds person-owned read-only tab budgets parsed from budgets.toml.
type Budgets struct {
	TotalLocalTabs *int
	Scopes         map[string]int
}

// LimitsFile returns the active limits.toml path, honoring HERDR_FLEET_LIMITS.
func LimitsFile(getenv func(string) string) string {
	if explicit := getenv("HERDR_FLEET_LIMITS"); explicit != "" {
		return explicit
	}
	return filepath.Join(ConfigDir(getenv), "limits.toml")
}

// BudgetsFile returns the active budgets.toml path, honoring HERDR_FLEET_BUDGETS.
func BudgetsFile(getenv func(string) string) string {
	if explicit := getenv("HERDR_FLEET_BUDGETS"); explicit != "" {
		return explicit
	}
	return filepath.Join(ConfigDir(getenv), "budgets.toml")
}

// NormalizeScope validates and normalizes a hierarchical fleet.scope path.
// Leading/trailing whitespace and slashes are trimmed; empty string represents
// root (""). Each '/'-separated segment must contain only [A-Za-z0-9._-] and
// cannot be empty, ".", or "..".
func NormalizeScope(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	s = strings.Trim(s, "/")
	if s == "" {
		return "", nil
	}
	segments := strings.Split(s, "/")
	for _, seg := range segments {
		if seg == "" {
			return "", fmt.Errorf("invalid scope %q: empty path segment", raw)
		}
		if seg == "." || seg == ".." {
			return "", fmt.Errorf("invalid scope %q: forbidden segment %q", raw, seg)
		}
		for i := 0; i < len(seg); i++ {
			b := seg[i]
			if !((b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '.' || b == '_' || b == '-') {
				return "", fmt.Errorf("invalid scope %q: disallowed character %q in segment %q", raw, b, seg)
			}
		}
	}
	return strings.Join(segments, "/"), nil
}

// LoadLimits reads and parses limits.toml tolerantly without failing on unknown
// keys or malformed lines. Missing files return an empty Limits, nil warnings,
// and nil error.
func LoadLimits(path string) (Limits, []string, error) {
	var out Limits
	if path == "" {
		return out, nil, nil
	}
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return out, nil, nil
		}
		return out, nil, fmt.Errorf("open limits %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()

	base := filepath.Base(path)
	var warnings []string
	scanner := bufio.NewScanner(f)
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		key, val, ok, skip := parseTOMLLine(scanner.Text())
		if skip {
			continue
		}
		if !ok {
			warnings = append(warnings, fmt.Sprintf("%s:%d: malformed line skipped", base, lineNo))
			continue
		}
		switch key {
		case "depth":
			n, err := parseNonNegInt(val)
			if err != nil {
				warnings = append(warnings, fmt.Sprintf("%s:%d: invalid depth %q: %v", base, lineNo, val, err))
				continue
			}
			out.Depth = &n
		case "memory":
			n, err := parseNonNegInt(val)
			if err != nil {
				warnings = append(warnings, fmt.Sprintf("%s:%d: invalid memory %q: %v", base, lineNo, val, err))
				continue
			}
			out.MemoryMB = &n
		case "money":
			v, err := parseNonNegFloat(val)
			if err != nil {
				warnings = append(warnings, fmt.Sprintf("%s:%d: invalid money %q: %v", base, lineNo, val, err))
				continue
			}
			out.Money = &v
		case "children":
			n, err := parseNonNegInt(val)
			if err != nil {
				warnings = append(warnings, fmt.Sprintf("%s:%d: invalid children %q: %v", base, lineNo, val, err))
				continue
			}
			out.Children = &n
		case "local_tabs":
			n, err := parseNonNegInt(val)
			if err != nil {
				warnings = append(warnings, fmt.Sprintf("%s:%d: invalid local_tabs %q: %v", base, lineNo, val, err))
				continue
			}
			out.LocalTabs = &n
		default:
			warnings = append(warnings, fmt.Sprintf("%s:%d: unknown key %q skipped", base, lineNo, key))
		}
	}
	if err := scanner.Err(); err != nil {
		return out, warnings, fmt.Errorf("read limits %s: %w", path, err)
	}
	return out, warnings, nil
}

// LoadBudgets reads and parses budgets.toml tolerantly without failing on
// unknown keys or malformed lines. Missing files return an empty Budgets, nil
// warnings, and nil error.
func LoadBudgets(path string) (Budgets, []string, error) {
	out := Budgets{Scopes: map[string]int{}}
	if path == "" {
		return out, nil, nil
	}
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return out, nil, nil
		}
		return out, nil, fmt.Errorf("open budgets %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()

	base := filepath.Base(path)
	var warnings []string
	scanner := bufio.NewScanner(f)
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		key, val, ok, skip := parseTOMLLine(scanner.Text())
		if skip {
			continue
		}
		if !ok {
			warnings = append(warnings, fmt.Sprintf("%s:%d: malformed line skipped", base, lineNo))
			continue
		}
		if key == "total_local_tabs" {
			n, err := parseNonNegInt(val)
			if err != nil {
				warnings = append(warnings, fmt.Sprintf("%s:%d: invalid total_local_tabs %q: %v", base, lineNo, val, err))
				continue
			}
			out.TotalLocalTabs = &n
			continue
		}
		if strings.HasPrefix(key, "scope:") {
			rawScope := strings.TrimPrefix(key, "scope:")
			if rawScope == "" {
				warnings = append(warnings, fmt.Sprintf("%s:%d: empty scope key %q skipped", base, lineNo, key))
				continue
			}
			norm, err := NormalizeScope(rawScope)
			if err != nil || norm == "" {
				if err == nil {
					err = errors.New("scope path cannot be empty")
				}
				warnings = append(warnings, fmt.Sprintf("%s:%d: invalid scope key %q: %v", base, lineNo, key, err))
				continue
			}
			n, err := parseNonNegInt(val)
			if err != nil {
				warnings = append(warnings, fmt.Sprintf("%s:%d: invalid budget for %q (%q): %v", base, lineNo, key, val, err))
				continue
			}
			out.Scopes[norm] = n
			continue
		}
		warnings = append(warnings, fmt.Sprintf("%s:%d: unknown key %q skipped", base, lineNo, key))
	}
	if err := scanner.Err(); err != nil {
		return out, warnings, fmt.Errorf("read budgets %s: %w", path, err)
	}
	return out, warnings, nil
}

// parseTOMLLine parses a single key = value line, stripping inline # comments
// outside quotes and accepting quoted or unquoted keys.
// skip is true for blank or comment-only lines.
func parseTOMLLine(raw string) (key, val string, ok, skip bool) {
	line := strings.TrimRight(raw, "\r")
	line = strings.TrimSpace(stripTOMLComment(line))
	if line == "" {
		return "", "", false, true
	}

	var eqIdx int
	if line[0] == '"' || line[0] == '\'' {
		quote := line[0]
		end := strings.IndexByte(line[1:], quote)
		if end < 0 {
			return "", "", false, false
		}
		key = line[1 : 1+end]
		rest := strings.TrimLeft(line[1+end+1:], " \t")
		if len(rest) == 0 || rest[0] != '=' {
			return "", "", false, false
		}
		eqIdx = len(line) - len(rest)
	} else {
		eqIdx = strings.IndexByte(line, '=')
		if eqIdx <= 0 {
			return "", "", false, false
		}
		key = strings.TrimSpace(line[:eqIdx])
	}
	if key == "" {
		return "", "", false, false
	}
	val = strings.TrimSpace(line[eqIdx+1:])
	if val == "" {
		return "", "", false, false
	}
	return key, val, true, false
}

func stripTOMLComment(s string) string {
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			quote = c
			continue
		}
		if c == '#' {
			return s[:i]
		}
	}
	return s
}

func parseNonNegInt(raw string) (int, error) {
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil {
		return 0, errors.New("expected integer")
	}
	if n < 0 {
		return 0, errors.New("must be non-negative")
	}
	return n, nil
}

func parseNonNegFloat(raw string) (float64, error) {
	v, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil {
		return 0, errors.New("expected number")
	}
	if v < 0 {
		return 0, errors.New("must be non-negative")
	}
	return v, nil
}
