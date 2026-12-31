package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/cheshirecode/fleet/internal/agent"
	"github.com/cheshirecode/fleet/internal/config"
	"github.com/cheshirecode/fleet/internal/hc"
)

// OpenCode does not send the status report Core's default template readiness
// requires. Request quiet readiness for this launch while retaining the lane
// instructions and Core's template-specific input settings.
func runManagedTemplate(ctx context.Context, opts hc.RunOptions, harness string, deps Deps) (hc.Terminal, error) {
	if agent.NormalizeHarness(harness) != "opencode" || opts.On != "" {
		return deps.Client.Run(ctx, opts)
	}
	dir := config.TemplateDir(deps.Getenv)
	raw, err := os.ReadFile(filepath.Join(dir, opts.Template+".md"))
	if errors.Is(err, os.ErrNotExist) {
		return deps.Client.Run(ctx, opts)
	}
	if err != nil {
		return hc.Terminal{}, err
	}
	text := strings.ReplaceAll(string(raw), "\r\n", "\n")
	header, ok := strings.CutPrefix(text, "---\n")
	front, body, closed := strings.Cut(header, "\n---")
	if !ok || !closed {
		return deps.Client.Run(ctx, opts) // Core reports malformed templates.
	}
	for _, line := range strings.Split(front, "\n") {
		if key, _, ok := strings.Cut(line, ":"); ok && strings.TrimSpace(key) == "ready" {
			return deps.Client.Run(ctx, opts) // Respect explicit template readiness.
		}
	}

	f, err := os.CreateTemp(dir, opts.Template+"-opencode-*.md")
	if err != nil {
		return hc.Terminal{}, fmt.Errorf("prepare OpenCode template: %w", err)
	}
	defer os.Remove(f.Name())
	_, writeErr := f.WriteString("---\n" + front + "\nready: quiet\n---" + body)
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return hc.Terminal{}, fmt.Errorf("prepare OpenCode template: %w", err)
	}
	opts.Template = strings.TrimSuffix(filepath.Base(f.Name()), ".md")
	return deps.Client.Run(ctx, opts)
}

func finishManagedLaunch(ctx context.Context, term hc.Terminal, harness string, cfg *config.Config, taskBody, taskFull string, deps Deps) (string, bool) {
	// Core can report success in the run result without retaining it in get.
	if term.FirstMessage != nil && term.FirstMessage.Sent {
		return "auto", true
	}
	return settleAndDeliver(ctx, term.Address, harness, cfg, taskBody, taskFull, deps)
}
