package station

import (
	"fmt"
	"strings"
)

// ChildCloseCandidate is one tick's snapshot of a child peer evaluated for
// ADR-0018 §6 mechanical auto-close.
type ChildCloseCandidate struct {
	Addr          string
	Name          string
	ParentLineage string
	State         string
	Status        string
	Reported      bool
	KeepHeld      bool
}

// AutoCloseDecision describes a finished, reported child eligible for
// ADR-0018 §6 mechanical auto-close.
type AutoCloseDecision struct {
	Addr          string
	Name          string
	ParentLineage string
	Reason        string
}

// AskEntry represents a pending coordinator ask targeting a terminal address
// (ADR-0018 §6).
type AskEntry struct {
	ID         string
	TargetAddr string
	SenderAddr string
}

// OrphanedAsk describes an ask entry whose target terminal is no longer live.
type OrphanedAsk struct {
	ID         string
	TargetAddr string
	SenderAddr string
	Reason     string
}

func isFinishedChildState(state string) bool {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "exited", "finished":
		return true
	default:
		return false
	}
}

// EligibleAutoClose returns finished, reported children that are safe for
// ADR-0018 §6 mechanical auto-close. It never selects live, unknown,
// empty-state, already-closed, keep-held, unreported, or empty-address peers,
// and emits at most one decision per child address.
func EligibleAutoClose(children []ChildCloseCandidate) []AutoCloseDecision {
	var decisions []AutoCloseDecision
	seen := make(map[string]bool, len(children))
	for _, c := range children {
		addr := strings.TrimSpace(c.Addr)
		if addr == "" || seen[addr] {
			continue
		}
		if c.KeepHeld || !c.Reported {
			continue
		}
		state := strings.ToLower(strings.TrimSpace(c.State))
		if !isFinishedChildState(state) {
			continue
		}
		seen[addr] = true
		decisions = append(decisions, AutoCloseDecision{
			Addr:          addr,
			Name:          strings.TrimSpace(c.Name),
			ParentLineage: strings.TrimSpace(c.ParentLineage),
			Reason:        fmt.Sprintf("child %s reported", state),
		})
	}
	return decisions
}

// FindOrphanedAsks returns ask entries whose TargetAddr is not live according
// to liveAddrs (ADR-0018 §6). Entries with an empty or whitespace-only
// TargetAddr are skipped rather than classified as orphaned.
func FindOrphanedAsks(asks []AskEntry, liveAddrs map[string]bool) []OrphanedAsk {
	var orphaned []OrphanedAsk
	for _, a := range asks {
		target := strings.TrimSpace(a.TargetAddr)
		if target == "" {
			continue
		}
		if liveAddrs[target] {
			continue
		}
		orphaned = append(orphaned, OrphanedAsk{
			ID:         strings.TrimSpace(a.ID),
			TargetAddr: target,
			SenderAddr: strings.TrimSpace(a.SenderAddr),
			Reason:     "target terminal not live",
		})
	}
	return orphaned
}
