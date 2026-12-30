package serve

import (
	"embed"
	"io/fs"
	"net/http"
	"strings"
)

//go:embed web/index.html web/style.css web/app.js
var webAssets embed.FS

// assetEntry is one allowlisted embedded static file (ADR-0020 §2: explicit
// allowlist, never a filesystem passthrough).
type assetEntry struct {
	embedded string
	typeName string
}

var assetRegistry = map[string]assetEntry{
	"/assets/app.js":    {embedded: "web/app.js", typeName: "text/javascript; charset=utf-8"},
	"/assets/style.css": {embedded: "web/style.css", typeName: "text/css; charset=utf-8"},
}

const indexEmbedded = "web/index.html"

// handleIndex serves the embedded dashboard shell with no-store caching.
func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	data, err := webAssets.ReadFile(indexEmbedded)
	if err != nil {
		http.Error(w, "dashboard assets unavailable", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(data)
}

// handleAssets serves strictly allowlisted embedded static files. HEAD is
// served like GET minus the body (net/http strips it automatically).
func (s *Server) handleAssets(w http.ResponseWriter, r *http.Request) {
	entry, ok := assetRegistry[r.URL.Path]
	if !ok {
		http.NotFound(w, r)
		return
	}
	data, err := webAssets.ReadFile(entry.embedded)
	if err != nil {
		http.Error(w, "asset unavailable", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", entry.typeName)
	_, _ = w.Write(data)
}

// assertEmbeddedAssetsExist panics at process start if the embed set drifts
// from the allowlist (a build-time wiring check, not a runtime guard).
func assertEmbeddedAssetsExist() {
	paths := []string{indexEmbedded}
	for _, e := range assetRegistry {
		paths = append(paths, e.embedded)
	}
	for _, p := range paths {
		if _, err := fs.Stat(webAssets, p); err != nil {
			panic("serve: embedded asset missing: " + p)
		}
	}
}

// hasInlineScriptOrStyle reports whether html contains an inline <script>
// without a src attribute or any <style> block or style= attribute — the
// strict-CSP regression detector used by tests.
func hasInlineScriptOrStyle(html string) bool {
	if strings.Contains(html, "<style") || strings.Contains(html, " style=") {
		return true
	}
	rest := html
	for {
		idx := strings.Index(rest, "<script")
		if idx < 0 {
			return false
		}
		end := strings.Index(rest[idx:], ">")
		if end < 0 {
			return true
		}
		tag := rest[idx : idx+end+1]
		if !strings.Contains(tag, "src=") {
			return true
		}
		closeIdx := strings.Index(rest[idx:], "</script>")
		if closeIdx < 0 {
			return false
		}
		body := rest[idx+end+1 : idx+closeIdx]
		if strings.TrimSpace(body) != "" {
			return true
		}
		rest = rest[idx+closeIdx+len("</script>"):]
	}
}
