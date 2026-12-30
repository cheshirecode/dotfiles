package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/cheshirecode/fleet/internal/config"
	"github.com/cheshirecode/fleet/internal/hc"
	"github.com/cheshirecode/fleet/internal/quota"
	"github.com/cheshirecode/fleet/internal/serve"
	"github.com/cheshirecode/fleet/internal/station"
)

// hcTerminalLister adapts *hc.Client (List(ctx, includeAll)) to the serve
// package's single-argument TerminalLister.
type hcTerminalLister struct{ client *hc.Client }

func (h hcTerminalLister) List(ctx context.Context) ([]hc.Terminal, error) {
	return h.client.List(ctx, false)
}

func printServeUsage(w io.Writer) {
	_, _ = fmt.Fprint(w, `usage: fleet serve [options]

  --addr 127.0.0.1:8787   Loopback bind address (IP literal required; refuses
                          non-loopback with exit 2)
  --port N                Port on 127.0.0.1 (0 = ephemeral; mutually exclusive
                          with --addr)
  --quota-interval 60s    Account quota probe cadence (station-first per D3)
  --json-startup          Print the startup URL as one JSON object instead of text

Serves the read-only live dashboard (ADR-0020 Phase 1) on loopback only and
prints the one-time authenticated URL. It never mutates fleet state.
`)
}

// cmdServe implements `fleet serve` (ADR-0020 Phase 1): loopback-only,
// read-only dashboard with a one-time authenticated startup URL (D1/D4).
func cmdServe(ctx context.Context, args []string, deps Deps) int {
	for _, arg := range args {
		if arg == "-h" || arg == "--help" || arg == "help" {
			printServeUsage(deps.Stdout)
			return 0
		}
	}

	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(deps.Stderr)
	addrFlag := fs.String("addr", serve.DefaultAddr, "loopback bind address host:port")
	portFlag := fs.String("port", "", "port on 127.0.0.1 (0 = ephemeral)")
	quotaFlag := fs.String("quota-interval", station.DefaultQuotaInterval.String(), "quota probe cadence")
	jsonStartup := fs.Bool("json-startup", false, "print startup URL as JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	addrSet, portSet := false, false
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "addr":
			addrSet = true
		case "port":
			portSet = true
		}
	})
	if addrSet && portSet {
		_, _ = fmt.Fprintln(deps.Stderr, "fleet serve: --addr and --port are mutually exclusive")
		return 2
	}

	addr := *addrFlag
	if portSet {
		port, err := strconv.Atoi(*portFlag)
		if err != nil || port < 0 || port > 65535 {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet serve: invalid --port %q\n", *portFlag)
			return 2
		}
		addr = "127.0.0.1:" + *portFlag
	}

	if _, _, err := serve.ValidateLoopbackAddr(addr); err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet serve: %v\n", err)
		return 2
	}

	quotaInterval, err := time.ParseDuration(*quotaFlag)
	if err != nil || quotaInterval <= 0 {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet serve: invalid --quota-interval %q\n", *quotaFlag)
		return 2
	}

	srvCtx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	srv, err := serve.NewServer(serve.ServerOptions{
		Addr:          addr,
		StateDir:      config.StateDir(deps.Getenv),
		SocketPath:    station.SocketPath(deps.Getenv),
		BuildID:       BuildID,
		QuotaInterval: quotaInterval,
		Getenv:        deps.Getenv,
		LookPath:      deps.LookPath,
		QuotaRunner:   quotaRunner(deps),
		HC:            hcTerminalLister{client: deps.Client},
		StartupWriter: deps.Stdout,
		StartupJSON:   *jsonStartup,
	})
	if err != nil {
		if serve.IsAddrInUse(err) {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet serve: %s is already in use (retry with --port 0 for an ephemeral port)\n", addr)
			return 1
		}
		_, _ = fmt.Fprintf(deps.Stderr, "fleet serve: %v\n", err)
		return 1
	}

	if err := srv.Serve(srvCtx); err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet serve: %v\n", err)
		return 1
	}
	return 0
}

func quotaRunner(deps Deps) quota.Runner {
	if deps.QuotaRunner != nil {
		return deps.QuotaRunner
	}
	return quota.DefaultRunner(deps.LookPath, deps.Getenv)
}
