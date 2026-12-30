package hooks

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Check states: ok (guard installed), absent (not installed), broken (config
// exists but is invalid or hostile to merging), unsupported (no hook API).
const (
	StateOK          = "ok"
	StateAbsent      = "absent"
	StateBroken      = "broken"
	StateUnsupported = "unsupported"
)

// Options configures Check and Install. Home must be set explicitly (tests use
// t.TempDir()); Install refuses to guess.
type Options struct {
	Home   string
	DryRun bool
	Stdout io.Writer
	Stderr io.Writer
}

// CheckResult is the four-state per-harness hook status.
type CheckResult struct {
	Harness string `json:"harness"`
	State   string `json:"state"`
	Detail  string `json:"detail,omitempty"`
	Path    string `json:"path,omitempty"`
}

// Harnesses lists the harnesses the installer knows about, in install order.
func Harnesses() []string {
	return []string{"agy", "claude", "gemini", "opencode", "codex"}
}

type jsonSpec struct {
	harness string
	relPath string
	topKeys []string // nested path to the hook-entry array
	matcher string
	command string
	// timeoutMS is the pending hook timeout in milliseconds; 0 = unset. An
	// installed managed hook carrying a different timeout is a change.
	timeoutMS int
}

var jsonSpecs = []jsonSpec{
	{
		harness: "agy",
		relPath: filepath.Join(".gemini", "config", "hooks.json"),
		// Antigravity hooks.json keys each hook group by name, mapping to its
		// event configuration (agy-customizations/docs/hooks.md):
		// {"fleet-orchestrator-guard": {"PreToolUse": [...]}}.
		topKeys: []string{"fleet-orchestrator-guard", "PreToolUse"},
		matcher: "write_file|edit_file|replace_file_content|multi_replace_file_content|write_to_file|run_command|read_file|view_file|grep|glob|search|search_web|read_url_content",
		command: "fleet hook pre-tool --harness agy",
	},
	{
		harness: "claude",
		relPath: filepath.Join(".claude", "settings.json"),
		topKeys: []string{"hooks", "PreToolUse"},
		matcher: "Write|Edit|MultiEdit|NotebookEdit|Bash|Read|Grep|Glob|WebSearch|WebFetch",
		command: "fleet hook pre-tool --harness claude",
	},
	{
		harness: "gemini",
		relPath: filepath.Join(".gemini", "settings.json"),
		topKeys: []string{"hooks", "BeforeTool"},
		matcher: "write_file|replace|run_shell_command|read_file|grep|glob|search|web_search|web_fetch",
		command: "fleet hook pre-tool --harness gemini",
	},
}

var opencodeRelPath = filepath.Join(".config", "opencode", "plugins", "fleet-orchestrator-guard.js")

const opencodeCommand = "fleet hook pre-tool --harness opencode"

func (o *Options) out() io.Writer {
	if o.Stdout == nil {
		return io.Discard
	}
	return o.Stdout
}

func configPath(home, rel string) string {
	return filepath.Join(home, rel)
}

// Check reports the four-state hook status for every harness. It only reads
// files, never spawns subprocesses. An unset Home is an error so diagnostics
// cannot silently probe the wrong machine's home.
func Check(opts Options) ([]CheckResult, error) {
	if opts.Home == "" {
		return nil, fmt.Errorf("hooks: HOME is unset; cannot locate harness configs")
	}
	results := make([]CheckResult, 0, len(Harnesses()))
	for _, spec := range jsonSpecs {
		results = append(results, checkJSON(opts, spec))
	}
	results = append(results, checkOpencode(opts))
	results = append(results, CheckResult{
		Harness: "codex",
		State:   StateUnsupported,
		Detail:  "codex CLI has no pre-tool blocking hook API; guard not installable (report unsupported, not skipped silently)",
	})
	return results, nil
}

func checkJSON(opts Options, spec jsonSpec) CheckResult {
	path := configPath(opts.Home, spec.relPath)
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return CheckResult{Harness: spec.harness, State: StateAbsent, Detail: "not installed (config missing)", Path: path}
	}
	if err != nil {
		return CheckResult{Harness: spec.harness, State: StateBroken, Detail: err.Error(), Path: path}
	}
	state, detail := inspectJSON(raw, spec)
	return CheckResult{Harness: spec.harness, State: state, Detail: detail, Path: path}
}

func inspectJSON(raw []byte, spec jsonSpec) (string, string) {
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return StateBroken, fmt.Sprintf("invalid JSON: %v", err)
	}
	arr, state, detail := hookArray(doc, spec.topKeys)
	if arr == nil {
		return state, detail
	}
	if entryPresent(arr, spec.command) {
		return StateOK, "guard entry installed"
	}
	return StateAbsent, "config exists but guard entry missing (run fleet setup)"
}

// hookArray navigates topKeys to the hook-entry array. Missing intermediate
// keys are tolerated (absent); a non-object intermediate or non-array final
// key is broken.
func hookArray(doc map[string]any, topKeys []string) ([]any, string, string) {
	var cur any = doc
	for i, key := range topKeys {
		obj, ok := cur.(map[string]any)
		if !ok {
			return nil, StateBroken, fmt.Sprintf("config key %q is not an object", strings.Join(topKeys[:i], "."))
		}
		next, exists := obj[key]
		if !exists {
			return nil, StateAbsent, "hook array missing"
		}
		if i == len(topKeys)-1 {
			arr, ok := next.([]any)
			if !ok {
				return nil, StateBroken, fmt.Sprintf("config key %q is not an array", strings.Join(topKeys, "."))
			}
			return arr, "", ""
		}
		cur = next
	}
	return nil, StateBroken, "unreachable"
}

func entryPresent(arr []any, command string) bool {
	for _, el := range arr {
		obj, ok := el.(map[string]any)
		if !ok {
			continue
		}
		hooks, ok := obj["hooks"].([]any)
		if !ok {
			continue
		}
		for _, h := range hooks {
			hookObj, ok := h.(map[string]any)
			if !ok {
				continue
			}
			if cmd, ok := hookObj["command"].(string); ok && cmd == command {
				return true
			}
		}
	}
	return false
}

func isOpencodeV2Plugin(src string) bool {
	if !strings.Contains(src, opencodeCommand) {
		return false
	}
	hasDefault := strings.Contains(src, "export default")
	hasID := strings.Contains(src, `id: "fleet-orchestrator-guard"`) || strings.Contains(src, `id: 'fleet-orchestrator-guard'`)
	hasEntry := strings.Contains(src, "setup(") || strings.Contains(src, "effect(")
	return hasDefault && hasID && hasEntry
}

func isLegacyOpencodeV1Plugin(src string) bool {
	return strings.Contains(src, opencodeCommand) && strings.Contains(src, "export const FleetOrchestratorGuard")
}

func checkOpencode(opts Options) CheckResult {
	path := configPath(opts.Home, opencodeRelPath)
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return CheckResult{Harness: "opencode", State: StateAbsent, Detail: "not installed (plugin missing)", Path: path}
	}
	if err != nil {
		return CheckResult{Harness: "opencode", State: StateBroken, Detail: err.Error(), Path: path}
	}
	src := string(raw)
	if isOpencodeV2Plugin(src) {
		return CheckResult{Harness: "opencode", State: StateOK, Detail: "guard plugin installed (v2 default export)", Path: path}
	}
	if isLegacyOpencodeV1Plugin(src) {
		return CheckResult{Harness: "opencode", State: StateBroken, Detail: "legacy V1 named-export plugin detected (missing default export with id and setup/effect; run fleet setup)", Path: path}
	}
	return CheckResult{Harness: "opencode", State: StateBroken, Detail: "plugin file exists but is not the fleet guard (refusing to clobber)", Path: path}
}

// Install idempotently merges the guard hook into each supported harness
// config. It is non-destructive: existing user settings and hook entries are
// preserved, broken configs abort instead of being overwritten, and dry-run
// prints planned changes without mutating files.
func Install(opts Options) error {
	if opts.Home == "" {
		return fmt.Errorf("hooks: HOME is unset; refusing to guess an install location")
	}
	for _, spec := range jsonSpecs {
		if err := installJSON(opts, spec); err != nil {
			return err
		}
	}
	if err := installOpencode(opts); err != nil {
		return err
	}
	if opts.Stderr != nil {
		_, _ = fmt.Fprintf(opts.Stderr, "hooks: codex unsupported (no pre-tool blocking hook API in Codex CLI) - not installed\n")
	}
	return nil
}

func installJSON(opts Options, spec jsonSpec) error {
	path := configPath(opts.Home, spec.relPath)
	res := checkJSON(opts, spec)
	switch res.State {
	case StateOK:
		return reinstallJSON(opts, spec, path)
	case StateBroken:
		return fmt.Errorf("hooks: %s: %s (%s) - fix or remove it first", spec.harness, res.State, res.Detail)
	}

	var doc map[string]any
	if _, statErr := os.Stat(path); statErr == nil {
		// Config exists; merge into it to preserve user settings. Decided by
		// file existence, never by a human-readable detail string.
		raw, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("hooks: %s: read %s: %w", spec.harness, path, err)
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			return fmt.Errorf("hooks: %s: invalid JSON in %s: %w", spec.harness, path, err)
		}
	} else {
		doc = map[string]any{}
	}

	arr, state, _ := hookArray(doc, spec.topKeys)
	switch state {
	case StateBroken:
		return fmt.Errorf("hooks: %s: %s in %s - refusing to overwrite", spec.harness, state, path)
	case StateAbsent:
		if err := ensureArray(doc, spec.topKeys); err != nil {
			return fmt.Errorf("hooks: %s: %w", spec.harness, err)
		}
		arr, _, _ = hookArray(doc, spec.topKeys)
	}
	arr = append(arr, guardEntry(spec.matcher, spec.command))
	if err := setArray(doc, spec.topKeys, arr); err != nil {
		return fmt.Errorf("hooks: %s: %w", spec.harness, err)
	}

	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return fmt.Errorf("hooks: %s: encode: %w", spec.harness, err)
	}
	out = append(out, '\n')
	return writeConfig(opts, spec.harness, path, out)
}

// ---- Managed-hook change warning (ADR-0017 item 8) ----

// hookChange records how an installed managed hook entry differs from the
// pending install. A replaced or changed hook must warn; fresh additions
// (found == false) and unchanged hooks stay silent.
type hookChange struct {
	found        bool
	matcher      bool
	timeout      bool
	oldMatcher   string
	oldTimeoutMS int // 0 = unset
}

// changed reports whether the installed entry differs from the pending install.
func (c hookChange) changed() bool { return c.found && (c.matcher || c.timeout) }

// warning renders the change as one stderr line. Empty for fresh additions
// and unchanged hooks.
func (c hookChange) warning(harness string, spec jsonSpec) string {
	if !c.changed() {
		return ""
	}
	var parts []string
	if c.matcher {
		parts = append(parts, fmt.Sprintf("matcher changed (was %q, now %q)", c.oldMatcher, spec.matcher))
	}
	if c.timeout {
		parts = append(parts, fmt.Sprintf("timeout changed (was %s, now %s)", timeoutRender(c.oldTimeoutMS), timeoutRender(spec.timeoutMS)))
	}
	return fmt.Sprintf("hooks: %s: replacing managed hook entry with %s - verify this change is intended",
		harness, strings.Join(parts, " and "))
}

func timeoutRender(ms int) string {
	if ms <= 0 {
		return "unset"
	}
	return fmt.Sprintf("%dms", ms)
}

// inspectManagedHook locates the managed entry (matched by command) in arr
// and compares its matcher and timeout against the pending spec. found stays
// false when no managed entry exists.
func inspectManagedHook(arr []any, spec jsonSpec) hookChange {
	var c hookChange
	for _, el := range arr {
		obj, ok := el.(map[string]any)
		if !ok {
			continue
		}
		hookObjs, ok := obj["hooks"].([]any)
		if !ok {
			continue
		}
		for _, h := range hookObjs {
			hookObj, ok := h.(map[string]any)
			if !ok {
				continue
			}
			if cmd, ok := hookObj["command"].(string); !ok || cmd != spec.command {
				continue
			}
			c.found = true
			c.oldMatcher, _ = obj["matcher"].(string)
			c.matcher = c.oldMatcher != spec.matcher
			c.oldTimeoutMS = hookTimeoutMS(hookObj)
			c.timeout = c.oldTimeoutMS != spec.timeoutMS
			return c
		}
	}
	return c
}

// hookTimeoutMS reads the hook's timeout field. JSON decoding yields float64;
// a missing or non-numeric timeout counts as unset.
func hookTimeoutMS(hookObj map[string]any) int {
	switch v := hookObj["timeout"].(type) {
	case float64:
		return int(v)
	case int:
		return v
	}
	return 0
}

// applyHookChange rewrites the managed entry in place to the pending matcher
// and timeout (a pending timeout of 0 removes the field).
func applyHookChange(arr []any, spec jsonSpec) bool {
	for _, el := range arr {
		obj, ok := el.(map[string]any)
		if !ok {
			continue
		}
		hookObjs, ok := obj["hooks"].([]any)
		if !ok {
			continue
		}
		for _, h := range hookObjs {
			hookObj, ok := h.(map[string]any)
			if !ok {
				continue
			}
			if cmd, ok := hookObj["command"].(string); !ok || cmd != spec.command {
				continue
			}
			obj["matcher"] = spec.matcher
			if spec.timeoutMS > 0 {
				hookObj["timeout"] = spec.timeoutMS
			} else {
				delete(hookObj, "timeout")
			}
			return true
		}
	}
	return false
}

// reinstallJSON handles the already-installed state: unchanged hooks stay
// silent, but a managed entry whose matcher/timeout differs from the pending
// install is updated in place and warned about once on stderr (ADR-0017
// item 8), so a changed hook cannot ship silently.
func reinstallJSON(opts Options, spec jsonSpec, path string) error {
	change, err := installedHookChange(opts, spec, path)
	if err != nil {
		return err
	}
	if !change.changed() {
		_, _ = fmt.Fprintf(opts.out(), "hooks: %s ok (already installed: %s)\n", spec.harness, path)
		return nil
	}
	if warn := change.warning(spec.harness, spec); warn != "" && opts.Stderr != nil {
		_, _ = fmt.Fprintf(opts.Stderr, "%s\n", warn)
	}
	if opts.DryRun {
		_, _ = fmt.Fprintf(opts.out(), "hooks: [dry-run] %s: would update managed hook entry at %s\n", spec.harness, path)
		return nil
	}
	return updateManagedHook(opts, spec, path)
}

// installedHookChange parses the installed config and reports how its managed
// entry differs from the pending spec. An unparseable or absent array counts
// as not-found (nothing managed to warn about).
func installedHookChange(opts Options, spec jsonSpec, path string) (hookChange, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return hookChange{}, fmt.Errorf("hooks: %s: read %s: %w", spec.harness, path, err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return hookChange{}, fmt.Errorf("hooks: %s: invalid JSON in %s: %w", spec.harness, path, err)
	}
	arr, _, _ := hookArray(doc, spec.topKeys)
	if arr == nil {
		return hookChange{}, nil
	}
	return inspectManagedHook(arr, spec), nil
}

// updateManagedHook rewrites the installed config with the pending matcher
// and timeout on the managed entry, preserving every other setting.
func updateManagedHook(opts Options, spec jsonSpec, path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("hooks: %s: read %s: %w", spec.harness, path, err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return fmt.Errorf("hooks: %s: invalid JSON in %s: %w", spec.harness, path, err)
	}
	arr, state, _ := hookArray(doc, spec.topKeys)
	if state != "" {
		return fmt.Errorf("hooks: %s: %s in %s - refusing to overwrite", spec.harness, state, path)
	}
	if !applyHookChange(arr, spec) {
		return fmt.Errorf("hooks: %s: managed hook entry vanished while updating %s", spec.harness, path)
	}
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return fmt.Errorf("hooks: %s: encode: %w", spec.harness, err)
	}
	out = append(out, '\n')
	return writeConfig(opts, spec.harness, path, out)
}

func ensureArray(doc map[string]any, topKeys []string) error {
	cur := doc
	for i, key := range topKeys {
		if i == len(topKeys)-1 {
			cur[key] = []any{}
			return nil
		}
		next, ok := cur[key].(map[string]any)
		if !ok {
			next = map[string]any{}
			cur[key] = next
		}
		cur = next
	}
	return nil
}

func setArray(doc map[string]any, topKeys []string, arr []any) error {
	cur := doc
	for i, key := range topKeys {
		if i == len(topKeys)-1 {
			cur[key] = arr
			return nil
		}
		cur = cur[key].(map[string]any)
	}
	return nil
}

func guardEntry(matcher, command string) map[string]any {
	return map[string]any{
		"matcher": matcher,
		"hooks": []any{
			map[string]any{
				"type":    "command",
				"command": command,
			},
		},
	}
}

const opencodePlugin = `// fleet-orchestrator-guard: blocks direct hands-on tool calls in
// fleet-orchestrator sessions by delegating the verdict to
// ` + "`fleet hook pre-tool --harness opencode`" + `. Installed by ` + "`fleet setup`" + `.
import { execFileSync } from "node:child_process";

const GUARDED_TOOLS = new Set(["write", "edit", "patch", "multiedit", "bash", "read", "grep", "glob", "webfetch", "websearch"]);

export default {
	id: "fleet-orchestrator-guard",
	async setup(ctx) {
		await ctx.permission.hook("evaluate", async (event) => {
			// Invoke the guard when the lane is known-orchestrator, or when the lane
			// is unset but we are inside a herdr terminal (let the hook resolve the
			// lane via hc, matching the fail-open-to-hook behavior of the other
			// harnesses).
			const lane = process.env.FLEET_LANE ?? "";
			if (lane !== "fleet-orchestrator" && (lane || !process.env.HC_TERMINAL_ID)) return;
			const tool = String(event?.action ?? "");
			if (!GUARDED_TOOLS.has(tool)) return;
			const resources = event?.resources;
			let args;
			if (Array.isArray(resources)) {
				const first = String(resources[0] ?? "");
				args = tool === "bash" ? { command: first } : { file_path: first };
			} else {
				args = resources ?? {};
			}
			const payload = JSON.stringify({ tool, args });
			let out;
			try {
				out = execFileSync("fleet", ["hook", "pre-tool", "--harness", "opencode"], {
					input: payload,
					encoding: "utf8",
				});
			} catch (err) {
				throw new Error(` + "`fleet-orchestrator-guard: fleet hook pre-tool failed: ${err}`" + `);
			}
			let decision;
			try {
				decision = JSON.parse(out);
			} catch {
				throw new Error(` + "`fleet-orchestrator-guard: unparseable fleet hook output: ${out}`" + `);
			}
			if (decision && decision.decision === "deny") {
				event.effect = "deny";
				event.message = decision.reason ?? "denied by orchestrator guard";
			}
		});
	},
};
`

func installOpencode(opts Options) error {
	path := configPath(opts.Home, opencodeRelPath)
	res := checkOpencode(opts)
	switch res.State {
	case StateOK:
		_, _ = fmt.Fprintf(opts.out(), "hooks: opencode ok (already installed: %s)\n", path)
		return nil
	case StateBroken:
		// Upgrade our own legacy V1 named-export plugin in place; never clobber foreign files.
		if raw, err := os.ReadFile(path); err == nil && isLegacyOpencodeV1Plugin(string(raw)) {
			_, _ = fmt.Fprintf(opts.out(), "hooks: opencode upgrading legacy V1 plugin at %s\n", path)
			return writeConfig(opts, "opencode", path, []byte(opencodePlugin))
		}
		return fmt.Errorf("hooks: opencode: %s (%s) - fix or remove it first", res.State, res.Detail)
	}
	return writeConfig(opts, "opencode", path, []byte(opencodePlugin))
}

// writeConfig prints the dry-run plan or atomically writes temp+rename.
func writeConfig(opts Options, harness, path string, data []byte) error {
	if opts.DryRun {
		_, _ = fmt.Fprintf(opts.out(), "hooks: [dry-run] %s: would write %s\n", harness, path)
		return nil
	}
	perm := os.FileMode(0o600)
	if info, err := os.Stat(path); err == nil {
		perm = info.Mode().Perm()
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("hooks: %s: create %s: %w", harness, dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".fleet-hook-*.tmp")
	if err != nil {
		return fmt.Errorf("hooks: %s: temp file: %w", harness, err)
	}
	tmpName := tmp.Name()
	defer func() {
		if tmpName != "" {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("hooks: %s: write temp: %w", harness, err)
	}
	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		return fmt.Errorf("hooks: %s: chmod temp: %w", harness, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("hooks: %s: close temp: %w", harness, err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("hooks: %s: rename into place: %w", harness, err)
	}
	tmpName = ""
	_, _ = fmt.Fprintf(opts.out(), "hooks: %s installed %s\n", harness, path)
	return nil
}
