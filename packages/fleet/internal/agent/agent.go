// Package agent resolves harness/model selection, adapters, and direnv wrapping.
package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/cheshirecode/fleet/internal/config"
	"github.com/cheshirecode/fleet/internal/hc"
)

// Options captures CLI flags passed to `fleet agent-exec`.
type Options struct {
	Harness   string
	Model     string
	Lane      string
	PrintCmd  bool
	ExtraArgs []string
}

// Resolved holds the resolved harness, model, lane, and full command argv.
type Resolved struct {
	Harness string
	Model   string
	Lane    string
	Cmd     []string
}

// Env supplies host interactions so resolution is fully unit-testable.
type Env struct {
	Getenv   func(string) string
	Getwd    func() (string, error)
	LookPath func(string) (string, error)
	Stat     func(string) (os.FileInfo, error)
	Client   *hc.Client
	Stderr   io.Writer
	// RunCmd runs helper commands like `git` or `direnv status`.
	RunCmd func(ctx context.Context, dir string, env []string, name string, args ...string) (string, error)
	// Exec replaces the current process. Defaults to syscall.Exec.
	Exec func(argv0 string, argv []string, envv []string) error
}

func (e *Env) fillDefaults() {
	if e.Getenv == nil {
		e.Getenv = os.Getenv
	}
	if e.Getwd == nil {
		e.Getwd = os.Getwd
	}
	if e.LookPath == nil {
		e.LookPath = exec.LookPath
	}
	if e.Stat == nil {
		e.Stat = os.Stat
	}
	if e.Client == nil {
		e.Client = hc.New(nil)
	}
	if e.Stderr == nil {
		e.Stderr = os.Stderr
	}
	if e.RunCmd == nil {
		e.RunCmd = defaultRunCmd
	}
	if e.Exec == nil {
		e.Exec = syscall.Exec
	}
}

// ocModelFallbackDiag is the diagnostic printed when opencode model
// application at spawn fails and the launch falls back to the plain
// `opencode` argv without a model.
const ocModelFallbackDiag = "model=ignored-for-opencode"

// applyOpencodeModel implements ADR-0025 oc spawn-time model application:
// for harness opencode with a non-empty resolved model, create the session
// first via `opencode api session.create --data
// '{"model":{"providerID":P,"id":M}}'` and launch `opencode -s <sessionID>`
// with the remaining argv. The model string is `providerID/modelID[#variant]`;
// the provider is the first segment before the first slash (model ids may
// themselves contain slashes). Best-effort: on any failure it prints the
// fallback diagnostic on stderr and returns argv unchanged — a spawn is never
// failed because model application failed.
func applyOpencodeModel(ctx context.Context, resolved Resolved, env Env) []string {
	if NormalizeHarness(resolved.Harness) != "opencode" || resolved.Model == "" {
		return resolved.Cmd
	}
	sid, err := createOpencodeSession(ctx, resolved.Model, env)
	if err != nil {
		_, _ = fmt.Fprintf(env.Stderr, "fleet agent-exec: %s (session.create: %v)\n", ocModelFallbackDiag, err)
		return resolved.Cmd
	}
	argv := make([]string, 0, len(resolved.Cmd)+2)
	argv = append(argv, resolved.Cmd[0], "-s", sid)
	argv = append(argv, resolved.Cmd[1:]...)
	return argv
}

func defaultRunCmd(ctx context.Context, dir string, env []string, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	if env != nil {
		cmd.Env = env
	}
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		return stdout.String(), err
	}
	return stdout.String(), nil
}

// Resolve applies the 5-level precedence:
//  1. CLI flags (--harness, --model, --lane)
//  2. hc terminal labels on $HC_TERMINAL_ID (fleet.harness, fleet.model, fleet.lane)
//  3. Config file (LANE_<UPPER_SHORT>_* > HARNESS_<KEY>_MODEL > DEFAULT_* > HARNESS_ORDER)
//  4. Environment (HERDR_HARNESS, HERDR_MODEL, HERDR_HARNESS_ORDER)
//  5. First executable on PATH from HARNESS_ORDER
//
// Harness is resolved first so HARNESS_<KEY>_MODEL can apply to the selected harness.
func Resolve(ctx context.Context, opts Options, env Env) (Resolved, error) {
	env.fillDefaults()

	var lblHarness, lblModel, lblLane string
	if termID := env.Getenv("HC_TERMINAL_ID"); termID != "" {
		if _, err := env.LookPath("hc"); err == nil {
			if term, _, err := env.Client.Get(ctx, termID); err == nil {
				lblHarness = term.Labels["fleet.harness"]
				lblModel = term.Labels["fleet.model"]
				lblLane = term.Labels["fleet.lane"]
			}
		}
	}

	lane := firstNonEmpty(opts.Lane, lblLane)
	cfgPath := config.ConfigFile(env.Getenv)
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return Resolved{}, fmt.Errorf("load config: %w", err)
	}

	harness := firstNonEmpty(
		opts.Harness,
		lblHarness,
		cfg.LaneHarness(lane),
		cfg.DefaultHarness(),
		env.Getenv("HERDR_HARNESS"),
	)

	order := cfg.HarnessOrder()
	if len(order) == 0 {
		if envOrder := strings.Fields(env.Getenv("HERDR_HARNESS_ORDER")); len(envOrder) > 0 {
			order = envOrder
		} else {
			order = config.DefaultHarnessOrder
		}
	}

	if harness == "" {
		for _, candidate := range order {
			if _, err := env.LookPath(candidate); err == nil {
				harness = candidate
				break
			}
		}
	}
	if harness == "" {
		return Resolved{}, fmt.Errorf("no harness found on PATH (searched: %s)", strings.Join(order, " "))
	}

	harness = NormalizeHarness(harness)

	model := firstNonEmpty(
		opts.Model,
		lblModel,
		cfg.LaneModel(lane),
		cfg.HarnessModel(harness),
		cfg.DefaultModel(),
		env.Getenv("HERDR_MODEL"),
	)

	harnessArgs := cfg.HarnessArgs(harness)
	mergedArgs := make([]string, 0, len(harnessArgs)+len(opts.ExtraArgs))
	mergedArgs = append(mergedArgs, harnessArgs...)
	mergedArgs = append(mergedArgs, opts.ExtraArgs...)

	return Resolved{
		Harness: harness,
		Model:   model,
		Lane:    lane,
		Cmd:     BuildCommand(harness, model, mergedArgs),
	}, nil
}

// NormalizeHarness maps short harness aliases to their canonical binary name.
func NormalizeHarness(harness string) string {
	if harness == "oc" {
		return "opencode"
	}
	return harness
}

// DefaultSettleSeconds returns the built-in startup settle window for harness.
func DefaultSettleSeconds(harness string) int {
	switch NormalizeHarness(harness) {
	case "opencode":
		return 4
	case "agy":
		return 12
	default:
		return 8
	}
}

// BuildCommand builds the interactive argv for the selected harness.
func BuildCommand(harness, model string, extraArgs []string) []string {
	harness = NormalizeHarness(harness)
	cmd := make([]string, 0, len(extraArgs)+4)
	cmd = append(cmd, harness)
	switch harness {
	case "claude", "agy":
		if model != "" {
			cmd = append(cmd, "--model", model)
		}
	case "opencode":
		// OpenCode v2 root command rejects -m; model selection comes from config/session.
	case "gemini":
		if model != "" {
			cmd = append(cmd, "-m", model)
		}
	case "codex":
		cmd = append(cmd, "--no-daemon")
		if model != "" {
			cmd = append(cmd, "-m", model)
		}
	default:
		if model != "" {
			cmd = append(cmd, "--model", model)
		}
	}
	cmd = append(cmd, extraArgs...)
	return cmd
}

// FormatCommand formats argv for human-readable `--print-cmd` output.
func FormatCommand(argv []string) string {
	parts := make([]string, 0, len(argv))
	for _, tok := range argv {
		parts = append(parts, quoteToken(tok))
	}
	return strings.Join(parts, " ")
}

// PrintCmdDiagnostic returns an optional stderr diagnostic line for `--print-cmd`
// when a resolved setting is intentionally not passed on argv. For opencode,
// the model is applied at spawn time via `opencode api session.create` +
// `opencode -s <sessionID>` (ADR-0025 amendment, 2026-12-25), not on argv.
func PrintCmdDiagnostic(resolved Resolved) string {
	if NormalizeHarness(resolved.Harness) == "opencode" && resolved.Model != "" {
		return "model=applied-via-opencode-session-create"
	}
	return ""
}

// createOpencodeSession creates an opencode session carrying the resolved
// model via `opencode api session.create` and returns the new session id.
// The model string is `providerID/modelID[#variant]`; the provider is the
// first segment before the first slash (model ids may themselves contain
// slashes, e.g. `openrouter/deepseek/deepseek-v4.1-flash#low`).
func createOpencodeSession(ctx context.Context, model string, env Env) (string, error) {
	provider, id, ok := strings.Cut(model, "/")
	if !ok || provider == "" || id == "" {
		return "", fmt.Errorf("malformed model %q: want providerID/modelID", model)
	}
	payload := fmt.Sprintf(`{"model":{"providerID":%q,"id":%q}}`, provider, id)
	out, err := env.RunCmd(ctx, "", nil, "opencode", "api", "session.create", "--data", payload)
	if err != nil {
		return "", fmt.Errorf("opencode api session.create: %w", err)
	}
	var reply struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &reply); err != nil {
		return "", fmt.Errorf("parse session.create reply: %w", err)
	}
	if reply.Data.ID == "" {
		return "", errors.New("session.create reply has no data.id")
	}
	return reply.Data.ID, nil
}

func quoteToken(tok string) string {
	if tok == "" {
		return "''"
	}
	needsQuote := false
	for i := 0; i < len(tok); i++ {
		ch := tok[i]
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') {
			continue
		}
		switch ch {
		case '-', '_', '.', '/', ':', '@', '+', '=':
			continue
		default:
			needsQuote = true
		}
	}
	if !needsQuote {
		return tok
	}
	return "'" + strings.ReplaceAll(tok, "'", `'\''`) + "'"
}

// FindEnvrcDir locates the nearest applicable .envrc directory for harness.
func FindEnvrcDir(ctx context.Context, harness string, env Env) string {
	env.fillDefaults()

	cwd, err := env.Getwd()
	if err == nil && cwd != "" {
		if fileExists(env.Stat, filepath.Join(cwd, ".envrc")) {
			return cwd
		}
		if top, err := env.RunCmd(ctx, cwd, nil, "git", "rev-parse", "--show-toplevel"); err == nil {
			top = strings.TrimSpace(top)
			if top != "" && fileExists(env.Stat, filepath.Join(top, ".envrc")) {
				return top
			}
		}
	}

	if harness == "opencode" {
		if explicit := env.Getenv("HERDR_DOTFILES_DIR"); explicit != "" {
			if fileExists(env.Stat, filepath.Join(explicit, ".envrc")) {
				return explicit
			}
		}
		home := env.Getenv("HOME")
		if home != "" {
			candidates := []string{
				filepath.Join(home, "projects", "dotfiles"),
				filepath.Join(home, "Documents", "oss", "dotfiles"),
				filepath.Join(home, "dotfiles"),
			}
			for _, dir := range candidates {
				if fileExists(env.Stat, filepath.Join(dir, ".envrc")) {
					return dir
				}
			}
		}
	}
	return ""
}

// WrapDirenv wraps argv with `direnv exec <dir>` only when the directory's .envrc
// is explicitly allowed ("Found RC allowed 0"). Otherwise it warns on stderr and
// returns argv unchanged.
func WrapDirenv(ctx context.Context, harness string, argv []string, env Env) []string {
	env.fillDefaults()

	if env.Getenv("HERDR_NO_DIRENV") == "1" {
		return argv
	}
	if _, err := env.LookPath("direnv"); err != nil {
		return argv
	}
	envrcDir := FindEnvrcDir(ctx, harness, env)
	if envrcDir == "" {
		return argv
	}

	cleanEnv := scrubDirenvEnv(os.Environ())
	status, _ := env.RunCmd(ctx, envrcDir, cleanEnv, "direnv", "status")
	if strings.Contains(status, "Found RC allowed 0") {
		wrapped := make([]string, 0, len(argv)+3)
		wrapped = append(wrapped, "direnv", "exec", envrcDir)
		wrapped = append(wrapped, argv...)
		return wrapped
	}

	_, _ = fmt.Fprintf(env.Stderr, "fleet agent-exec: .envrc in %s not allowed by direnv; launching without direnv\n", envrcDir)
	return argv
}

// applyAgyTrust injects an ephemeral `--settings` flag with cwd appended to
// existing `trustedWorkspaces` from ~/.gemini/antigravity-cli/settings.json
// when launching `agy` in a workspace not already trusted (e.g. a fleet
// worktree). Because `agy --settings` replaces specified top-level keys rather
// than merging arrays, existing entries are preserved while omitted keys
// (model, colorScheme, permissions.allow) continue to come from settings.json.
func applyAgyTrust(argv []string, resolved Resolved, env Env) []string {
	if NormalizeHarness(resolved.Harness) != "agy" || len(argv) == 0 {
		return argv
	}
	for _, arg := range argv[1:] {
		if arg == "--settings" || strings.HasPrefix(arg, "--settings=") {
			return argv
		}
	}
	cwd, err := env.Getwd()
	if err != nil || cwd == "" {
		return argv
	}
	cwd = filepath.Clean(cwd)

	var existing []string
	if home := env.Getenv("HOME"); home != "" {
		settingsPath := filepath.Join(home, ".gemini", "antigravity-cli", "settings.json")
		data, err := os.ReadFile(settingsPath)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				_, _ = fmt.Fprintf(env.Stderr, "fleet agent-exec: read %s: %v; launching agy without --settings\n", settingsPath, err)
				return argv
			}
		} else {
			var parsed struct {
				TrustedWorkspaces []string `json:"trustedWorkspaces"`
			}
			if err := json.Unmarshal(data, &parsed); err != nil {
				_, _ = fmt.Fprintf(env.Stderr, "fleet agent-exec: parse %s: %v; launching agy without --settings\n", settingsPath, err)
				return argv
			}
			existing = parsed.TrustedWorkspaces
		}
	} else {
		return argv
	}

	for _, entry := range existing {
		if filepath.Clean(entry) == cwd {
			return argv
		}
	}

	merged := append(slices.Clone(existing), cwd)
	payload, err := json.Marshal(struct {
		TrustedWorkspaces []string `json:"trustedWorkspaces"`
	}{
		TrustedWorkspaces: merged,
	})
	if err != nil {
		return argv
	}
	out := make([]string, 0, len(argv)+2)
	out = append(out, argv...)
	out = append(out, "--settings", string(payload))
	return out
}

// Exec resolves the final command (including optional direnv wrapping) and
// replaces the current process.
func Exec(ctx context.Context, resolved Resolved, env Env) error {
	env.fillDefaults()
	argv := applyOpencodeModel(ctx, resolved, env)
	argv = applyAgyTrust(argv, resolved, env)
	argv = WrapDirenv(ctx, resolved.Harness, argv, env)
	if len(argv) == 0 {
		return errors.New("empty command")
	}
	argv0, err := env.LookPath(argv[0])
	if err != nil {
		return fmt.Errorf("locate %s: %w", argv[0], err)
	}
	return env.Exec(argv0, argv, withFleetEnv(os.Environ(), resolved))
}

// withFleetEnv exports FLEET_LANE and FLEET_HARNESS (overwriting any inherited
// values) so child-side guard hooks can identify the session's lane and
// harness without another hc round-trip.
//
// ADR-0029 §2 also makes the spawned environment deterministic for every
// harness: tool directories that exist on this machine ($HOME/.local/bin,
// $HOME/.local/go/bin, and the active/default nvm node bin directory) are
// prepended to PATH when missing, so a non-login spawn can run node, jq,
// go, and gitleaks without login-shell ceremony. For opencode worker lanes
// (any non-empty lane except personal/butler), OPENCODE_CONFIG_CONTENT is
// set — only when the caller has not already set it — to disable the MCP
// servers workers never route to (paper, worklog-memory, gdrive).
func withFleetEnv(environ []string, resolved Resolved) []string {
	out := make([]string, 0, len(environ)+4)
	pathSeen := false
	ocConfigSeen := false
	for _, entry := range environ {
		switch {
		case strings.HasPrefix(entry, "FLEET_LANE=") || strings.HasPrefix(entry, "FLEET_HARNESS="):
			continue
		case strings.HasPrefix(entry, "PATH="):
			pathSeen = true
			continue
		case strings.HasPrefix(entry, "OPENCODE_CONFIG_CONTENT="):
			ocConfigSeen = true
		}
		out = append(out, entry)
	}
	if resolved.Lane != "" {
		out = append(out, "FLEET_LANE="+resolved.Lane)
	}
	if resolved.Harness != "" {
		out = append(out, "FLEET_HARNESS="+resolved.Harness)
	}
	if pathSeen {
		if path, ok := envValue(environ, "PATH"); ok {
			if augmented, changed := prependToolDirs(path, homeDir(environ)); changed {
				out = append(out, "PATH="+augmented)
			} else {
				out = append(out, "PATH="+path)
			}
		}
	}
	if NormalizeHarness(resolved.Harness) == "opencode" && isWorkerLane(resolved.Lane) && !ocConfigSeen {
		out = append(out, "OPENCODE_CONFIG_CONTENT="+opencodeWorkerMCPContent)
	}
	return out
}

// opencodeWorkerMCPContent is the inline opencode config overlay (native
// OPENCODE_CONFIG_CONTENT support) disabling the MCP servers fleet workers
// never route to. Personal/interactive sessions are unaffected.
const opencodeWorkerMCPContent = `{"mcp":{"paper":{"enabled":false},"worklog-memory":{"enabled":false},"gdrive":{"enabled":false}}}`

// isWorkerLane reports whether lane names a fleet worker/reviewer lane (i.e.
// a lane that must not spawn personal MCP servers). An empty lane is a
// personal/interactive session; the explicit personal and butler lanes are
// the owner's own sessions.
func isWorkerLane(lane string) bool {
	l := strings.ToLower(strings.TrimSpace(lane))
	l = strings.TrimPrefix(l, "fleet-")
	if l == "" {
		return false
	}
	return l != "personal" && l != "butler"
}

// envValue finds key's value in an environ slice.
func envValue(environ []string, key string) (string, bool) {
	prefix := key + "="
	for _, entry := range environ {
		if strings.HasPrefix(entry, prefix) {
			return strings.TrimPrefix(entry, prefix), true
		}
	}
	return "", false
}

// homeDir extracts HOME from an environ slice.
func homeDir(environ []string) string {
	home, _ := envValue(environ, "HOME")
	return home
}

// prependToolDirs prepends the deterministic ADR-0029 §2 tool directories
// (those that exist under home) ahead of the existing PATH value, skipping
// directories already present. It reports whether the value changed.
func prependToolDirs(existingPath, home string) (string, bool) {
	dirs := fleetToolDirs(home)
	if len(dirs) == 0 {
		return existingPath, false
	}
	seen := make(map[string]bool, len(dirs))
	for _, e := range filepath.SplitList(existingPath) {
		if e != "" {
			seen[filepath.Clean(e)] = true
		}
	}
	add := make([]string, 0, len(dirs))
	for _, d := range dirs {
		if !seen[filepath.Clean(d)] {
			seen[filepath.Clean(d)] = true
			add = append(add, d)
		}
	}
	if len(add) == 0 {
		return existingPath, false
	}
	merged := append(add, existingPath)
	return strings.Join(merged, string(os.PathListSeparator)), true
}

// fleetToolDirs returns the tool directories under home that exist on this
// machine, in prepend order: ~/.local/bin, ~/.local/go/bin, and the
// active/default nvm node bin directory.
func fleetToolDirs(home string) []string {
	if strings.TrimSpace(home) == "" {
		return nil
	}
	candidates := []string{
		filepath.Join(home, ".local", "bin"),
		filepath.Join(home, ".local", "go", "bin"),
	}
	if nvm := nvmNodeBinDir(home); nvm != "" {
		candidates = append(candidates, nvm)
	}
	out := make([]string, 0, len(candidates))
	for _, dir := range candidates {
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			out = append(out, dir)
		}
	}
	return out
}

// nvmNodeBinDir resolves the nvm-managed node bin directory: the version
// named by <home>/.nvm/alias/default when installed, else the newest
// installed version — the same resolution bin/worklog-mcp performs. Returns
// "" when nvm is absent or holds no node install.
func nvmNodeBinDir(home string) string {
	versionsDir := filepath.Join(home, ".nvm", "versions", "node")
	if info, err := os.Stat(versionsDir); err != nil || !info.IsDir() {
		return ""
	}
	if raw, err := os.ReadFile(filepath.Join(home, ".nvm", "alias", "default")); err == nil {
		if v := strings.TrimSpace(string(raw)); v != "" {
			bin := filepath.Join(versionsDir, v, "bin")
			if info, err := os.Stat(bin); err == nil && info.IsDir() {
				return bin
			}
		}
	}
	entries, err := os.ReadDir(versionsDir)
	if err != nil {
		return ""
	}
	best, bestMod, bestVer := "", time.Time{}, ""
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		bin := filepath.Join(versionsDir, e.Name(), "bin")
		nodeInfo, err := os.Stat(filepath.Join(bin, "node"))
		if err != nil || nodeInfo.IsDir() {
			continue
		}
		mod := nodeInfo.ModTime()
		if best == "" || mod.After(bestMod) || (mod.Equal(bestMod) && compareVersions(e.Name(), bestVer) > 0) {
			best, bestMod, bestVer = bin, mod, e.Name()
		}
	}
	return best
}

// compareVersions compares dotted version strings segment by segment
// ("v24.13.0" vs "v22.22.0"): -1 when a < b, 0 when equal, 1 when a > b.
// Non-numeric segments compare as strings.
func compareVersions(a, b string) int {
	as, bs := strings.Split(strings.TrimPrefix(a, "v"), "."), strings.Split(strings.TrimPrefix(b, "v"), ".")
	for i := 0; i < len(as) || i < len(bs); i++ {
		var an, bn int
		if i < len(as) {
			an, _ = strconv.Atoi(as[i])
		}
		if i < len(bs) {
			bn, _ = strconv.Atoi(bs[i])
		}
		if an != bn {
			if an > bn {
				return 1
			}
			return -1
		}
	}
	return 0
}

func scrubDirenvEnv(environ []string) []string {
	out := make([]string, 0, len(environ))
	for _, entry := range environ {
		if strings.HasPrefix(entry, "DIRENV_DIFF=") ||
			strings.HasPrefix(entry, "DIRENV_DIR=") ||
			strings.HasPrefix(entry, "DIRENV_WATCHES=") ||
			strings.HasPrefix(entry, "DIRENV_FILE=") {
			continue
		}
		out = append(out, entry)
	}
	return out
}

func fileExists(stat func(string) (os.FileInfo, error), path string) bool {
	info, err := stat(path)
	return err == nil && !info.IsDir()
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
