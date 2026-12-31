package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/cheshirecode/fleet/internal/lineage"
)

const (
	usageWork     = "usage: fleet work move <addr|name> --to <parent-lineage> [--dry-run] [--json]"
	usageWorkMove = "usage: fleet work move <addr|name> --to <parent-lineage> [--dry-run] [--json]"
)

type workMoveOptions struct {
	target  string
	to      string
	dryRun  bool
	jsonOut bool
}

type workMoveRecord struct {
	DryRun    bool   `json:"dry_run,omitempty"`
	Address   string `json:"address"`
	Name      string `json:"name,omitempty"`
	Lineage   string `json:"lineage,omitempty"`
	OldParent string `json:"old_parent,omitempty"`
	NewParent string `json:"new_parent"`
	Scope     string `json:"scope,omitempty"`
	Status    string `json:"status"`
}

func parseWorkMoveArgs(args []string) (workMoveOptions, error) {
	var opts workMoveOptions
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--dry-run":
			opts.dryRun = true
		case arg == "--json":
			opts.jsonOut = true
		case arg == "--to":
			val, next, err := needValue(args, i, "--to")
			if err != nil {
				return workMoveOptions{}, err
			}
			opts.to = strings.TrimSpace(val)
			i = next
		case strings.HasPrefix(arg, "--to="):
			opts.to = strings.TrimSpace(strings.TrimPrefix(arg, "--to="))
		case strings.HasPrefix(arg, "-"):
			return workMoveOptions{}, fmt.Errorf("unknown flag %q", arg)
		default:
			if opts.target != "" {
				return workMoveOptions{}, fmt.Errorf("unexpected extra argument %q", arg)
			}
			opts.target = strings.TrimSpace(arg)
		}
	}
	if opts.target == "" {
		return workMoveOptions{}, errors.New("target <addr|name> argument required")
	}
	if opts.to == "" {
		return workMoveOptions{}, errors.New("--to <parent-lineage> is required")
	}
	return opts, nil
}

func cmdWork(ctx context.Context, args []string, deps Deps) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		return printSubHelp(deps.Stdout, usageWork)
	}
	switch args[0] {
	case "move":
		return cmdWorkMove(ctx, args[1:], deps)
	default:
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: work: unknown subcommand %q (%s)\n", args[0], usageWork)
		return 2
	}
}

// cmdWorkMove transfers a live, childless fleet worker to another parent
// lineage by updating its fleet.parent_lineage label (ADR-0018 §7).
func cmdWorkMove(ctx context.Context, args []string, deps Deps) int {
	if hasHelpFlag(args) {
		return printSubHelp(deps.Stdout, usageWorkMove)
	}
	opts, err := parseWorkMoveArgs(args)
	if err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: work move: %v\n", err)
		return 2
	}
	toLineage, err := lineage.SanitizeID(opts.to)
	if err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: work move: invalid --to lineage: %v\n", err)
		return 2
	}

	detail, _, err := deps.Client.Get(ctx, opts.target)
	if err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: work move: cannot get %s: %v\n", opts.target, err)
		return 1
	}
	targetAddr := strings.TrimSpace(detail.Address)
	if targetAddr == "" {
		targetAddr = opts.target
	}

	if detail.Labels["fleet"] != "1" {
		_, _ = fmt.Fprintf(
			deps.Stderr,
			"work move: refused: %s (%s) is not a fleet worker (missing fleet=1 label)\n",
			dashOr(detail.Name),
			targetAddr,
		)
		return 3
	}
	if detail.State != "" && !strings.EqualFold(strings.TrimSpace(detail.State), "live") {
		_, _ = fmt.Fprintf(
			deps.Stderr,
			"work move: refused: %s (%s) is not live (state=%s)\n",
			dashOr(detail.Name),
			targetAddr,
			detail.State,
		)
		return 3
	}

	targetLineage := strings.TrimSpace(detail.Labels["fleet.lineage"])
	if targetLineage != "" && toLineage == targetLineage {
		_, _ = fmt.Fprintf(
			deps.Stderr,
			"work move: refused: cannot move %s (%s) under its own lineage %s\n",
			dashOr(detail.Name),
			targetAddr,
			targetLineage,
		)
		return 3
	}

	liveTerms, err := deps.Client.List(ctx, false)
	if err != nil {
		_, _ = fmt.Fprintf(
			deps.Stderr,
			"work move: refused: cannot list live terminals to verify children of %s: %v\n",
			targetAddr,
			err,
		)
		return 1
	}
	if children := liveChildrenOf(ctx, liveTerms, targetAddr, targetLineage, deps); len(children) > 0 {
		_, _ = fmt.Fprintf(
			deps.Stderr,
			"work move: refused: %s (%s) has live child(ren): %s (move or close children first)\n",
			dashOr(detail.Name),
			targetAddr,
			formatTermList(children),
		)
		return 3
	}

	oldParent := strings.TrimSpace(detail.Labels["fleet.parent_lineage"])
	rec := workMoveRecord{
		DryRun:    opts.dryRun,
		Address:   targetAddr,
		Name:      detail.Name,
		Lineage:   targetLineage,
		OldParent: oldParent,
		NewParent: toLineage,
		Scope:     strings.TrimSpace(detail.Labels["fleet.scope"]),
		Status:    "moved",
	}

	if opts.dryRun {
		rec.Status = "dry_run"
		if opts.jsonOut {
			_ = json.NewEncoder(deps.Stdout).Encode(rec)
			return 0
		}
		_, _ = fmt.Fprintf(
			deps.Stdout,
			"[dry-run] would move %s (%s) lineage=%s parent %s -> %s\n",
			dashOr(detail.Name),
			targetAddr,
			dashOr(targetLineage),
			dashOr(oldParent),
			toLineage,
		)
		return 0
	}

	if err := deps.Client.Label(ctx, targetAddr, "fleet.parent_lineage="+toLineage); err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: work move: %v\n", err)
		return 1
	}

	if opts.jsonOut {
		_ = json.NewEncoder(deps.Stdout).Encode(rec)
		return 0
	}
	_, _ = fmt.Fprintf(
		deps.Stdout,
		"moved %s (%s) lineage=%s parent %s -> %s\n",
		dashOr(detail.Name),
		targetAddr,
		dashOr(targetLineage),
		dashOr(oldParent),
		toLineage,
	)
	return 0
}
