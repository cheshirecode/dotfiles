package station

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestImplicitStationUsesStateRoot(t *testing.T) {
	runtimeFile := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(runtimeFile, nil, 0600); err != nil {
		t.Fatal(err)
	}
	path := func(state, runtime string) string {
		env := map[string]string{"XDG_STATE_HOME": state, "XDG_RUNTIME_DIR": runtime}
		return SocketPath(func(k string) string { return env[k] })
	}
	a := path("/state/a", "")
	b := path("/state/b", "/tmp/"+strings.Repeat("x", 100))
	if a == b {
		t.Fatalf("implicit stations for separate state roots alias at %s", a)
	}
	for _, runtime := range []string{"/tmp/" + strings.Repeat("x", 100), runtimeFile} {
		if got := path("/state/a", runtime); got != a {
			t.Errorf("unusable runtime %q: socket = %q, want state fallback %q", runtime, got, a)
		}
	}
	if len(a) >= MaxSocketPathLen || len(b) >= MaxSocketPathLen {
		t.Fatalf("fallback socket exceeds limit: %s or %s", a, b)
	}
	if got := path("/state/b", "/tmp/explicit"); got != "/tmp/explicit/herdr-fleet/station.sock" {
		t.Errorf("explicit runtime socket = %s", got)
	}
}
