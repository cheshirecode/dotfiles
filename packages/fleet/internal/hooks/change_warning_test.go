package hooks

import "testing"

// Unit coverage for the pending-side timeout contract (ADR-0017 item 8): a
// spec that declares timeoutMS compares it against the installed entry. This
// surface did not exist before the fix, so it lives in its own file.
func TestInspectManagedHook_PendingTimeoutWarns(t *testing.T) {
	t.Parallel()
	spec := claudeSpec(t)
	spec.timeoutMS = 2000 // pending: this spec wants a 2s timeout
	arr := []any{map[string]any{
		"matcher": spec.matcher,
		"hooks": []any{map[string]any{
			"type":    "command",
			"command": spec.command,
		}},
	}}
	c := inspectManagedHook(arr, spec)
	if !c.timeout || c.matcher {
		t.Fatalf("change = %+v, want timeout-only", c)
	}
	if !c.changed() || c.warning("claude", spec) == "" {
		t.Fatalf("pending timeout change must warn, got %+v", c)
	}

	// The same pending timeout already installed is unchanged and silent.
	arr[0].(map[string]any)["hooks"].([]any)[0].(map[string]any)["timeout"] = 2000
	if c := inspectManagedHook(arr, spec); c.changed() {
		t.Fatalf("matching timeout flagged as change: %+v", c)
	}
}
