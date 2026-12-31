package quota

import (
	"regexp"
	"strings"
)

// ProviderErrorKind classifies a provider or harness runtime error string into
// a fixed, safe enum value. It never retains or echoes text from the input so
// callers can log or record classifications without leaking secret tokens.
type ProviderErrorKind string

const (
	// ProviderErrorNone indicates empty input or normal non-error output.
	ProviderErrorNone ProviderErrorKind = ""

	// ProviderErrorRateLimit covers transient throttling, HTTP 429, and
	// rate-limit errors.
	ProviderErrorRateLimit ProviderErrorKind = "rate_limit"

	// ProviderErrorAuth covers HTTP 401 and invalid API key / credential
	// authentication failures.
	ProviderErrorAuth ProviderErrorKind = "auth"

	// ProviderErrorInsufficientQuota covers exhausted credits, billing caps,
	// insufficient balance, and quota-exceeded errors.
	ProviderErrorInsufficientQuota ProviderErrorKind = "insufficient_quota"

	// ProviderErrorSubscriptionLimit covers subscription or plan-tier usage
	// limits (e.g. Gemini CLI subscription limits).
	ProviderErrorSubscriptionLimit ProviderErrorKind = "subscription_limit"

	// ProviderErrorUnknown covers unrecognized provider/request error output
	// that did not match a more specific error class.
	ProviderErrorUnknown ProviderErrorKind = "unknown"
)

// String returns a safe, fixed label for k.
func (k ProviderErrorKind) String() string {
	switch k {
	case ProviderErrorNone:
		return "none"
	case ProviderErrorRateLimit,
		ProviderErrorAuth,
		ProviderErrorInsufficientQuota,
		ProviderErrorSubscriptionLimit,
		ProviderErrorUnknown:
		return string(k)
	default:
		return string(ProviderErrorUnknown)
	}
}

// ShouldTriggerFailover reports whether k represents a transient throttling or
// fatal auth/budget/subscription error that warrants provider failover.
// Normal output (ProviderErrorNone) and unclassified errors
// (ProviderErrorUnknown) return false to avoid unnecessary cutover churn.
func (k ProviderErrorKind) ShouldTriggerFailover() bool {
	switch k {
	case ProviderErrorRateLimit,
		ProviderErrorAuth,
		ProviderErrorInsufficientQuota,
		ProviderErrorSubscriptionLimit:
		return true
	default:
		return false
	}
}

// Compiled case-insensitive patterns ordered from most-specific to least.
// Bare HTTP status digits (401, 402, 429, 5xx) require status/error context
// so normal code output (line numbers, ports, return values) does not false-positive.
var (
	reSubscriptionLimit = regexp.MustCompile(`(?i)` + strings.Join([]string{
		`\bsubscription[_ -]limit\b`,
		`\bsubscription\s+quota\b`,
		`\bplan[_ -]limit\b`,
		`\btier[_ -]limit\b`,
		`\busage\s+limit\s+reached\b`,
		`\bdaily\s+limit\s+reached\b`,
		`\bmonthly\s+limit\s+reached\b`,
		`\bquota\s+limit\s+for\s+your\s+subscription\b`,
	}, "|"))

	reInsufficientQuota = regexp.MustCompile(`(?i)` + strings.Join([]string{
		`\binsufficient[_ -]quota\b`,
		`\bcredit(?:s)?[_ -]exhausted\b`,
		`\bout\s+of\s+credits\b`,
		`\bexceeded\s+your\s+(?:current\s+)?quota\b`,
		`\bquota[_ -]exceeded\b`,
		`\bbilling[_ -]hard[_ -]limit(?:[_ -]reached)?\b`,
		`\binsufficient\s+(?:balance|funds)\b`,
		`\b(?:http|status(?:\s+code)?|code|error)["']?\s*[:=]?\s*402\b`,
		`\b402\s+payment\s+required\b`,
		`\bpayment\s+required\b`,
	}, "|"))

	reAuthError = regexp.MustCompile(`(?i)` + strings.Join([]string{
		`\binvalid[_ -]api[_ -]key\b`,
		`\bapi[_ -]key[_ -]invalid\b`,
		`\bapi\s+key\s+not\s+valid\b`,
		`\bincorrect\s+api\s+key\b`,
		`\binvalid\s+x-api-key\b`,
		`\bauthentication[_ -](?:error|failed)\b`,
		`\bauth[_ -]error\b`,
		`\b(?:http|status(?:\s+code)?|code|error)["']?\s*[:=]?\s*401\b`,
		`\b401\s+unauthorized\b`,
		`\b(?:error|status|unauthorized)\s*[:=]\s*unauthorized\b`,
	}, "|"))

	reRateLimit = regexp.MustCompile(`(?i)` + strings.Join([]string{
		`\brate[_ -]limit(?:[_ -](?:exceeded|reached|error)|ed)?\b`,
		`\btoo\s+many\s+requests\b`,
		`\bthrottl(?:ing(?:exception)?|ed)\b`,
		`\bresource[_ -]exhausted\b`,
		`\b(?:http|status(?:\s+code)?|code|error)["']?\s*[:=]?\s*429\b`,
		`\b429\s+too\s+many\b`,
	}, "|"))

	reGenericProviderError = regexp.MustCompile(`(?i)` + strings.Join([]string{
		`\bapi\s+error\b`,
		`\brequest\s+failed\b`,
		`\binternal\s+server\s+error\b`,
		`\boverloaded[_ -]error\b`,
		`\bservice\s+unavailable\b`,
		`\bbad\s+gateway\b`,
		`\bupstream\s+error\b`,
		`\b(?:http|status(?:\s+code)?|code|error)["']?\s*[:=]?\s*50[0234]\b`,
	}, "|"))
)

// ClassifyProviderError inspects text for known provider/harness runtime error
// signatures and returns the corresponding ProviderErrorKind.
//
// Precedence checks subscription limits and insufficient-quota errors before
// rate-limit errors because providers frequently report quota exhaustion with
// an HTTP 429 status code. Unrecognized error-like text returns
// ProviderErrorUnknown; empty or normal non-error output returns
// ProviderErrorNone. The function never echoes text or secret tokens.
func ClassifyProviderError(text string) ProviderErrorKind {
	if strings.TrimSpace(text) == "" {
		return ProviderErrorNone
	}
	switch {
	case reSubscriptionLimit.MatchString(text):
		return ProviderErrorSubscriptionLimit
	case reInsufficientQuota.MatchString(text):
		return ProviderErrorInsufficientQuota
	case reAuthError.MatchString(text):
		return ProviderErrorAuth
	case reRateLimit.MatchString(text):
		return ProviderErrorRateLimit
	case reGenericProviderError.MatchString(text):
		return ProviderErrorUnknown
	default:
		return ProviderErrorNone
	}
}
