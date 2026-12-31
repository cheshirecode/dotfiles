package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// doctorGWSAuth checks the gws binary and GWS_CONFIG_DIR (default
// HOME/.config/gws) for credentials.enc existence and staleness relative to
// token_cache.json. Never reads or prints credential contents.
// Returns a summary fragment and whether doctor should fail (rc=1).
func doctorGWSAuth(deps Deps, out io.Writer) (string, bool) {
	_, binErr := deps.LookPath("gws")
	hasGWS := binErr == nil

	cfgDir := strings.TrimSpace(deps.Getenv("GWS_CONFIG_DIR"))
	if cfgDir == "" {
		if home := strings.TrimSpace(deps.Getenv("HOME")); home != "" {
			cfgDir = filepath.Join(home, ".config", "gws")
		}
	}
	if cfgDir == "" {
		if !hasGWS {
			return "; gws: absent", false
		}
		_, _ = fmt.Fprintf(out, "gws: absent (gws binary present, but HOME/GWS_CONFIG_DIR unset; cannot check credentials.enc)\n")
		return "; gws: absent", false
	}

	credPath := filepath.Join(cfgDir, "credentials.enc")
	credInfo, credErr := os.Stat(credPath)
	if credErr != nil {
		if errors.Is(credErr, os.ErrNotExist) {
			if !hasGWS {
				return "; gws: absent", false
			}
			_, _ = fmt.Fprintf(out, "gws: absent (binary present, credentials.enc missing in %s; run gws auth login)\n", cfgDir)
			return "; gws: absent (no credentials)", false
		}
		_, _ = fmt.Fprintf(out, "gws: unknown (%s: %v)\n", credPath, credErr)
		return "; gws: unknown", true
	}
	if credInfo.IsDir() {
		_, _ = fmt.Fprintf(out, "gws: broken (%s is a directory)\n", credPath)
		return "; gws: broken", true
	}

	// Verify readability without reading or printing any credential bytes.
	f, openErr := os.Open(credPath)
	if openErr != nil {
		_, _ = fmt.Fprintf(out, "gws: unknown (%s unreadable: %v)\n", credPath, openErr)
		return "; gws: unknown", true
	}
	_ = f.Close()

	cachePath := filepath.Join(cfgDir, "token_cache.json")
	cacheInfo, cacheErr := os.Stat(cachePath)
	if cacheErr == nil && credInfo.ModTime().After(cacheInfo.ModTime()) {
		_, _ = fmt.Fprintf(out, "gws warning: credentials.enc is newer than token_cache.json (stale cache; run: rm -f %s)\n", cachePath)
		return "; gws: ok (stale token_cache.json)", false
	}
	if cacheErr != nil && !errors.Is(cacheErr, os.ErrNotExist) {
		_, _ = fmt.Fprintf(out, "gws warning: cannot stat %s: %v\n", cachePath, cacheErr)
	}
	return "; gws: ok", false
}

// doctorMCPConfig inspects HOME/.gemini/antigravity-cli/mcp_config.json for
// configured mcpServers (especially worklog-memory) and verifies each server's
// command exists and is executable. Invalid JSON is reported as broken.
func doctorMCPConfig(deps Deps, out io.Writer) (string, bool) {
	home := strings.TrimSpace(deps.Getenv("HOME"))
	if home == "" {
		return "; mcp-config: absent", false
	}
	cfgPath := filepath.Join(home, ".gemini", "antigravity-cli", "mcp_config.json")
	data, err := os.ReadFile(cfgPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "; mcp-config: absent", false
		}
		_, _ = fmt.Fprintf(out, "mcp-config: unknown (%s: %v)\n", cfgPath, err)
		return "; mcp-config: unknown", true
	}

	var parsed struct {
		MCPServers map[string]struct {
			Command   string `json:"command"`
			URL       string `json:"url"`
			ServerURL string `json:"serverUrl"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		_, _ = fmt.Fprintf(out, "mcp-config: broken (%s: invalid JSON: %v)\n", cfgPath, err)
		return "; mcp-config: broken", true
	}
	if len(parsed.MCPServers) == 0 {
		return "; mcp-config: absent", false
	}

	names := make([]string, 0, len(parsed.MCPServers))
	for name := range parsed.MCPServers {
		names = append(names, name)
	}
	sort.Strings(names)

	okCount, brokenCount, unknownCount := 0, 0, 0
	hasWorklog := false
	for _, name := range names {
		if name == "worklog-memory" {
			hasWorklog = true
		}
		srv := parsed.MCPServers[name]
		cmd := strings.TrimSpace(srv.Command)
		if cmd == "" {
			if strings.TrimSpace(srv.URL) != "" || strings.TrimSpace(srv.ServerURL) != "" {
				okCount++
				continue
			}
			brokenCount++
			_, _ = fmt.Fprintf(out, "mcp-config broken: %s (missing command)\n", name)
			continue
		}
		state, detail := checkMCPServerCommand(cmd, deps.LookPath)
		switch state {
		case "ok":
			okCount++
		case "unknown":
			unknownCount++
			_, _ = fmt.Fprintf(out, "mcp-config unknown: %s (%s)\n", name, detail)
		default:
			brokenCount++
			_, _ = fmt.Fprintf(out, "mcp-config broken: %s (%s)\n", name, detail)
		}
	}

	if !hasWorklog {
		_, _ = fmt.Fprintf(out, "mcp-config warning: worklog-memory absent in %s\n", cfgPath)
	}

	if brokenCount > 0 {
		return fmt.Sprintf("; mcp-config: broken (%d)", brokenCount), true
	}
	if unknownCount > 0 {
		return fmt.Sprintf("; mcp-config: unknown (%d)", unknownCount), true
	}
	return fmt.Sprintf("; mcp-config: ok (%d)", okCount), false
}

// checkMCPServerCommand checks whether an MCP server command exists and is
// executable. Explicit paths are verified via os.Stat (mode bits 0111);
// bare command names are resolved via lookPath.
func checkMCPServerCommand(cmd string, lookPath func(string) (string, error)) (state, detail string) {
	if filepath.IsAbs(cmd) || strings.ContainsRune(cmd, filepath.Separator) {
		info, err := os.Stat(cmd)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return "broken", fmt.Sprintf("%s not found", cmd)
			}
			return "unknown", fmt.Sprintf("%s: %v", cmd, err)
		}
		if info.IsDir() {
			return "broken", fmt.Sprintf("%s is a directory", cmd)
		}
		if info.Mode()&0o111 == 0 {
			return "broken", fmt.Sprintf("%s not executable", cmd)
		}
		return "ok", ""
	}
	if _, err := lookPath(cmd); err != nil {
		return "broken", fmt.Sprintf("%s not found on PATH", cmd)
	}
	return "ok", ""
}

// doctorAgyAuth checks the agy OAuth token file for non-empty presence without
// ever opening, reading, or printing its contents.
func doctorAgyAuth(deps Deps, out io.Writer) (string, bool) {
	home := strings.TrimSpace(deps.Getenv("HOME"))
	if home == "" {
		return "; agy-auth: absent", false
	}
	tokPath := filepath.Join(home, ".gemini", "antigravity-cli", "antigravity-oauth-token-unified")
	info, err := os.Stat(tokPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "; agy-auth: absent", false
		}
		_, _ = fmt.Fprintf(out, "agy-auth: unknown (%s: %v)\n", tokPath, err)
		return "; agy-auth: unknown", true
	}
	if info.IsDir() {
		_, _ = fmt.Fprintf(out, "agy-auth: broken (%s is a directory)\n", tokPath)
		return "; agy-auth: broken", true
	}
	if info.Size() == 0 {
		_, _ = fmt.Fprintf(out, "agy-auth: broken (%s is empty (0 bytes))\n", tokPath)
		return "; agy-auth: broken", true
	}
	return "; agy-auth: ok", false
}

// doctorGHAuth checks `gh auth status` when gh is on PATH. Classify its
// no-account diagnostic without printing the command's output.
func doctorGHAuth(ctx context.Context, deps Deps, out io.Writer) (string, bool) {
	if _, err := deps.LookPath("gh"); err != nil {
		return "; gh-auth: absent", false
	}
	_, stderr, exitCode, err := deps.ExecCmd(ctx, "gh", "auth", "status")
	if err != nil {
		_, _ = fmt.Fprintf(out, "gh-auth: unknown (exec error: %v)\n", err)
		return "; gh-auth: unknown", true
	}
	if exitCode == 1 && strings.HasPrefix(strings.TrimSpace(string(stderr)), "You are not logged into any GitHub hosts.") {
		return "; gh-auth: absent (no account configured)", false
	}
	if exitCode != 0 {
		_, _ = fmt.Fprintf(out, "gh-auth: broken (gh auth status exited %d; run gh auth login)\n", exitCode)
		return "; gh-auth: broken", true
	}
	return "; gh-auth: ok", false
}
