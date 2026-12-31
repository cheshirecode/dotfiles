package main

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// Set by the installer. A development build can live beside bin/.
var defaultBin string

const usage = `Usage: worklog <command> [args...]

Read:
  status, context, search, related-search, slug, verify-refs, reconcile-pr

Save:
  checkpoint, checkpoint-batch, archive, autosave, autosave-flush

Setup and maintenance:
  bootstrap, init-new-data-repo, install-hooks, preamble, forge-prs,
  init-scan, export-setup, project, lint, audit, boundary-lint, sql,
  index, embed, stale, compact-kernels, kernels-roster, log-digest,
  log-compact, cache-purge, refactor, transcript-dump

Use worklog <command> --help where supported. Options and exit status come
from the corresponding helper. WORKLOG_BIN overrides the helper directory.
`

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		fmt.Print(usage)
		return 0
	}

	name := args[0]
	switch name {
	case "status", "context", "search", "related-search", "slug", "verify-refs", "reconcile-pr",
		"checkpoint", "checkpoint-batch", "archive", "autosave", "autosave-flush",
		"bootstrap", "init-new-data-repo", "install-hooks", "preamble", "forge-prs",
		"init-scan", "export-setup", "project", "lint", "audit", "boundary-lint", "sql",
		"index", "embed", "stale", "compact-kernels", "kernels-roster", "log-digest",
		"log-compact", "cache-purge", "refactor", "transcript-dump":
	default:
		fmt.Fprintf(os.Stderr, "worklog: unknown command %q. See worklog help.\n", name)
		return 2
	}

	bin := os.Getenv("WORKLOG_BIN")
	if bin == "" {
		bin = defaultBin
	}
	if bin == "" {
		exe, err := os.Executable()
		if err != nil {
			fmt.Fprintf(os.Stderr, "worklog: locate executable: %v\n", err)
			return 1
		}
		bin = filepath.Join(filepath.Dir(exe), "bin")
	}

	helper := filepath.Join(bin, name+".sh")
	err := syscall.Exec(helper, append([]string{helper}, args[1:]...), os.Environ())
	fmt.Fprintf(os.Stderr, "worklog: run %s: %v\n", helper, err)
	return 1
}
