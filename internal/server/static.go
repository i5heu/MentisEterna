package server

import (
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var inlineScriptTagPattern = regexp.MustCompile(`(?is)<script\b([^>]*)>(.*?)</script>`)

type spaHandler struct {
	root string
	fs   http.Handler
	// csp is the server's scoped app CSP (see Server.appCSP); the nonce
	// variant derives from it so inline-script pages keep the same
	// connect-src scoping.
	csp string
}

func newSPAHandler(root, csp string) http.Handler {
	if strings.TrimSpace(csp) == "" {
		csp = appContentSecurityPolicy
	}
	return &spaHandler{
		root: root,
		fs:   http.FileServer(http.Dir(root)),
		csp:  csp,
	}
}

func (h *spaHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := filepath.Join(h.root, filepath.Clean("/"+r.URL.Path))
	if info, err := os.Stat(path); err == nil && !info.IsDir() {
		if strings.EqualFold(filepath.Ext(path), ".html") {
			h.serveHTMLFile(w, r, path)
			return
		}
		// Go's stdlib mime table doesn't map .webmanifest; set it explicitly so
		// iOS recognizes the manifest (http.FileServer only fills an unset header).
		if strings.EqualFold(filepath.Ext(path), ".webmanifest") {
			w.Header().Set("Content-Type", "application/manifest+json")
		}
		h.fs.ServeHTTP(w, r)
		return
	}
	h.serveHTMLFile(w, r, filepath.Join(h.root, "index.html"))
}

func (h *spaHandler) serveHTMLFile(w http.ResponseWriter, r *http.Request, path string) {
	content, err := os.ReadFile(path)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	body, nonce, changed := applyInlineScriptNonce(string(content))
	if changed {
		w.Header().Set("Content-Security-Policy", h.cspWithNonce(nonce))
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(body))
}

func applyInlineScriptNonce(html string) (string, string, bool) {
	changed := false
	nonce := ""
	out := inlineScriptTagPattern.ReplaceAllStringFunc(html, func(tag string) string {
		lower := strings.ToLower(tag)
		if strings.Contains(lower, "src=") || strings.Contains(lower, " nonce=") {
			return tag
		}
		if nonce == "" {
			nonce = generateCSPNonce()
			if nonce == "" {
				return tag
			}
		}
		changed = true
		return strings.Replace(tag, "<script", `<script nonce="`+nonce+`"`, 1)
	})
	return out, nonce, changed
}

func appContentSecurityPolicyWithNonce(nonce string) string {
	return cspWithNonce(appContentSecurityPolicy, nonce)
}

// cspWithNonce embeds a per-request nonce into the script-src directive of
// the given base policy.
func cspWithNonce(base, nonce string) string {
	if strings.TrimSpace(nonce) == "" {
		return base
	}
	return strings.Replace(base, "script-src 'self'", "script-src 'self' 'nonce-"+nonce+"'", 1)
}

// cspWithNonce derives the nonce variant from the handler's scoped policy.
func (h *spaHandler) cspWithNonce(nonce string) string {
	return cspWithNonce(h.csp, nonce)
}

func generateCSPNonce() string {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return ""
	}
	return base64.RawStdEncoding.EncodeToString(buf)
}
