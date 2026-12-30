package cli

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/cheshirecode/fleet/internal/quota"
)

// doctorQuota probes account-level Gemini quota via internal/quota and
// reports a `quota:` row with the four-state verdict and the min
// remaining_fraction across the Gemini buckets. This is the standing guard
// that the failover probe (the station CheckQuota loop) is not silently
// broken: doctor reads the same ProbeGeminiQuota the station consumes
// (diagnostic-from-wrong-vantage: same probe, consumer's vantage).
//
// Absent (no agy on PATH) never reads as ok and never fails doctor by itself
// -- a machine without agy has no Gemini quota to drain. Broken and unknown
// both fail doctor so a silently-broken probe surfaces. The runner is
// deps.QuotaRunner when injected (tests), else the real agy runner resolved
// via deps.LookPath so a mocked PATH sees agy absent.
func doctorQuota(ctx context.Context, deps Deps, out io.Writer) (string, bool) {
	runner := deps.QuotaRunner
	if runner == nil {
		runner = quota.DefaultRunner(deps.LookPath, deps.Getenv)
	}
	snap := quota.ProbeGeminiQuota(ctx, deps.Getenv, runner)
	switch snap.State {
	case quota.StateOK:
		return fmt.Sprintf("; quota: ok (gemini min %d%%)", int(snap.GeminiMinFraction*100)), false
	case quota.StateAbsent:
		return "; quota: absent", false
	case quota.StateUnknown:
		_, _ = fmt.Fprintf(out, "quota: unknown (%s)\n", snap.Detail)
		return "; quota: unknown", true
	case quota.StateBroken:
		_, _ = fmt.Fprintf(out, "quota: broken (%s)\n", strings.TrimSpace(snap.Detail))
		return "; quota: broken", true
	default:
		_, _ = fmt.Fprintf(out, "quota: unknown (unhandled state %q)\n", snap.State)
		return "; quota: unknown", true
	}
}