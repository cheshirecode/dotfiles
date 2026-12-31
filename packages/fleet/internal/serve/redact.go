package serve

import (
	"regexp"
	"strings"

	"github.com/cheshirecode/fleet/internal/hooks"
)

const (
	redactedToken        = "[REDACTED:TOKEN]"
	redactedPEMKey       = "[REDACTED:PEM_KEY]"
	redactedSessionToken = "[REDACTED:SESSION_TOKEN]"
)

var (
	pemBlockRe = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----`)
	bearerRe   = regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9._~+/=-]{8,}`)
	staticRe   = []*regexp.Regexp{
		regexp.MustCompile(`\b(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9_]{12,}\b`),
		regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{16,}\b`),
		regexp.MustCompile(`\bsk-(?:ant-|proj-)?[A-Za-z0-9_-]{16,}\b`),
		regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{20,}\b`),
		regexp.MustCompile(`\bxox[baprs]-[0-9A-Za-z-]{10,}\b`),
	}
)

// RedactText scrubs env-loaded secrets (via hooks.RedactSecrets), static
// credential token shapes, PEM private key blocks, and the dashboard's own
// session token from text.
func RedactText(text, sessionToken string) string {
	if text == "" {
		return ""
	}
	out := hooks.RedactSecrets(text)
	if len(sessionToken) >= 8 {
		out = strings.ReplaceAll(out, sessionToken, redactedSessionToken)
	}
	out = pemBlockRe.ReplaceAllString(out, redactedPEMKey)
	out = bearerRe.ReplaceAllString(out, "Bearer "+redactedToken)
	for _, re := range staticRe {
		out = re.ReplaceAllString(out, redactedToken)
	}
	return out
}

// RedactSnapshot scrubs all free-text string fields in snap in place.
func RedactSnapshot(snap *DashboardSnapshot, sessionToken string) {
	if snap == nil {
		return
	}
	r := func(s string) string { return RedactText(s, sessionToken) }

	snap.BuildID = r(snap.BuildID)
	snap.EventSource.Detail = r(snap.EventSource.Detail)
	snap.Station.Socket = r(snap.Station.Socket)
	snap.Station.BuildID = r(snap.Station.BuildID)
	snap.Station.Detail = r(snap.Station.Detail)
	snap.StationHeartbeat.Detail = r(snap.StationHeartbeat.Detail)
	snap.Pending.Reason = r(snap.Pending.Reason)
	for i := range snap.Pending.Errors {
		snap.Pending.Errors[i] = r(snap.Pending.Errors[i])
	}
	snap.Quota.Source = r(snap.Quota.Source)
	snap.Quota.Detail = r(snap.Quota.Detail)
	for i := range snap.Quota.Buckets {
		snap.Quota.Buckets[i].ID = r(snap.Quota.Buckets[i].ID)
		snap.Quota.Buckets[i].Name = r(snap.Quota.Buckets[i].Name)
		snap.Quota.Buckets[i].Window = r(snap.Quota.Buckets[i].Window)
		snap.Quota.Buckets[i].ResetTime = r(snap.Quota.Buckets[i].ResetTime)
	}

	for i := range snap.Sessions {
		s := &snap.Sessions[i]
		s.Name = r(s.Name)
		s.Lineage = r(s.Lineage)
		s.ParentLineage = r(s.ParentLineage)
		s.Lane = r(s.Lane)
		s.Harness = r(s.Harness)
		s.Scope = r(s.Scope)
		s.Space = r(s.Space)
		s.Status = r(s.Status)
		s.Telemetry.Source = r(s.Telemetry.Source)
		s.Telemetry.Reason = r(s.Telemetry.Reason)
		s.Telemetry.Detail = r(s.Telemetry.Detail)
		s.Keeper.HoldDetail = r(s.Keeper.HoldDetail)
		s.Keeper.BusyReason = r(s.Keeper.BusyReason)
		s.Keeper.LastError = r(s.Keeper.LastError)
		for j := range s.Keeper.StopReasons {
			s.Keeper.StopReasons[j] = r(s.Keeper.StopReasons[j])
		}
	}

	snap.KeeperSummary.Detail = r(snap.KeeperSummary.Detail)
	for i := range snap.KeeperSummary.StormStoppedLineages {
		snap.KeeperSummary.StormStoppedLineages[i] = r(snap.KeeperSummary.StormStoppedLineages[i])
	}
	for i := range snap.KeeperSummary.ActiveStops {
		snap.KeeperSummary.ActiveStops[i].Lineage = r(snap.KeeperSummary.ActiveStops[i].Lineage)
		snap.KeeperSummary.ActiveStops[i].Reason = r(snap.KeeperSummary.ActiveStops[i].Reason)
		snap.KeeperSummary.ActiveStops[i].Detail = r(snap.KeeperSummary.ActiveStops[i].Detail)
	}

	snap.Board.Detail = r(snap.Board.Detail)
	for i := range snap.Board.Cards {
		c := &snap.Board.Cards[i]
		c.Title = r(c.Title)
		c.OwnerLineage = r(c.OwnerLineage)
		c.ADRRef = r(c.ADRRef)
		c.WorklogSlug = r(c.WorklogSlug)
		for j := range c.Blockers {
			c.Blockers[j] = r(c.Blockers[j])
		}
	}
}
