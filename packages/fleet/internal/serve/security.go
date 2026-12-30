package serve

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
)

const (
	// DefaultAddr is the default loopback bind address (Council D1).
	DefaultAddr = "127.0.0.1:8787"

	// MaxHeaderBytes caps incoming HTTP request headers at 8 KiB (ADR-0020 §2).
	MaxHeaderBytes = 8 << 10

	// MaxBodyBytes caps incoming HTTP request bodies at 16 KiB (ADR-0020 §2).
	MaxBodyBytes = 16 << 10

	// ContentSecurityPolicy enforces zero inline JS/CSS and self-only assets.
	ContentSecurityPolicy = "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self' data:; base-uri 'none'; frame-ancestors 'none'; form-action 'self'"
)

// ValidateLoopbackAddr verifies that addr has an explicit loopback IP host
// (127.0.0.0/8 or ::1) and a valid numeric port (0..65535). Wildcards
// (0.0.0.0, ::, empty host) and non-loopback addresses are rejected.
func ValidateLoopbackAddr(addr string) (string, int, error) {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return "", 0, fmt.Errorf("serve: empty bind address")
	}
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return "", 0, fmt.Errorf("serve: invalid bind address %q: %w", addr, err)
	}
	if host == "" {
		return "", 0, fmt.Errorf("serve: bind address %q must specify an explicit loopback host (e.g. 127.0.0.1:8787)", addr)
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return "", 0, fmt.Errorf("serve: bind host %q must be a loopback IP literal (127.0.0.1 or ::1)", host)
	}
	if !ip.IsLoopback() {
		return "", 0, fmt.Errorf("serve: refusing non-loopback bind address %q (loopback only)", addr)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 0 || port > 65535 {
		return "", 0, fmt.Errorf("serve: invalid port %q in %q", portStr, addr)
	}
	return ip.String(), port, nil
}

// GenerateToken returns a 32-byte cryptographically random hex token (64 chars).
func GenerateToken() (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("serve: generate token: %w", err)
	}
	return hex.EncodeToString(raw[:]), nil
}

// CookieName returns the port-scoped session cookie name (ADR-0020 §2).
func CookieName(port int) string {
	return fmt.Sprintf("fleet_dash_%d", port)
}

// FormatStartupURL builds the one-time authenticated URL printed on startup.
func FormatStartupURL(boundHost string, actualPort int, token string) string {
	hostPort := net.JoinHostPort(boundHost, strconv.Itoa(actualPort))
	return fmt.Sprintf("http://%s/?t=%s", hostPort, token)
}

func constantTimeEqual(a, b string) bool {
	if len(a) != len(b) || len(a) == 0 {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// SecurityHeadersMiddleware attaches strict CSP and hardening headers to every response.
func SecurityHeadersMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", ContentSecurityPolicy)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

// HostCheckMiddleware defeats DNS rebinding by validating the Host header
// (and Origin header when present) BEFORE authentication or routing.
func HostCheckMiddleware(boundHost string, actualPort int, next http.Handler) http.Handler {
	allowedHostPort := strings.ToLower(net.JoinHostPort(boundHost, strconv.Itoa(actualPort)))
	allowedLocalhost := strings.ToLower(net.JoinHostPort("localhost", strconv.Itoa(actualPort)))
	allowedOriginHost := "http://" + allowedHostPort
	allowedOriginLocal := "http://" + allowedLocalhost

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqHost := strings.ToLower(strings.TrimSpace(r.Host))
		if reqHost != allowedHostPort && reqHost != allowedLocalhost {
			http.Error(w, "forbidden: invalid Host header", http.StatusForbidden)
			return
		}
		if origin := strings.ToLower(strings.TrimSpace(r.Header.Get("Origin"))); origin != "" {
			if origin != allowedOriginHost && origin != allowedOriginLocal {
				http.Error(w, "forbidden: invalid Origin header", http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// BoundsMiddleware rejects Transfer-Encoding (400), oversized Content-Length (413),
// and caps request body reads at MaxBodyBytes.
func BoundsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(r.TransferEncoding) > 0 || strings.TrimSpace(r.Header.Get("Transfer-Encoding")) != "" {
			http.Error(w, "bad request: Transfer-Encoding is not permitted", http.StatusBadRequest)
			return
		}
		if r.ContentLength < 0 || r.ContentLength > MaxBodyBytes {
			http.Error(w, "payload too large", http.StatusRequestEntityTooLarge)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, MaxBodyBytes)
		next.ServeHTTP(w, r)
	})
}

// AuthMiddleware enforces token authentication on every route via port-scoped
// HttpOnly cookie or Authorization: Bearer header. GET /?t=<TOKEN> performs
// the ADR-0020 §2 meta-refresh cookie handoff without a Location redirect.
func AuthMiddleware(token string, actualPort int, next http.Handler) http.Handler {
	cookieName := CookieName(actualPort)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/" && r.URL.Query().Has("t") {
			qTok := r.URL.Query().Get("t")
			if !constantTimeEqual(qTok, token) {
				w.Header().Set("WWW-Authenticate", `Bearer realm="fleet"`)
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			http.SetCookie(w, &http.Cookie{
				Name:     cookieName,
				Value:    token,
				Path:     "/",
				HttpOnly: true,
				SameSite: http.SameSiteStrictMode,
			})
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`<!doctype html><html lang="en"><head><meta charset="utf-8"><meta http-equiv="refresh" content="0;url=/"><title>fleet serve</title></head><body>Redirecting to dashboard…</body></html>`))
			return
		}

		if authenticateRequest(r, cookieName, token) {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("WWW-Authenticate", `Bearer realm="fleet"`)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	})
}

func authenticateRequest(r *http.Request, cookieName, token string) bool {
	if c, err := r.Cookie(cookieName); err == nil && constantTimeEqual(c.Value, token) {
		return true
	}
	authz := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(authz) > 7 && strings.EqualFold(authz[:7], "Bearer ") {
		return constantTimeEqual(strings.TrimSpace(authz[7:]), token)
	}
	return false
}

// ReadOnlyMethodMiddleware enforces Phase 1's strict read-only HTTP surface
// (GET and HEAD only; all other methods receive 405 Method Not Allowed).
func ReadOnlyMethodMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		next.ServeHTTP(w, r)
	})
}
