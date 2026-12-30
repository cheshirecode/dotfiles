package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/cheshirecode/fleet/internal/config"
	"github.com/cheshirecode/fleet/internal/merge"
)

type mergeEnqueueOptions struct {
	target  string
	base    string
	cardID  string
	jsonOut bool
	commit  bool
	message string
}

func parseMergeEnqueueArgs(args []string) (mergeEnqueueOptions, error) {
	opts := mergeEnqueueOptions{
		base: merge.DefaultBase,
	}
	var pos []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--base":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				return opts, err
			}
			opts.base, i = v, next
		case strings.HasPrefix(arg, "--base="):
			opts.base = strings.TrimPrefix(arg, "--base=")
		case arg == "--card":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				return opts, err
			}
			opts.cardID, i = v, next
		case strings.HasPrefix(arg, "--card="):
			opts.cardID = strings.TrimPrefix(arg, "--card=")
		case arg == "--message" || arg == "-m":
			v, next, err := needValue(args, i, arg)
			if err != nil {
				return opts, err
			}
			opts.message, i = v, next
		case strings.HasPrefix(arg, "--message="):
			opts.message = strings.TrimPrefix(arg, "--message=")
		case arg == "--commit":
			opts.commit = true
		case arg == "--json":
			opts.jsonOut = true
		case strings.HasPrefix(arg, "-"):
			return opts, fmt.Errorf("unknown option %s", arg)
		default:
			pos = append(pos, arg)
		}
	}
	if len(pos) != 1 {
		return opts, fmt.Errorf("expected <branch-or-worktree>")
	}
	opts.target = pos[0]
	if opts.message != "" && !opts.commit {
		return opts, fmt.Errorf("--message requires --commit")
	}
	return opts, nil
}

// runMergeEnqueueWithAutoland implements `fleet merge enqueue` with optional
// `--commit` and `--message MSG` support (Option B autoland). It is kept in
// this standalone file so wiring it into cmdMergeEnqueue in cli.go is a 1-line
// delegation without creating merge conflicts with concurrent cli.go edits.
func runMergeEnqueueWithAutoland(ctx context.Context, args []string, deps Deps) int {
	opts, err := parseMergeEnqueueArgs(args)
	if err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: merge enqueue: %v\n", err)
		return 2
	}
	stateDir := config.StateDir(deps.Getenv)

	if opts.commit {
		res, err := merge.CommitAndEnqueue(ctx, stateDir, opts.target, opts.base, opts.message, merge.CommitOptions{CardID: opts.cardID})
		if err != nil {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: merge enqueue: %v\n", err)
			return 1
		}
		if opts.jsonOut {
			_ = json.NewEncoder(deps.Stdout).Encode(res)
			return 0
		}
		_, _ = fmt.Fprintf(deps.Stdout, "autoland %s branch=%s sha=%s files=%d; enqueued %s base=%s\n",
			res.Commit.State, res.Commit.Branch, res.Commit.CommitSHA, res.Commit.FilesChanged, res.Item.ID, res.Item.Base)
		return 0
	}

	repoDir, err := deps.Getwd()
	if err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: merge enqueue: getwd: %v\n", err)
		return 1
	}
	item, err := merge.EnqueueWithCard(ctx, repoDir, stateDir, opts.target, opts.base, opts.cardID)
	if err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: merge enqueue: %v\n", err)
		return 1
	}
	if opts.jsonOut {
		_ = json.NewEncoder(deps.Stdout).Encode(item)
		return 0
	}
	_, _ = fmt.Fprintf(deps.Stdout, "enqueued %s branch=%s base=%s files=%d\n", item.ID, item.Branch, item.Base, len(item.Files))
	return 0
}
