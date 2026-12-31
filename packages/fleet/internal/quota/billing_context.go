package quota

import (
	"fmt"
	"net/url"
	"strings"
)

// BillingContext identifies the active billing scope for a provider budget
// snapshot. Per ADR-0028 (cce5bfb), a (harness, model) pair alone cannot
// identify the active account, budget pool, or payment plan.
type BillingContext struct {
	Provider    string `json:"provider,omitempty"`
	Account     string `json:"account,omitempty"`
	BudgetPool  string `json:"budget_pool,omitempty"`
	PaymentPlan string `json:"payment_plan,omitempty"`
}

// Normalize returns a copy of c with all fields trimmed and lowercased.
func (c BillingContext) Normalize() BillingContext {
	return BillingContext{
		Provider:    strings.ToLower(strings.TrimSpace(c.Provider)),
		Account:     strings.ToLower(strings.TrimSpace(c.Account)),
		BudgetPool:  strings.ToLower(strings.TrimSpace(c.BudgetPool)),
		PaymentPlan: strings.ToLower(strings.TrimSpace(c.PaymentPlan)),
	}
}

// IsComplete reports whether all billing context dimensions (provider,
// account, budget pool, and payment plan) are present after normalization.
func (c BillingContext) IsComplete() bool {
	n := c.Normalize()
	return n.Provider != "" &&
		n.Account != "" &&
		n.BudgetPool != "" &&
		n.PaymentPlan != ""
}

// CacheKey returns a deterministic, collision-free billing cache key and true
// when c is complete. Incomplete or absent contexts return ("", false) so
// callers never silently merge unknown accounts, pools, or plans into one
// shared bucket.
func (c BillingContext) CacheKey() (string, bool) {
	n := c.Normalize()
	if !n.IsComplete() {
		return "", false
	}
	return fmt.Sprintf(
		"billing:v1:provider=%s&account=%s&pool=%s&plan=%s",
		url.QueryEscape(n.Provider),
		url.QueryEscape(n.Account),
		url.QueryEscape(n.BudgetPool),
		url.QueryEscape(n.PaymentPlan),
	), true
}
