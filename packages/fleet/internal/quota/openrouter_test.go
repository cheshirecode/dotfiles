package quota

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestFetchOpenRouterBalance_AbsentKeySkipsHTTP(t *testing.T) {
	t.Parallel()

	var called atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	maxAge := 2 * time.Minute

	for _, key := range []string{"", "   \t\n"} {
		snap, state := FetchOpenRouterBalance(context.Background(), srv.URL, key, now, maxAge)
		if state != StateAbsent {
			t.Fatalf("state = %q, want %q", state, StateAbsent)
		}
		if snap.State != StateAbsent {
			t.Fatalf("snap.State = %q, want %q", snap.State, StateAbsent)
		}
		if snap.Kind != BudgetKindBalance {
			t.Errorf("snap.Kind = %q, want %q", snap.Kind, BudgetKindBalance)
		}
		if snap.Provider != "openrouter" {
			t.Errorf("snap.Provider = %q, want %q", snap.Provider, "openrouter")
		}
		if snap.Harness != "opencode" {
			t.Errorf("snap.Harness = %q, want %q", snap.Harness, "opencode")
		}
		if !snap.CheckedAt.Equal(now) {
			t.Errorf("snap.CheckedAt = %v, want %v", snap.CheckedAt, now)
		}
		if snap.MaxAge != maxAge {
			t.Errorf("snap.MaxAge = %v, want %v", snap.MaxAge, maxAge)
		}
		if snap.RemainingAmount != nil || snap.SpendCap != nil {
			t.Errorf("expected nil balance pointers for absent key, got remaining=%v cap=%v", snap.RemainingAmount, snap.SpendCap)
		}
	}

	if got := called.Load(); got != 0 {
		t.Fatalf("expected 0 HTTP calls for absent key, got %d", got)
	}
}

func TestFetchOpenRouterBalance_ValidJSON(t *testing.T) {
	t.Parallel()

	const testKey = "test-" + "placeholder-valid"
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		if r.Method != http.MethodGet {
			t.Errorf("method = %q, want GET", r.Method)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"total_credits":50.0,"total_usage":12.75}}`))
	}))
	defer srv.Close()

	now := time.Date(2026, 12, 31, 12, 30, 0, 0, time.UTC)
	maxAge := 5 * time.Minute

	snap, state := FetchOpenRouterBalance(context.Background(), srv.URL, testKey, now, maxAge)
	if state != StateOK || snap.State != StateOK {
		t.Fatalf("state=(%q,%q), want (%q,%q); detail=%q", state, snap.State, StateOK, StateOK, snap.Detail)
	}
	if gotAuth != "Bearer "+testKey {
		t.Errorf("Authorization header = %q, want %q", gotAuth, "Bearer "+testKey)
	}
	if snap.Kind != BudgetKindBalance {
		t.Errorf("Kind = %q, want %q", snap.Kind, BudgetKindBalance)
	}
	if snap.Currency != "USD" {
		t.Errorf("Currency = %q, want USD", snap.Currency)
	}
	if snap.Provider != "openrouter" {
		t.Errorf("Provider = %q, want openrouter", snap.Provider)
	}
	if snap.Harness != "opencode" {
		t.Errorf("Harness = %q, want opencode", snap.Harness)
	}
	if !snap.CheckedAt.Equal(now) {
		t.Errorf("CheckedAt = %v, want %v", snap.CheckedAt, now)
	}
	if snap.MaxAge != maxAge {
		t.Errorf("MaxAge = %v, want %v", snap.MaxAge, maxAge)
	}
	if snap.SpendCap == nil || math.Abs(*snap.SpendCap-50.0) > 1e-9 {
		t.Fatalf("SpendCap = %v, want 50.0", snap.SpendCap)
	}
	if snap.RemainingAmount == nil || math.Abs(*snap.RemainingAmount-37.25) > 1e-9 {
		t.Fatalf("RemainingAmount = %v, want 37.25", snap.RemainingAmount)
	}
}

func TestFetchOpenRouterBalance_HTTPErrorsRedactAPIKey(t *testing.T) {
	t.Parallel()

	const testKey = "test-" + "placeholder-error"

	cases := []struct {
		name   string
		status int
		body   string
	}{
		{
			name:   "401 unauthorized echoing key",
			status: http.StatusUnauthorized,
			body:   `{"error":{"message":"invalid key ` + testKey + `"}}`,
		},
		{
			name:   "500 internal error echoing key",
			status: http.StatusInternalServerError,
			body:   `upstream failure for bearer ` + testKey,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			now := time.Date(2026, 12, 31, 13, 0, 0, 0, time.UTC)
			snap, state := FetchOpenRouterBalance(context.Background(), srv.URL, testKey, now, time.Minute)
			if state != StateUnknown || snap.State != StateUnknown {
				t.Fatalf("state=(%q,%q), want %q", state, snap.State, StateUnknown)
			}
			if strings.Contains(snap.Detail, testKey) {
				t.Fatalf("apiKey leaked in snap.Detail: %q", snap.Detail)
			}
			raw, err := json.Marshal(snap)
			if err != nil {
				t.Fatalf("marshal snap: %v", err)
			}
			if strings.Contains(string(raw), testKey) {
				t.Fatalf("apiKey leaked in marshaled snapshot: %s", raw)
			}
			if snap.RemainingAmount != nil || snap.SpendCap != nil {
				t.Errorf("expected nil balance pointers on error, got remaining=%v cap=%v", snap.RemainingAmount, snap.SpendCap)
			}
		})
	}
}

func TestFetchOpenRouterBalance_MalformedJSON(t *testing.T) {
	t.Parallel()

	const testKey = "test-" + "placeholder-malformed"

	cases := []struct {
		name string
		body string
	}{
		{name: "invalid json", body: `{not valid json ` + testKey},
		{name: "missing data object", body: `{}`},
		{name: "missing total_credits", body: `{"data":{"total_usage":1.2}}`},
		{name: "missing total_usage", body: `{"data":{"total_credits":10.0}}`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			now := time.Date(2026, 12, 31, 13, 30, 0, 0, time.UTC)
			snap, state := FetchOpenRouterBalance(context.Background(), srv.URL, testKey, now, time.Minute)
			if state != StateUnknown || snap.State != StateUnknown {
				t.Fatalf("state=(%q,%q), want %q", state, snap.State, StateUnknown)
			}
			if strings.Contains(snap.Detail, testKey) {
				t.Fatalf("apiKey leaked in snap.Detail: %q", snap.Detail)
			}
			if snap.RemainingAmount != nil || snap.SpendCap != nil {
				t.Errorf("expected nil balance pointers on malformed payload, got remaining=%v cap=%v", snap.RemainingAmount, snap.SpendCap)
			}
		})
	}
}

func TestFetchOpenRouterBalance_ContextCancellation(t *testing.T) {
	t.Parallel()

	const testKey = "test-" + "placeholder-cancel"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	now := time.Date(2026, 12, 31, 14, 0, 0, 0, time.UTC)
	snap, state := FetchOpenRouterBalance(ctx, srv.URL, testKey, now, time.Minute)
	if state != StateUnknown || snap.State != StateUnknown {
		t.Fatalf("state=(%q,%q), want %q", state, snap.State, StateUnknown)
	}
	if strings.Contains(snap.Detail, testKey) {
		t.Fatalf("apiKey leaked in snap.Detail: %q", snap.Detail)
	}
}
