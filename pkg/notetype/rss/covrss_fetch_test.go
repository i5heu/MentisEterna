package rss

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

// TestCovrssFetchURLRejectsInvalidURLs pins the URL-validation boundary:
// anything that is not an absolute http(s) URL fails before any dial.
func TestCovrssFetchURLRejectsInvalidURLs(t *testing.T) {
	for _, raw := range []string{"", "   ", "notaurl", "ftp://example.com/feed", "http://", "//example.com/x", "javascript:alert(1)"} {
		if _, err := fetchURL(context.Background(), raw, "", "", acceptFeed); err == nil {
			t.Errorf("fetchURL(%q): expected a validation error", raw)
		} else if !strings.Contains(err.Error(), "not a valid http(s) URL") {
			t.Errorf("fetchURL(%q): err = %v, want URL validation error", raw, err)
		}
	}
}

// TestCovrssFetchURLConditionalHeaders verifies the conditional-GET headers
// (If-None-Match / If-Modified-Since / Accept / User-Agent) actually reach
// the server, and that a non-2xx status becomes a fetch error.
func TestCovrssFetchURLConditionalHeaders(t *testing.T) {
	withPrivateHosts(t)
	var gotUA, gotAccept, gotEtag, gotMod string
	srv := covrssFeedServer(t, func(w http.ResponseWriter, r *http.Request) {
		gotUA = r.Header.Get("User-Agent")
		gotAccept = r.Header.Get("Accept")
		gotEtag = r.Header.Get("If-None-Match")
		gotMod = r.Header.Get("If-Modified-Since")
		w.WriteHeader(http.StatusInternalServerError)
	})

	_, err := fetchURL(context.Background(), srv.URL+"/feed", `"e1"`, "Mon, 02 Jan 2006 15:04:05 GMT", acceptFeed)
	if err == nil || !strings.Contains(err.Error(), "status 500") {
		t.Fatalf("err = %v, want status 500 error", err)
	}
	if gotUA != fetchUserAgent {
		t.Errorf("User-Agent = %q, want %q", gotUA, fetchUserAgent)
	}
	if gotAccept != acceptFeed {
		t.Errorf("Accept = %q, want %q", gotAccept, acceptFeed)
	}
	if gotEtag != `"e1"` {
		t.Errorf("If-None-Match = %q, want the etag", gotEtag)
	}
	if gotMod != "Mon, 02 Jan 2006 15:04:05 GMT" {
		t.Errorf("If-Modified-Since = %q, want the last-modified value", gotMod)
	}
}

// TestCovrssFetchURLTruncatedBody pins the body-read error path: a server
// that promises more bytes than it sends makes the read fail, and fetchURL
// wraps the error instead of returning a partial body as success.
func TestCovrssFetchURLTruncatedBody(t *testing.T) {
	withPrivateHosts(t)
	srv := covrssFeedServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		_, _ = w.Write([]byte("short"))
		// Handler returns: the connection closes mid-body.
	})
	_, err := fetchURL(context.Background(), srv.URL+"/feed", "", "", acceptFeed)
	if err == nil {
		t.Fatal("expected a body-read error for a truncated response")
	}
	if !strings.Contains(err.Error(), "read body") {
		t.Errorf("err = %v, want a wrapped read-body error", err)
	}
}

// TestCovrssFetchRedirectLimit pins the redirect cap: a feed URL that
// bounces in a loop is stopped after fetchMaxRedirects hops.
func TestCovrssFetchRedirectLimit(t *testing.T) {
	withPrivateHosts(t)
	var srvURL string
	srv := covrssFeedServer(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, srvURL+"/loop", http.StatusFound)
	})
	srvURL = srv.URL

	_, err := fetchURL(context.Background(), srv.URL+"/loop", "", "", acceptFeed)
	if err == nil || !strings.Contains(err.Error(), "stopped after") {
		t.Fatalf("err = %v, want a redirect-limit error", err)
	}
}

// TestCovrssFetchRedirectNonHTTPScheme pins the scheme check on redirect
// hops: a feed must never be redirected onto a non-http(s) URL.
func TestCovrssFetchRedirectNonHTTPScheme(t *testing.T) {
	withPrivateHosts(t)
	srv := covrssFeedServer(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "ftp://example.com/feed", http.StatusFound)
	})
	_, err := fetchURL(context.Background(), srv.URL+"/feed", "", "", acceptFeed)
	if err == nil || !strings.Contains(err.Error(), "non-http scheme") {
		t.Fatalf("err = %v, want a non-http-scheme redirect error", err)
	}
}

// TestCovrssFetchRedirectFollowed pins the allowed hop: a single http
// redirect is followed and the final body is returned.
func TestCovrssFetchRedirectFollowed(t *testing.T) {
	withPrivateHosts(t)
	mux := http.NewServeMux()
	mux.HandleFunc("/a", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/b", http.StatusFound)
	})
	mux.HandleFunc("/b", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(covrssEmptyFeedXML))
	})
	srv := covrssFeedServer(t, mux.ServeHTTP)

	res, err := fetchURL(context.Background(), srv.URL+"/a", "", "", acceptFeed)
	if err != nil {
		t.Fatalf("fetchURL: %v", err)
	}
	if res.NotModified || !strings.Contains(string(res.Body), "CovRSS Feed") {
		t.Errorf("result = %+v, want the redirected body", res)
	}
}
