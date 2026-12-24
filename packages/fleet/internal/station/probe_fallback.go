//go:build !linux

// Non-Linux fallback probe: no /proc view, so active work cannot be verified
// and every Probe reports NoProcessView with ErrNoProcessView.
package station

// ProcWorkProbe is the safe non-Linux fallback: it never reports work and
// always surfaces ErrNoProcessView so callers know verification is impossible.
type ProcWorkProbe struct{}

// NewProcWorkProbe returns the platform probe. On non-Linux platforms the
// returned probe reports NoProcessView for every PID.
func NewProcWorkProbe() *ProcWorkProbe {
	return &ProcWorkProbe{}
}

// Probe always returns NoProcessView with ErrNoProcessView on non-Linux.
func (p *ProcWorkProbe) Probe(pid int) (WorkProbeResult, error) {
	return NoProcessView, ErrNoProcessView
}
