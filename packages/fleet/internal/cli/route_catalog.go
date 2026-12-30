package cli

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"strings"

	"github.com/cheshirecode/fleet/internal/router"
)

// refreshRouteCatalog loads or refreshes the per-harness model catalog cache
// (ADR-0025 §5) at $XDG_CACHE_HOME/herdr-fleet/catalog.<harness>.json.
// A fresh cache hit is a zero-write no-op unless bust is true.
func refreshRouteCatalog(ctx context.Context, harness string, bust bool, deps Deps) (router.ModelCatalog, string, bool, error) {
	opts := router.CacheOptions{
		Bust:   bust,
		Getenv: deps.Getenv,
	}
	cat, hit, err := router.LoadOrRefreshCatalog(ctx, harness, opts)
	if err != nil {
		return router.ModelCatalog{}, "", false, err
	}
	path := router.CatalogPath(router.DefaultCatalogDir(deps.Getenv), cat.Harness)
	return cat, path, hit, nil
}

// doctorRouterLocal probes the optional self-hosted loopback classifier at
// FLEET_ROUTER_LOCAL_URL via router.ProbeLocal (ADR-0025 §4) and returns a
// four-state summary fragment (ok / broken / absent / unknown) plus whether
// doctor must fail. It never prints a URL containing credentials.
func doctorRouterLocal(deps Deps, out io.Writer) (string, bool) {
	rawURL := ""
	if deps.Getenv != nil {
		rawURL = deps.Getenv("FLEET_ROUTER_LOCAL_URL")
	}
	res := router.ProbeLocal(rawURL)
	switch res.Status {
	case router.StatusOK:
		return "; router-local: ok", false
	case router.StatusAbsent:
		return "; router-local: absent", false
	case router.StatusBroken:
		_, _ = fmt.Fprintf(out, "router-local: broken (%s)\n", sanitizeProbeReason(res.Reason, rawURL))
		return "; router-local: broken", true
	default:
		_, _ = fmt.Fprintf(out, "router-local: unknown (unhandled state %q)\n", res.Status)
		return "; router-local: unknown", true
	}
}

// sanitizeProbeReason strips credentials from rawURL if the probe error echoed
// it, so doctor never prints userinfo/passwords from FLEET_ROUTER_LOCAL_URL.
func sanitizeProbeReason(reason, rawURL string) string {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed != "" {
		if u, err := url.Parse(trimmed); err == nil && u.User != nil {
			creds := u.User.String()
			if creds != "" {
				reason = strings.ReplaceAll(reason, creds+"@", "***@")
			}
			redacted := *u
			redacted.User = nil
			reason = strings.ReplaceAll(reason, trimmed, redacted.String())
		}
		if schemeIdx := strings.Index(reason, "://"); schemeIdx >= 0 {
			rest := reason[schemeIdx+3:]
			if atIdx := strings.Index(rest, "@"); atIdx >= 0 {
				slashIdx := strings.IndexAny(rest, "/? ")
				if slashIdx == -1 || atIdx < slashIdx {
					reason = reason[:schemeIdx+3] + "***@" + rest[atIdx+1:]
				}
			}
		}
	}
	return strings.TrimSpace(reason)
}
