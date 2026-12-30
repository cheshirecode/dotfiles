package quota

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
)

func fakeRunner(stdout string, code int, err error) Runner {
	return func(ctx context.Context) ([]byte, []byte, int, error) {
		return []byte(stdout), []byte("stderr"), code, err
	}
}

type tbucket struct {
	ID, Name, Window, Reset string
	Frac                    float64
}

type tgroup struct {
	Name    string
	Buckets []tbucket
}

// agyUsageJSON builds a payload with the given groups.
func agyUsageJSON(groups []tgroup) string {
	var b strings.Builder
	b.WriteString(`{"status":"SUCCESS","command":{"name":"usage","data":{"description":"d","groups":[`)
	for gi, g := range groups {
		if gi > 0 {
			b.WriteString(",")
		}
		b.WriteString(`{"name":"`)
		b.WriteString(g.Name)
		b.WriteString(`","description":"d","buckets":[`)
		for bi, bk := range g.Buckets {
			if bi > 0 {
				b.WriteString(",")
			}
			b.WriteString(`{"id":"`)
			b.WriteString(bk.ID)
			b.WriteString(`","name":"`)
			b.WriteString(bk.Name)
			b.WriteString(`","description":"d","window":"`)
			b.WriteString(bk.Window)
			b.WriteString(`","remaining_fraction":`)
			b.WriteString(itoaFrac(bk.Frac))
			b.WriteString(`,"reset_time":"`)
			b.WriteString(bk.Reset)
			b.WriteString(`"}`)
		}
		b.WriteString(`]}`)
	}
	b.WriteString(`]}}}`)
	return b.String()
}

func itoaFrac(f float64) string {
	if f == 0 {
		return "0"
	}
	if f == 1 {
		return "1"
	}
	s := strconv.FormatFloat(f, 'f', 4, 64)
	s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	if s == "" || s == "-" {
		return "0"
	}
	return s
}

func TestProbeGeminiQuota_OK(t *testing.T) {
	t.Parallel()
	payload := agyUsageJSON([]tgroup{
		{"Gemini Models", []tbucket{
			{"gemini-weekly", "Weekly", "weekly", "2026-12-30T09:16:04Z", 0.5769},
			{"gemini-5h", "5h", "5h", "2026-12-25T12:38:10Z", 0.5293},
		}},
		{"Claude and GPT models", []tbucket{
			{"3p-weekly", "Weekly", "weekly", "2027-01-01T06:08:53Z", 0.5},
			{"3p-5h", "5h", "5h", "2026-12-25T11:08:53Z", 0.0},
		}},
	})
	snap := ProbeGeminiQuota(context.Background(), nil, fakeRunner(payload, 0, nil))
	if snap.State != StateOK {
		t.Fatalf("state=%q want %q (detail=%q)", snap.State, StateOK, snap.Detail)
	}
	if len(snap.GeminiBuckets) != 2 {
		t.Fatalf("gemini buckets=%d want 2 (3p-* must be excluded): %+v", len(snap.GeminiBuckets), snap.GeminiBuckets)
	}
	if got := snap.GeminiMinFraction; got < 0.529 || got > 0.530 {
		t.Fatalf("gemini min fraction=%v want ~0.5293 (gemini-5h, NOT 0 from 3p-5h)", got)
	}
	if snap.Source != "agy-usage-json" {
		t.Fatalf("source=%q want agy-usage-json", snap.Source)
	}
}

func TestProbeGeminiQuota_Absent(t *testing.T) {
	t.Parallel()
	snap := ProbeGeminiQuota(context.Background(), nil, fakeRunner("", -1, errors.New("exec: \"agy\": executable file not found in $PATH")))
	if snap.State != StateAbsent {
		t.Fatalf("state=%q want %q", snap.State, StateAbsent)
	}
	if snap.Source != "absent" {
		t.Fatalf("source=%q want absent", snap.Source)
	}
}

func TestProbeGeminiQuota_BrokenExit(t *testing.T) {
	t.Parallel()
	snap := ProbeGeminiQuota(context.Background(), nil, fakeRunner("not json", 1, nil))
	if snap.State != StateBroken {
		t.Fatalf("state=%q want %q", snap.State, StateBroken)
	}
}

func TestProbeGeminiQuota_BrokenJSON(t *testing.T) {
	t.Parallel()
	snap := ProbeGeminiQuota(context.Background(), nil, fakeRunner("{not json", 0, nil))
	if snap.State != StateBroken {
		t.Fatalf("state=%q want %q (detail=%q)", snap.State, StateBroken, snap.Detail)
	}
}

func TestProbeGeminiQuota_UnknownNoGeminiBuckets(t *testing.T) {
	t.Parallel()
	payload := agyUsageJSON([]tgroup{
		{"Claude and GPT models", []tbucket{
			{"3p-weekly", "Weekly", "weekly", "2027-01-01T06:08:53Z", 0.5},
		}},
	})
	snap := ProbeGeminiQuota(context.Background(), nil, fakeRunner(payload, 0, nil))
	if snap.State != StateUnknown {
		t.Fatalf("state=%q want %q (detail=%q)", snap.State, StateUnknown, snap.Detail)
	}
	if snap.Source != "unknown" {
		t.Fatalf("source=%q want unknown", snap.Source)
	}
}

func TestProbeGeminiQuota_MinFractionAcrossGeminiOnly(t *testing.T) {
	t.Parallel()
	// gemini-weekly 0.05 (exhausted) but 3p-5h 0.0 — must take the Gemini 0.05,
	// NOT the 3p 0.0, so a Claude/GPT outage never trips a Gemini failover.
	payload := agyUsageJSON([]tgroup{
		{"Gemini Models", []tbucket{
			{"gemini-weekly", "Weekly", "weekly", "2026-12-30T09:16:04Z", 0.05},
		}},
		{"Claude and GPT models", []tbucket{
			{"3p-5h", "5h", "5h", "2026-12-25T11:08:53Z", 0.0},
		}},
	})
	snap := ProbeGeminiQuota(context.Background(), nil, fakeRunner(payload, 0, nil))
	if snap.State != StateOK {
		t.Fatalf("state=%q want ok", snap.State)
	}
	if snap.GeminiMinFraction != 0.05 {
		t.Fatalf("min=%v want 0.05 (gemini-weekly), NOT 0.0 (3p-5h)", snap.GeminiMinFraction)
	}
}

func TestIsGeminiBucket(t *testing.T) {
	t.Parallel()
	cases := []struct {
		group, id string
		want      bool
	}{
		{"Gemini Models", "gemini-weekly", true},
		{"gemini models", "anything", true},
		{"Other", "gemini-5h", true},
		{"Claude and GPT", "3p-5h", false},
		{"Claude and GPT", "3p-weekly", false},
		{"", "gemini-anything", true},
		{"", "not-gemini", false},
	}
	for _, c := range cases {
		if got := isGeminiBucket(c.group, c.id); got != c.want {
			t.Errorf("isGeminiBucket(%q,%q)=%v want %v", c.group, c.id, got, c.want)
		}
	}
}
