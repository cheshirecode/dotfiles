package quota

import "testing"

func TestBillingContextNormalize(t *testing.T) {
	t.Parallel()

	in := BillingContext{
		Provider:    "  OpenRouter\t",
		Account:     " Acct-Primary ",
		BudgetPool:  "\nPROD-Pool ",
		PaymentPlan: " PAYG-Pro  ",
	}
	want := BillingContext{
		Provider:    "openrouter",
		Account:     "acct-primary",
		BudgetPool:  "prod-pool",
		PaymentPlan: "payg-pro",
	}

	got := in.Normalize()
	if got != want {
		t.Fatalf("Normalize() = %+v, want %+v", got, want)
	}
	if again := got.Normalize(); again != want {
		t.Fatalf("Normalize() not idempotent: %+v != %+v", again, want)
	}
}

func TestBillingContextIsCompleteAndIncompleteCacheKey(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		ctx  BillingContext
		want bool
	}{
		{
			name: "zero value",
			ctx:  BillingContext{},
			want: false,
		},
		{
			name: "missing provider",
			ctx:  BillingContext{Account: "a", BudgetPool: "p", PaymentPlan: "pro"},
			want: false,
		},
		{
			name: "missing account",
			ctx:  BillingContext{Provider: "openai", BudgetPool: "p", PaymentPlan: "pro"},
			want: false,
		},
		{
			name: "missing budget pool",
			ctx:  BillingContext{Provider: "openai", Account: "a", PaymentPlan: "pro"},
			want: false,
		},
		{
			name: "missing payment plan",
			ctx:  BillingContext{Provider: "openai", Account: "a", BudgetPool: "p"},
			want: false,
		},
		{
			name: "whitespace only field",
			ctx:  BillingContext{Provider: "openai", Account: "   \t", BudgetPool: "p", PaymentPlan: "pro"},
			want: false,
		},
		{
			name: "complete with surrounding whitespace",
			ctx:  BillingContext{Provider: " openai ", Account: " a ", BudgetPool: " p ", PaymentPlan: " pro "},
			want: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := tc.ctx.IsComplete(); got != tc.want {
				t.Fatalf("IsComplete() = %v, want %v", got, tc.want)
			}
			key, ok := tc.ctx.CacheKey()
			if ok != tc.want {
				t.Fatalf("CacheKey() ok = %v, want %v (key=%q)", ok, tc.want, key)
			}
			if !tc.want && key != "" {
				t.Fatalf("incomplete CacheKey() = %q, want empty string", key)
			}
			if tc.want && key == "" {
				t.Fatalf("complete CacheKey() returned empty string")
			}
		})
	}
}

func TestBillingContextCacheKeyDistinctAndDeterministic(t *testing.T) {
	t.Parallel()

	base := BillingContext{
		Provider:    "openrouter",
		Account:     "acct-a",
		BudgetPool:  "pool-1",
		PaymentPlan: "pro",
	}
	baseSameNormalized := BillingContext{
		Provider:    " OpenRouter ",
		Account:     "ACCT-A",
		BudgetPool:  " Pool-1",
		PaymentPlan: "PRO ",
	}

	baseKey, ok := base.CacheKey()
	if !ok {
		t.Fatalf("expected complete base context to return ok=true")
	}
	normKey, ok := baseSameNormalized.CacheKey()
	if !ok {
		t.Fatalf("expected normalized-equivalent context to return ok=true")
	}
	if baseKey != normKey {
		t.Fatalf("equivalent normalized contexts produced different keys: %q vs %q", baseKey, normKey)
	}

	distinct := []struct {
		name string
		ctx  BillingContext
	}{
		{
			name: "different provider",
			ctx:  BillingContext{Provider: "anthropic", Account: "acct-a", BudgetPool: "pool-1", PaymentPlan: "pro"},
		},
		{
			name: "different account",
			ctx:  BillingContext{Provider: "openrouter", Account: "acct-b", BudgetPool: "pool-1", PaymentPlan: "pro"},
		},
		{
			name: "different budget pool",
			ctx:  BillingContext{Provider: "openrouter", Account: "acct-a", BudgetPool: "pool-2", PaymentPlan: "pro"},
		},
		{
			name: "different payment plan",
			ctx:  BillingContext{Provider: "openrouter", Account: "acct-a", BudgetPool: "pool-1", PaymentPlan: "enterprise"},
		},
	}

	seen := map[string]string{baseKey: "base"}
	for _, tc := range distinct {
		key, ok := tc.ctx.CacheKey()
		if !ok {
			t.Fatalf("%s: expected ok=true", tc.name)
		}
		if prev, exists := seen[key]; exists {
			t.Fatalf("%s collided with %s on key %q", tc.name, prev, key)
		}
		seen[key] = tc.name
	}
}

func TestBillingContextCacheKeyDelimiterCollisionFree(t *testing.T) {
	t.Parallel()

	a := BillingContext{
		Provider:    "openrouter",
		Account:     "x&pool=y",
		BudgetPool:  "z",
		PaymentPlan: "pro",
	}
	b := BillingContext{
		Provider:    "openrouter",
		Account:     "x",
		BudgetPool:  "y&pool=z",
		PaymentPlan: "pro",
	}

	keyA, okA := a.CacheKey()
	keyB, okB := b.CacheKey()
	if !okA || !okB {
		t.Fatalf("expected both contexts to be complete: okA=%v okB=%v", okA, okB)
	}
	if keyA == keyB {
		t.Fatalf("delimiter collision between distinct contexts: both produced %q", keyA)
	}
}
