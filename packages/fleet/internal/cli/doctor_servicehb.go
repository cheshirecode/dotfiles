package cli

import (
	"fmt"
	"io"
	"time"

	"github.com/cheshirecode/fleet/internal/servicehb"
)

const stationHeartbeatMaxAge = 2 * time.Minute

// doctorServiceHeartbeat surfaces station service heartbeat freshness
// (ADR-0018 §5) using servicehb.CheckHeartbeat with four explicit states:
//   - ok:      heartbeat is valid and within maxAge
//   - stale:   heartbeat is valid but older than maxAge (fails doctor)
//   - absent:  no heartbeat file exists yet (never reads as ok, does not fail)
//   - unknown: heartbeat file cannot be read or validated (fails doctor)
func doctorServiceHeartbeat(stateDir string, now time.Time, out io.Writer) (string, bool) {
	st := servicehb.CheckHeartbeat(stateDir, "station", stationHeartbeatMaxAge, now)
	switch st.State {
	case servicehb.StateOK:
		return fmt.Sprintf("; heartbeat: ok (station %s)", st.Age.Truncate(time.Second)), false
	case servicehb.StateStale:
		_, _ = fmt.Fprintf(out, "heartbeat: stale (station age %s > %s)\n", st.Age.Truncate(time.Second), stationHeartbeatMaxAge)
		return fmt.Sprintf("; heartbeat: stale (station %s)", st.Age.Truncate(time.Second)), true
	case servicehb.StateAbsent:
		return "; heartbeat: absent", false
	case servicehb.StateUnknown:
		detail := "unreadable"
		if st.Err != nil {
			detail = st.Err.Error()
		}
		_, _ = fmt.Fprintf(out, "heartbeat: unknown (station: %s)\n", detail)
		return "; heartbeat: unknown", true
	default:
		_, _ = fmt.Fprintf(out, "heartbeat: unknown (station: unhandled state %q)\n", st.State)
		return "; heartbeat: unknown", true
	}
}
