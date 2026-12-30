package serve

import (
	"bytes"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

// stubOK is a terminal handler marking that the chain reached the routes.
func stubOK(calls *int) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*calls++
		_, _ = w.Write([]byte("ok"))
	})
}

func chainForTest(calls *int, port int) http.Handler {
	token := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef" // gitleaks:allow
	var h http.Handler = stubOK(calls)
	h = AuthMiddleware(token, port, h)
	h = ReadOnlyMethodMiddleware(h)
	h = BoundsMiddleware(h)
	h = HostCheckMiddleware("127.0.0.1", port, h)
	h = SecurityHeadersMiddleware(h)
	return h
}

func TestValidateLoopbackAddr(t *testing.T) {
	t.Parallel()
	okCases := []struct {
		in   string
		host string
		port int
	}{
		{"127.0.0.1:8787", "127.0.0.1", 8787},
		{"[::1]:0", "::1", 0},
		{"127.8.8.8:80", "127.8.8.8", 80},
	}
	for _, tc := range okCases {
		host, port, err := ValidateLoopbackAddr(tc.in)
		if err != nil {
			t.Fatalf("ValidateLoopbackAddr(%q) unexpected error: %v", tc.in, err)
		}
		if host != tc.host || port != tc.port {
			t.Fatalf("ValidateLoopbackAddr(%q) = (%q,%d), want (%q,%d)", tc.in, host, port, tc.host, tc.port)
		}
	}
	badCases := []string{
		"0.0.0.0:8787",      // wildcard IPv4
		"::",                // wildcard IPv6, no port
		"192.168.1.10:8787", // LAN
		":8787",             // empty host
		"example.com:8787",  // hostname, not an IP literal
		"127.0.0.1:99999",   // port out of range
		"127.0.0.1",         // missing port
		"",                  // empty
	}
	for _, in := range badCases {
		if _, _, err := ValidateLoopbackAddr(in); err == nil {
			t.Fatalf("ValidateLoopbackAddr(%q) must fail", in)
		}
	}
}

// TestHostCheckBeforeAuth proves the Host gate runs BEFORE authentication:
// a DNS-rebinding Host header with a VALID token must still get 403, never
// reaching the handler (an auth-first order would return 401 or pass).
func TestHostCheckBeforeAuth(t *testing.T) {
	t.Parallel()
	calls := 0
	h := chainForTest(&calls, 8787)
	token := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef" // gitleaks:allow

	req := httptest.NewRequest(http.MethodGet, "/api/snapshot", nil)
	req.Host = "evil.test:8787"
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("rebound Host with valid token: got %d, want 403", rec.Code)
	}
	if calls != 0 {
		t.Fatalf("handler reached behind Host check (%d calls)", calls)
	}

	// Correct host with the same valid token passes.
	req2 := httptest.NewRequest(http.MethodGet, "/api/snapshot", nil)
	req2.Host = "127.0.0.1:8787"
	req2.Header.Set("Authorization", "Bearer "+token)
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("valid host+token: got %d, want 200", rec2.Code)
	}
	if calls != 1 {
		t.Fatalf("handler not reached for valid request (calls=%d)", calls)
	}

	// Origin rebinding is rejected too.
	req3 := httptest.NewRequest(http.MethodGet, "/api/snapshot", nil)
	req3.Host = "127.0.0.1:8787"
	req3.Header.Set("Origin", "http://evil.test:8787")
	req3.Header.Set("Authorization", "Bearer "+token)
	rec3 := httptest.NewRecorder()
	h.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusForbidden {
		t.Fatalf("cross-origin with valid token: got %d, want 403", rec3.Code)
	}
}

func TestMetaRefreshCookieAndBearerAuth(t *testing.T) {
	t.Parallel()
	calls := 0
	h := chainForTest(&calls, 8787)
	token := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef" // gitleaks:allow

	// Bootstrap: GET /?t=TOKEN → 200 meta-refresh HTML, cookie set, no Location.
	req := httptest.NewRequest(http.MethodGet, "/?t="+token, nil)
	req.Host = "127.0.0.1:8787"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("bootstrap: got %d, want 200", rec.Code)
	}
	if loc := rec.Header().Get("Location"); loc != "" {
		t.Fatalf("bootstrap must not use Location redirect, got %q", loc)
	}
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("expected exactly one cookie, got %d", len(cookies))
	}
	c := cookies[0]
	if c.Name != "fleet_dash_8787" {
		t.Fatalf("cookie name = %q, want fleet_dash_8787", c.Name)
	}
	if c.Value != token {
		t.Fatalf("cookie value mismatch")
	}
	if !c.HttpOnly {
		t.Fatal("cookie must be HttpOnly")
	}
	if c.SameSite != http.SameSiteStrictMode {
		t.Fatalf("cookie SameSite = %v, want Strict", c.SameSite)
	}
	if !strings.Contains(rec.Body.String(), `<meta http-equiv="refresh"`) {
		t.Fatalf("bootstrap body missing meta refresh: %q", rec.Body.String())
	}

	// Cookie-authenticated request passes.
	req2 := httptest.NewRequest(http.MethodGet, "/api/snapshot", nil)
	req2.Host = "127.0.0.1:8787"
	req2.AddCookie(c)
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("cookie auth: got %d, want 200", rec2.Code)
	}

	// Bearer-authenticated request passes.
	req3 := httptest.NewRequest(http.MethodGet, "/api/snapshot", nil)
	req3.Host = "127.0.0.1:8787"
	req3.Header.Set("Authorization", "Bearer "+token)
	rec3 := httptest.NewRecorder()
	h.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusOK {
		t.Fatalf("bearer auth: got %d, want 200", rec3.Code)
	}

	// Bad, truncated, and missing tokens all get 401.
	bad := []struct{ name, tok string }{
		{"wrong token", strings.Repeat("f", 64)},
		{"truncated token", token[:32]},
	}
	for _, tc := range bad {
		reqBad := httptest.NewRequest(http.MethodGet, "/api/snapshot", nil)
		reqBad.Host = "127.0.0.1:8787"
		reqBad.Header.Set("Authorization", "Bearer "+tc.tok)
		recBad := httptest.NewRecorder()
		h.ServeHTTP(recBad, reqBad)
		if recBad.Code != http.StatusUnauthorized {
			t.Fatalf("%s: got %d, want 401", tc.name, recBad.Code)
		}
	}
	req4 := httptest.NewRequest(http.MethodGet, "/api/snapshot", nil)
	req4.Host = "127.0.0.1:8787"
	rec4 := httptest.NewRecorder()
	h.ServeHTTP(rec4, req4)
	if rec4.Code != http.StatusUnauthorized {
		t.Fatalf("missing auth: got %d, want 401", rec4.Code)
	}

	// A wrong bootstrap token is rejected before any cookie is set.
	req5 := httptest.NewRequest(http.MethodGet, "/?t=nope", nil)
	req5.Host = "127.0.0.1:8787"
	rec5 := httptest.NewRecorder()
	h.ServeHTTP(rec5, req5)
	if rec5.Code != http.StatusUnauthorized {
		t.Fatalf("bad bootstrap token: got %d, want 401", rec5.Code)
	}
	if len(rec5.Result().Cookies()) != 0 {
		t.Fatal("bad bootstrap token must not set a cookie")
	}
}

func TestInputBoundsAndMethodGate(t *testing.T) {
	t.Parallel()
	calls := 0
	h := chainForTest(&calls, 8787)
	token := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef" // gitleaks:allow
	auth := map[string][]string{"Authorization": {"Bearer " + token}}

	// POST is rejected with 405 + Allow regardless of auth validity.
	req := httptest.NewRequest(http.MethodPost, "/api/snapshot", nil)
	req.Host = "127.0.0.1:8787"
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST: got %d, want 405", rec.Code)
	}
	if allow := rec.Header().Get("Allow"); allow != "GET, HEAD" {
		t.Fatalf("Allow header = %q, want \"GET, HEAD\"", allow)
	}
	if calls != 0 {
		t.Fatal("POST must never reach routes in Phase 1")
	}

	// Transfer-Encoding is rejected 400.
	req2 := httptest.NewRequest(http.MethodGet, "/api/snapshot", nil)
	req2.Host = "127.0.0.1:8787"
	req2.Header.Set("Authorization", "Bearer "+token)
	req2.TransferEncoding = []string{"chunked"}
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusBadRequest {
		t.Fatalf("Transfer-Encoding: got %d, want 400", rec2.Code)
	}

	// Oversized declared body (>16 KiB) is rejected 413.
	big := bytes.NewReader(bytes.Repeat([]byte("a"), MaxBodyBytes+1))
	req3 := httptest.NewRequest(http.MethodGet, "/api/snapshot", big)
	req3.Host = "127.0.0.1:8787"
	for k, v := range auth {
		req3.Header[k] = v
	}
	rec3 := httptest.NewRecorder()
	h.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body: got %d, want 413", rec3.Code)
	}

	// GET and HEAD both pass the method gate.
	req4 := httptest.NewRequest(http.MethodGet, "/api/snapshot", nil)
	req4.Host = "127.0.0.1:8787"
	req4.Header.Set("Authorization", "Bearer "+token)
	rec4 := httptest.NewRecorder()
	h.ServeHTTP(rec4, req4)
	if rec4.Code != http.StatusOK {
		t.Fatalf("GET: got %d, want 200", rec4.Code)
	}
	req5 := httptest.NewRequest(http.MethodHead, "/api/snapshot", nil)
	req5.Host = "127.0.0.1:8787"
	req5.Header.Set("Authorization", "Bearer "+token)
	rec5 := httptest.NewRecorder()
	h.ServeHTTP(rec5, req5)
	if rec5.Code != http.StatusOK {
		t.Fatalf("HEAD: got %d, want 200", rec5.Code)
	}
}

func TestSecurityHeadersPresent(t *testing.T) {
	t.Parallel()
	calls := 0
	h := chainForTest(&calls, 8787)
	token := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef" // gitleaks:allow
	req := httptest.NewRequest(http.MethodGet, "/api/snapshot", nil)
	req.Host = "127.0.0.1:8787"
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	want := map[string]string{
		"Content-Security-Policy": ContentSecurityPolicy,
		"X-Content-Type-Options":  "nosniff",
		"X-Frame-Options":         "DENY",
		"Referrer-Policy":         "no-referrer",
		"Cache-Control":           "no-store",
	}
	for k, v := range want {
		if got := rec.Header().Get(k); got != v {
			t.Fatalf("header %s = %q, want %q", k, got, v)
		}
	}
}

func TestCSPBlocksInlineScriptAndStyle(t *testing.T) {
	t.Parallel()
	// The CSP allows only self-hosted script/style: the embedded HTML must
	// therefore carry zero inline script or style, by construction.
	index, err := webAssets.ReadFile(indexEmbedded)
	if err != nil {
		t.Fatalf("read index.html: %v", err)
	}
	if hasInlineScriptOrStyle(string(index)) {
		t.Fatal("index.html contains inline script/style; CSP would break the UI")
	}
	if !strings.Contains(string(index), `src="/assets/app.js"`) {
		t.Fatal("index.html must load app.js from /assets/app.js")
	}
	if !strings.Contains(string(index), `href="/assets/style.css"`) {
		t.Fatal("index.html must load style.css from /assets/style.css")
	}
}

// TestMaxHeaderBytesEnforced drives the real Server (its own listener and
// correct Host allowlist) with a raw oversized header. Go's connReader adds
// 4 KiB of bufio slop to MaxHeaderBytes, so a header well past 8 KiB must be
// rejected at parse time with 431 — a server left at the 1 MiB default would
// parse it and answer 401 instead.
func TestMaxHeaderBytesEnforced(t *testing.T) {
	srv := startTestServer(t, nil)

	big := strings.Repeat("x", MaxHeaderBytes+8192)
	raw := "GET / HTTP/1.1\r\nHost: 127.0.0.1:" + strconv.Itoa(srv.Port()) +
		"\r\nX-Blob: " + big + "\r\nConnection: close\r\n\r\n"
	conn, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(srv.Port()), 2*time.Second)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.WriteString(conn, raw); err != nil {
		t.Fatalf("write raw request: %v", err)
	}
	resp, err := io.ReadAll(conn)
	if err != nil && len(resp) == 0 {
		t.Fatalf("read response: %v", err)
	}
	head := string(resp)
	if !strings.Contains(head, "431") {
		t.Fatalf("oversized header response = %.120q, want 431 Request Header Fields Too Large", head)
	}
}

func TestFormatStartupURL(t *testing.T) {
	t.Parallel()
	got := FormatStartupURL("127.0.0.1", 8787, "tok123")
	if got != "http://127.0.0.1:8787/?t=tok123" {
		t.Fatalf("FormatStartupURL = %q", got)
	}
	v6 := FormatStartupURL("::1", 0, "tok")
	if v6 != "http://[::1]:0/?t=tok" {
		t.Fatalf("IPv6 startup URL = %q", v6)
	}
}

func TestGenerateTokenShape(t *testing.T) {
	t.Parallel()
	a, err := GenerateToken()
	if err != nil {
		t.Fatalf("GenerateToken: %v", err)
	}
	b, err := GenerateToken()
	if err != nil {
		t.Fatalf("GenerateToken: %v", err)
	}
	if len(a) != 64 || len(b) != 64 {
		t.Fatalf("token length = %d/%d, want 64 hex chars", len(a), len(b))
	}
	if a == b {
		t.Fatal("two GenerateToken calls returned identical tokens")
	}
	for _, r := range a {
		if !strings.ContainsRune("0123456789abcdef", r) {
			t.Fatalf("token %q has non-hex rune %q", a, r)
		}
	}
}

func TestConstantTimeEqualRejectsEmptyAndMismatch(t *testing.T) {
	t.Parallel()
	if constantTimeEqual("", "") {
		t.Fatal("empty strings must not authenticate")
	}
	if constantTimeEqual("abc", "abc") != true {
		t.Fatal("identical non-empty strings must match")
	}
	if constantTimeEqual("abcd", "abc") {
		t.Fatal("length mismatch must not authenticate")
	}
}
