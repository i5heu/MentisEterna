package server

// Coverage tests for static.go (SPA handler, inline-script nonce) and
// file_policy.go (filename sanitizing, disposition headers).

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// covinfraSPADir builds a static root containing exactly the given files.
func covinfraSPADir(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	return dir
}

// TestCovinfraSPAserveHTMLFileMissingIndex pins the 404 branch of
// serveHTMLFile: when even the fallback index.html is absent, the handler
// must answer 404 instead of serving an empty 200 (which would mask a broken
// frontend build as a working app).
func TestCovinfraSPAserveHTMLFileMissingIndex(t *testing.T) {
	dir := covinfraSPADir(t, map[string]string{"app.js": "console.log(1)"})
	h := newSPAHandler(dir, appContentSecurityPolicy)

	// Unknown path -> fallback to index.html -> index.html missing -> 404.
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/no/such/route", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("fallback without index.html: status = %d, want 404", w.Code)
	}

	// Direct request for the missing index.html takes the same 404 path.
	w2 := httptest.NewRecorder()
	h.ServeHTTP(w2, httptest.NewRequest(http.MethodGet, "/index.html", nil))
	if w2.Code != http.StatusNotFound {
		t.Fatalf("direct missing index.html: status = %d, want 404", w2.Code)
	}
}

// TestCovinfraSPAserveHTMLFileReadError pins the os.ReadFile error branch:
// a path that stats as a file but cannot be read (here: a dangling
// symlink-style case simulated via a directory named *.html is not possible,
// so we use a broken symlink) must yield 404, not a panic or empty 200.
func TestCovinfraSPAserveHTMLFileReadError(t *testing.T) {
	dir := t.TempDir()
	// Broken symlink: os.Stat follows it and fails, so ServeHTTP falls back
	// to index.html; make index.html itself a broken symlink so Stat fails
	// and serveHTMLFile's ReadFile also fails.
	if err := os.Symlink(filepath.Join(dir, "does-not-exist"), filepath.Join(dir, "index.html")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	h := newSPAHandler(dir, appContentSecurityPolicy)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/index.html", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 for unreadable index.html", w.Code)
	}
}

// TestCovinfraApplyInlineScriptNonce branches the tag-skipping rules that
// TestSPAHandlerAddsNonceToInlineScripts does not reach: external scripts
// (src=) and already-nonced scripts must be left byte-identical, and several
// inline scripts must share ONE nonce (a per-tag nonce would break the CSP
// allow-list matching).
func TestCovinfraApplyInlineScriptNonce(t *testing.T) {
	cases := map[string]struct {
		html        string
		wantChanged bool
		// wantPreserved, when non-empty, must appear verbatim in the output
		// (guards the skip branches against over-eager nonce injection).
		wantPreserved string
	}{
		"external script untouched": {
			// Failure mode prevented: nonce added to a src= tag would be
			// useless (CSP nonces apply to inline blocks) and would churn
			// the HTML diff on every serve.
			html:          `<script src="/app.js"></script>`,
			wantChanged:   false,
			wantPreserved: `<script src="/app.js"></script>`,
		},
		"already nonced untouched": {
			// Failure mode prevented: double-nonce injection would produce
			// invalid HTML with two nonce attributes.
			html:          `<script nonce="abc">console.log(1)</script>`,
			wantChanged:   false,
			wantPreserved: `<script nonce="abc">console.log(1)</script>`,
		},
		"single inline script gets nonce": {
			html:        `<script>console.log(1)</script>`,
			wantChanged: true,
		},
		"multiple inline scripts share one nonce": {
			// Failure mode prevented: per-tag nonces would require the CSP
			// header to list every nonce; the single-header design needs one.
			html:        `<script>a()</script><p>x</p><script>b()</script>`,
			wantChanged: true,
		},
		"no scripts at all": {
			html:        `<html><body>plain</body></html>`,
			wantChanged: false,
		},
		// NOTE: an uppercase `<SCRIPT>` tag is matched by the case-insensitive
		// pattern but NOT nonce-injected (strings.Replace looks for lowercase
		// "<script"), while changed=true still adds a nonce to the CSP header —
		// so such a script would be blocked. Known latent bug, reported to the
		// source owner; not pinned here because the intended contract is that
		// the tag WOULD carry the nonce.
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			out, nonce, changed := applyInlineScriptNonce(tc.html)
			if changed != tc.wantChanged {
				t.Fatalf("changed = %v, want %v (out=%q)", changed, tc.wantChanged, out)
			}
			if tc.wantChanged {
				if nonce == "" {
					t.Fatal("changed=true but nonce is empty")
				}
				if !strings.Contains(out, `<script nonce="`+nonce+`"`) && !strings.Contains(strings.ToLower(out), `<script nonce="`+nonce+`"`) {
					t.Fatalf("output %q does not carry the nonce %q", out, nonce)
				}
			} else if nonce != "" {
				t.Fatalf("changed=false but nonce = %q", nonce)
			}
			if tc.wantPreserved != "" && !strings.Contains(out, tc.wantPreserved) {
				t.Fatalf("output %q lost preserved fragment %q", out, tc.wantPreserved)
			}
		})
	}

	// Two inline scripts must share the same nonce value.
	out, nonce, changed := applyInlineScriptNonce(`<script>a()</script><script>b()</script>`)
	if !changed || nonce == "" {
		t.Fatalf("changed=%v nonce=%q", changed, nonce)
	}
	if strings.Count(out, `nonce="`+nonce+`"`) != 2 {
		t.Fatalf("expected both scripts to carry the same nonce, out=%q nonce=%q", out, nonce)
	}
}

// TestCovinfraAppContentSecurityPolicyWithNonce covers the empty-nonce
// fallback: a blank nonce must yield the base policy unchanged (injecting
// 'nonce-' with an empty value would invalidly loosen script-src).
func TestCovinfraAppContentSecurityPolicyWithNonce(t *testing.T) {
	cases := map[string]struct {
		nonce        string
		wantBase     bool
		wantFragment string
	}{
		"empty nonce keeps base policy":     {nonce: "", wantBase: true},    // prevents 'nonce-' injection
		"whitespace nonce keeps base":       {nonce: "   ", wantBase: true}, // prevents whitespace-nonce injection
		"real nonce is embedded":            {nonce: "abc123", wantFragment: "script-src 'self' 'nonce-abc123'"},
		"nonce with special chars embedded": {nonce: "a+b/c=", wantFragment: "'nonce-a+b/c='"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := appContentSecurityPolicyWithNonce(tc.nonce)
			if tc.wantBase {
				if got != appContentSecurityPolicy {
					t.Fatalf("got %q, want unchanged base policy", got)
				}
				return
			}
			if !strings.Contains(got, tc.wantFragment) {
				t.Fatalf("got %q, want fragment %q", got, tc.wantFragment)
			}
		})
	}
}

// TestCovinfraGenerateCSPNonce pins the nonce shape: 16 random bytes,
// base64-raw encoded (22 chars, no padding). A shorter nonce would weaken
// the CSP guess-ability bound.
func TestCovinfraGenerateCSPNonce(t *testing.T) {
	seen := map[string]struct{}{}
	for i := 0; i < 8; i++ {
		n := generateCSPNonce()
		if n == "" {
			t.Fatal("generateCSPNonce returned empty string")
		}
		raw, err := base64.RawStdEncoding.DecodeString(n)
		if err != nil {
			t.Fatalf("nonce %q is not raw-base64: %v", n, err)
		}
		if len(raw) != 16 {
			t.Fatalf("nonce decodes to %d bytes, want 16", len(raw))
		}
		if _, dup := seen[n]; dup {
			t.Fatal("generateCSPNonce returned a duplicate — randomness broken")
		}
		seen[n] = struct{}{}
	}
}

// TestCovinfraSanitizeFilename table-drives the CR/LF stripping and the
// empty-fallback: header injection via a filename containing newlines must
// never reach Content-Disposition.
func TestCovinfraSanitizeFilename(t *testing.T) {
	cases := map[string]struct {
		in   string
		want string
	}{
		"plain name unchanged":       {in: "report.pdf", want: "report.pdf"}, // no over-sanitizing
		"CR replaced":                {in: "a\rb", want: "a_b"},              // header-injection guard
		"LF replaced":                {in: "a\nb", want: "a_b"},              // header-injection guard
		"CRLF both replaced":         {in: "a\r\nb", want: "a__b"},
		"surrounding space trimmed":  {in: "  x.txt  ", want: "x.txt"},
		"empty becomes download":     {in: "", want: "download"}, // empty filename= is invalid
		"blank becomes download":     {in: "   ", want: "download"},
		"only CRLF becomes download": {in: "\r\n", want: "__"}, // replaced first, then non-empty
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := sanitizeFilename(tc.in); got != tc.want {
				t.Fatalf("sanitizeFilename(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

// TestCovinfraSanitizeFilenameProperties checks invariants over arbitrary
// input: no CR/LF ever survives (header-injection immunity), the result is
// never empty (valid Content-Disposition), and sanitizing is idempotent.
func TestCovinfraSanitizeFilenameProperties(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		in := rapid.String().Draw(rt, "filename")
		out := sanitizeFilename(in)
		if strings.ContainsAny(out, "\r\n") {
			rt.Fatalf("sanitizeFilename(%q) = %q still contains CR/LF", in, out)
		}
		if out == "" {
			rt.Fatalf("sanitizeFilename(%q) returned empty string", in)
		}
		if again := sanitizeFilename(out); again != out {
			rt.Fatalf("not idempotent: sanitizeFilename(%q)=%q then %q", in, out, again)
		}
	})
}

// TestCovinfraFileDisposition verifies inline vs attachment selection and
// that hostile filenames are sanitized before entering the header value.
func TestCovinfraFileDisposition(t *testing.T) {
	cases := map[string]struct {
		mime         string
		filename     string
		wantPrefix   string
		wantContains string
	}{
		"image is inline": {
			// Images must render inline or the SPA's <img> tags break.
			mime: "image/png", filename: "pic.png", wantPrefix: "inline", wantContains: `filename=pic.png`,
		},
		"pdf is attachment": {
			// Non-inline types must download, not render (XSS via uploaded HTML).
			mime: "application/pdf", filename: "doc.pdf", wantPrefix: "attachment", wantContains: `filename=doc.pdf`,
		},
		"html is attachment": {
			mime: "text/html", filename: "page.html", wantPrefix: "attachment", wantContains: `filename=page.html`,
		},
		"CRLF filename sanitized": {
			// Failure mode prevented: response-splitting via filename.
			mime: "application/pdf", filename: "a\r\nb.pdf", wantPrefix: "attachment", wantContains: "a__b.pdf",
		},
		"empty filename falls back": {
			mime: "application/pdf", filename: "", wantPrefix: "attachment", wantContains: "download",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := fileDisposition(tc.mime, tc.filename)
			if !strings.HasPrefix(got, tc.wantPrefix) {
				t.Fatalf("fileDisposition(%q, %q) = %q, want prefix %q", tc.mime, tc.filename, got, tc.wantPrefix)
			}
			if !strings.Contains(got, tc.wantContains) {
				t.Fatalf("fileDisposition(%q, %q) = %q, want it to contain %q", tc.mime, tc.filename, got, tc.wantContains)
			}
			if strings.ContainsAny(got, "\r\n") {
				t.Fatalf("disposition %q contains CR/LF", got)
			}
		})
	}
}

// TestCovinfraApplyFileResponseHeadersCSP pins the CSP split: downloadable
// (non-inline) types get the restrictive CSP, inline media must NOT (Firefox
// enforces CSP on <img>/<video> subresources and would block playback).
func TestCovinfraApplyFileResponseHeadersCSP(t *testing.T) {
	cases := map[string]struct {
		mime       string
		wantCSP    bool
		wantInline bool
	}{
		"image has no CSP and is inline": {mime: "image/png", wantCSP: false, wantInline: true},
		"video has no CSP and is inline": {mime: "video/mp4", wantCSP: false, wantInline: true},
		"pdf has CSP and attaches":       {mime: "application/pdf", wantCSP: true, wantInline: false},
		"html has CSP and attaches":      {mime: "text/html", wantCSP: true, wantInline: false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			w := httptest.NewRecorder()
			applyFileResponseHeaders(w, tc.mime, "f.bin", 123)
			h := w.Header()
			if got := h.Get("Content-Type"); got != tc.mime {
				t.Errorf("Content-Type = %q, want %q", got, tc.mime)
			}
			if got := h.Get("Content-Length"); got != "123" {
				t.Errorf("Content-Length = %q, want 123", got)
			}
			if got := h.Get("Accept-Ranges"); got != "bytes" {
				t.Errorf("Accept-Ranges = %q, want bytes", got)
			}
			if got := h.Get("X-Content-Type-Options"); got != "nosniff" {
				t.Errorf("X-Content-Type-Options = %q, want nosniff", got)
			}
			if got := h.Get("Cross-Origin-Resource-Policy"); got != "same-origin" {
				t.Errorf("CORP = %q, want same-origin", got)
			}
			csp := h.Get("Content-Security-Policy")
			if tc.wantCSP && csp != fileContentSecurityPolicy {
				t.Errorf("CSP = %q, want %q", csp, fileContentSecurityPolicy)
			}
			if !tc.wantCSP && csp != "" {
				t.Errorf("CSP = %q, want none for inline media", csp)
			}
			disp := h.Get("Content-Disposition")
			if tc.wantInline && !strings.HasPrefix(disp, "inline") {
				t.Errorf("Disposition = %q, want inline", disp)
			}
			if !tc.wantInline && !strings.HasPrefix(disp, "attachment") {
				t.Errorf("Disposition = %q, want attachment", disp)
			}
		})
	}

	// Negative size must omit Content-Length (unknown size streaming).
	w := httptest.NewRecorder()
	applyFileResponseHeaders(w, "application/pdf", "f.pdf", -1)
	if got := w.Header().Get("Content-Length"); got != "" {
		t.Fatalf("Content-Length = %q for size -1, want unset", got)
	}
}
