package quota

import (
	"strings"
	"testing"
)

func TestClassifyProviderError(t *testing.T) {
	tests := []struct {
		name         string
		input        string
		wantKind     ProviderErrorKind
		wantFailover bool
	}{
		// Empty / whitespace
		{
			name:         "empty string",
			input:        "",
			wantKind:     ProviderErrorNone,
			wantFailover: false,
		},
		{
			name:         "whitespace only",
			input:        "   \n\t  ",
			wantKind:     ProviderErrorNone,
			wantFailover: false,
		},

		// Rate limit / throttling / 429
		{
			name:         "http 429",
			input:        "HTTP 429 Too Many Requests",
			wantKind:     ProviderErrorRateLimit,
			wantFailover: true,
		},
		{
			name:         "status code 429",
			input:        "provider returned status code 429",
			wantKind:     ProviderErrorRateLimit,
			wantFailover: true,
		},
		{
			name:         "json status 429",
			input:        `{"error":{"code":429,"type":"rate_limit_error"}}`,
			wantKind:     ProviderErrorRateLimit,
			wantFailover: true,
		},
		{
			name:         "rate_limit keyword",
			input:        "error: rate_limit_exceeded, retry after 30s",
			wantKind:     ProviderErrorRateLimit,
			wantFailover: true,
		},
		{
			name:         "throttling exception",
			input:        "ThrottlingException: Rate exceeded",
			wantKind:     ProviderErrorRateLimit,
			wantFailover: true,
		},
		{
			name:         "resource exhausted",
			input:        "rpc error: code = ResourceExhausted desc = RESOURCE_EXHAUSTED",
			wantKind:     ProviderErrorRateLimit,
			wantFailover: true,
		},

		// Auth / 401 / invalid_api_key
		{
			name:         "http 401 unauthorized",
			input:        "HTTP 401 Unauthorized",
			wantKind:     ProviderErrorAuth,
			wantFailover: true,
		},
		{
			name:         "invalid_api_key",
			input:        `{"error":{"code":"invalid_api_key","message":"Incorrect API key provided"}}`,
			wantKind:     ProviderErrorAuth,
			wantFailover: true,
		},
		{
			name:         "api key not valid",
			input:        "API_KEY_INVALID: API key not valid. Please pass a valid API key.",
			wantKind:     ProviderErrorAuth,
			wantFailover: true,
		},
		{
			name:         "authentication_error",
			input:        `{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key"}}`,
			wantKind:     ProviderErrorAuth,
			wantFailover: true,
		},

		// Insufficient quota / credit exhausted
		{
			name:         "insufficient_quota",
			input:        `{"error":{"code":"insufficient_quota","message":"You exceeded your current quota"}}`,
			wantKind:     ProviderErrorInsufficientQuota,
			wantFailover: true,
		},
		{
			name:         "429 with insufficient_quota takes precedence",
			input:        "HTTP 429: insufficient_quota - You exceeded your current quota",
			wantKind:     ProviderErrorInsufficientQuota,
			wantFailover: true,
		},
		{
			name:         "credit_exhausted",
			input:        "provider error: credit_exhausted",
			wantKind:     ProviderErrorInsufficientQuota,
			wantFailover: true,
		},
		{
			name:         "out of credits",
			input:        "Account out of credits; add funds to continue",
			wantKind:     ProviderErrorInsufficientQuota,
			wantFailover: true,
		},
		{
			name:         "402 payment required",
			input:        "HTTP 402 Payment Required: insufficient balance",
			wantKind:     ProviderErrorInsufficientQuota,
			wantFailover: true,
		},

		// Subscription limit
		{
			name:         "subscription limit",
			input:        "Gemini CLI subscription limit reached for current billing cycle",
			wantKind:     ProviderErrorSubscriptionLimit,
			wantFailover: true,
		},
		{
			name:         "subscription_limit takes precedence over 429",
			input:        "HTTP 429 subscription_limit: plan limit reached",
			wantKind:     ProviderErrorSubscriptionLimit,
			wantFailover: true,
		},
		{
			name:         "usage limit reached",
			input:        "Error: usage limit reached, try again later",
			wantKind:     ProviderErrorSubscriptionLimit,
			wantFailover: true,
		},

		// Generic / unknown provider error
		{
			name:         "internal server error",
			input:        "HTTP 500 Internal Server Error",
			wantKind:     ProviderErrorUnknown,
			wantFailover: false,
		},
		{
			name:         "generic request failed",
			input:        "API request failed unexpectedly",
			wantKind:     ProviderErrorUnknown,
			wantFailover: false,
		},
		{
			name:         "service unavailable",
			input:        "status 503 Service Unavailable",
			wantKind:     ProviderErrorUnknown,
			wantFailover: false,
		},

		// False-positive guards on normal code output
		{
			name:         "normal go code with bare 429",
			input:        "func retryStatus() int { return 429 }",
			wantKind:     ProviderErrorNone,
			wantFailover: false,
		},
		{
			name:         "normal go code with bare 401",
			input:        "const port = 401\nfunc main() { fmt.Println(port) }",
			wantKind:     ProviderErrorNone,
			wantFailover: false,
		},
		{
			name:         "normal test output",
			input:        "ok  \tgithub.com/cheshirecode/dotfiles/packages/fleet/internal/quota\t0.042s",
			wantKind:     ProviderErrorNone,
			wantFailover: false,
		},
		{
			name:         "normal diff output mentioning line 429",
			input:        "@@ -429,7 +429,9 @@ func handle(ctx context.Context) error {",
			wantKind:     ProviderErrorNone,
			wantFailover: false,
		},
		{
			name:         "normal identifier containing unauthorized",
			input:        "if errors.Is(err, errUnauthorized) { return nil }",
			wantKind:     ProviderErrorNone,
			wantFailover: false,
		},
		{
			name:         "normal code with http.StatusTooManyRequests",
			input:        "w.WriteHeader(http.StatusTooManyRequests)",
			wantKind:     ProviderErrorNone,
			wantFailover: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := ClassifyProviderError(tc.input)
			if got != tc.wantKind {
				t.Fatalf("ClassifyProviderError(%q) = %q, want %q", tc.input, got, tc.wantKind)
			}
			if got.ShouldTriggerFailover() != tc.wantFailover {
				t.Fatalf("(%q).ShouldTriggerFailover() = %v, want %v", got, got.ShouldTriggerFailover(), tc.wantFailover)
			}
		})
	}
}

func TestClassifyProviderErrorNeverEchoesSecrets(t *testing.T) {
	secrets := []string{
		"sk-fake-secret-token-1234567890",
		"AIzaSyFakeSecretKey987654321",
		"ghp_fakeGitHubTokenABCDEF123456",
		"Bearer eyJhbGciOiJIUzI1NiJ9.fake.payload",
	}
	templates := []string{
		"HTTP 401 Unauthorized: invalid_api_key %s",
		"HTTP 429 rate_limit_exceeded with token %s",
		"insufficient_quota for key %s",
		"subscription_limit reached using %s",
		"API error 500 with Authorization: %s",
		"normal output containing %s",
	}

	for _, secret := range secrets {
		for _, tmpl := range templates {
			input := strings.Replace(tmpl, "%s", secret, 1)
			kind := ClassifyProviderError(input)
			if strings.Contains(string(kind), secret) || strings.Contains(kind.String(), secret) {
				t.Fatalf("ClassifyProviderError leaked secret in kind=%q string=%q", kind, kind.String())
			}
		}
	}
}
