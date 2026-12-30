package cli

import (
	"context"
	"strings"

	"github.com/cheshirecode/fleet/internal/hc"
)

// lineageCollidesWithLiveOrchestrator returns the address of the live
// fleet-orchestrator peer whose fleet.lineage equals lineageID, or "" if no
// live orchestrator carries that lineage. A non-orchestrator spawn that
// reuses an orchestrator's lineage key silently re-routes bridge writes and
// budget mails to the orchestrator's mailbox (incident 2026-12-24); this
// guard refuses the spawn at birth.
//
// The list is the caller's already-fetched live terminal snapshot (cmdNew
// reuses the liveTerms it fetched for the tab-count cap) so the guard issues
// no extra hc calls. A nil list means "no peers" and collides with nothing.
func lineageCollidesWithLiveOrchestrator(_ context.Context, terms []hc.Terminal, lineageID string) string {
	lineageID = strings.TrimSpace(lineageID)
	if lineageID == "" {
		return ""
	}
	for _, t := range terms {
		if t.Labels == nil {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(t.Labels["fleet.lane"]), "fleet-orchestrator") {
			continue
		}
		if strings.TrimSpace(t.Labels["fleet.lineage"]) == lineageID {
			return t.Address
		}
	}
	return ""
}

// orchestratorBridgeOwner returns the address of the live fleet-orchestrator
// peer whose fleet.lineage equals lineageID, or "" if no live orchestrator
// carries that lineage. Used by cmdBridgeWrite to refuse a non-self write to
// a live orchestrator's bridge note (the clobber half of incident
// 2026-12-24). A worker must not overwrite the orchestrator's bridge note;
// only the orchestrator itself may write its own note. When the live peer
// list is unverifiable, returns "" so the default write path runs (the
// defense-in-depth preflight still catches a clobber after the fact).
func orchestratorBridgeOwner(ctx context.Context, deps Deps, lineageID string) string {
	lineageID = strings.TrimSpace(lineageID)
	if lineageID == "" {
		return ""
	}
	if deps.Client == nil {
		return ""
	}
	terms, err := deps.Client.List(ctx, false)
	if err != nil {
		return ""
	}
	return lineageCollidesWithLiveOrchestrator(ctx, terms, lineageID)
}

// selfIsOrchestratorOwner reports whether the caller's own (lineage, address)
// is the owner of the orchestrator bridge for lineageID. The orchestrator
// itself may always write its own note; a worker (different lineage or
// address) may not.
func selfIsOrchestratorOwner(selfLineage, selfAddr, lineageID, ownerAddr string) bool {
	lineageID = strings.TrimSpace(lineageID)
	selfLineage = strings.TrimSpace(selfLineage)
	if lineageID == "" {
		return true // no orchestrator owns this lineage; default write path
	}
	if selfLineage != "" && selfLineage == lineageID {
		return true
	}
	if selfAddr != "" && ownerAddr != "" && selfAddr == ownerAddr {
		return true
	}
	return false
}
