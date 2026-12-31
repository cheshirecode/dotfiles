package quota

// ShouldRetainExhausted encodes the ADR-0028 fallback retention policy (F7).
//
// When the current provider is not exhausted, it is retained. When the current
// provider is exhausted, it is still retained if the route is explicitly pinned
// or if no alternative has a qualifying budget snapshot (never blindly
// switching into an unprobed provider).
func ShouldRetainExhausted(currentExhausted, isPinned bool, altHasSnapshot bool) (retain bool, reason string) {
	if !currentExhausted {
		return true, "current_not_exhausted"
	}
	if isPinned {
		return true, "pinned_route"
	}
	if !altHasSnapshot {
		return true, "no_alt_snapshot"
	}
	return false, "alt_has_snapshot"
}

// CanAutoHandback encodes the ADR-0028 automatic handback policy (F10).
//
// Automatic handback is disabled whenever a backend exposes no observable
// recovery signal, even if recovered is reported true.
func CanAutoHandback(hasRecoverySignal bool, recovered bool) (allow bool, reason string) {
	if !hasRecoverySignal {
		return false, "no_recovery_signal"
	}
	if !recovered {
		return false, "not_recovered"
	}
	return true, "recovered"
}
