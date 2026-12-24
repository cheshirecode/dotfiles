package brief

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadAndFormat(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "brief.md")
	content := "# Goal\r\nShip the parser\r\n\r\n## Done when\r\nAll tests pass\r\n\r\n## Report to\r\nparent t0\r\n\r\n## Limits\r\nNo commits\r\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write brief: %v", err)
	}

	b, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}
	if b.Sections["Goal"] != "Ship the parser" {
		t.Errorf("Goal = %q", b.Sections["Goal"])
	}
	if b.Sections["Done when"] != "All tests pass" {
		t.Errorf("Done when = %q", b.Sections["Done when"])
	}
	if b.Sections["Report to"] != "parent t0" {
		t.Errorf("Report to = %q", b.Sections["Report to"])
	}
	if b.Sections["Limits"] != "No commits" {
		t.Errorf("Limits = %q", b.Sections["Limits"])
	}
	if strings.Contains(b.Raw, "\r") {
		t.Errorf("raw brief kept CR characters")
	}

	formatted := b.Format("extra note")
	if !strings.HasSuffix(formatted, "\n\nextra note") {
		t.Errorf("Format() = %q", formatted)
	}
}

func TestLoad_RejectsEmptyAndMissing(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty.md")
	if err := os.WriteFile(empty, []byte("  \r\n\t "), 0o600); err != nil {
		t.Fatalf("write empty: %v", err)
	}
	if _, err := Load(empty); err == nil {
		t.Fatal("expected error for empty brief")
	}
	if _, err := Load(filepath.Join(dir, "missing.md")); err == nil {
		t.Fatal("expected error for missing brief")
	}
}

func TestLoad_SizeCap(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	exact := filepath.Join(dir, "exact.md")
	if err := os.WriteFile(exact, []byte(strings.Repeat("a", MaxBriefBytes)), 0o600); err != nil {
		t.Fatalf("write exact brief: %v", err)
	}
	if _, err := Load(exact); err != nil {
		t.Fatalf("Load(exact %d bytes) unexpected error: %v", MaxBriefBytes, err)
	}

	over := filepath.Join(dir, "over.md")
	if err := os.WriteFile(over, []byte(strings.Repeat("a", MaxBriefBytes+1)), 0o600); err != nil {
		t.Fatalf("write oversize brief: %v", err)
	}
	_, err := Load(over)
	if !errors.Is(err, ErrBadBrief) {
		t.Fatalf("Load(over %d bytes) err = %v, want ErrBadBrief", MaxBriefBytes+1, err)
	}
}

func TestFromWorklogJSON(t *testing.T) {
	t.Parallel()
	payload := `{
		"slug": "fleet-phase2",
		"summary": "Add await and tree commands",
		"next_action": "Implement telemetry probe",
		"open_items": ["Add unit tests", "Verify live oc+agy"],
		"constraints": ["Never commit from worker"]
	}`
	b, err := FromWorklogJSON([]byte(payload))
	if err != nil {
		t.Fatalf("FromWorklogJSON() error: %v", err)
	}
	if !strings.Contains(b.Sections["Goal"], "fleet-phase2") {
		t.Errorf("Goal missing slug: %q", b.Sections["Goal"])
	}
	if !strings.Contains(b.Sections["Done when"], "Add unit tests") {
		t.Errorf("Done when missing open item: %q", b.Sections["Done when"])
	}
	if !strings.Contains(b.Sections["Limits"], "Never commit from worker") {
		t.Errorf("Limits missing constraint: %q", b.Sections["Limits"])
	}
	if _, err := FromWorklogJSON([]byte(`{}`)); err == nil {
		t.Fatal("expected error for empty worklog context payload")
	}
}
