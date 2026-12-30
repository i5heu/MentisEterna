package media

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// Tests for the S3 list hardening (audit findings L19 / super-deep M-25):
// bounded list-response reads, a fixed pagination page cap, and
// percent-escaped continuation tokens.

// TestReadS3ListBodyBound pins the exact read boundary: at the limit the
// body is accepted, one byte over it is refused (a hostile endpoint must not
// be able to force an unbounded allocation).
func TestReadS3ListBodyBound(t *testing.T) {
	atLimit := bytes.Repeat([]byte("x"), maxS3ListResponseBytes)
	b, err := readS3ListBody(bytes.NewReader(atLimit))
	if err != nil {
		t.Fatalf("read at limit: %v", err)
	}
	if len(b) != maxS3ListResponseBytes {
		t.Fatalf("read %d bytes, want %d", len(b), maxS3ListResponseBytes)
	}
	overLimit := bytes.Repeat([]byte("x"), maxS3ListResponseBytes+1)
	if _, err := readS3ListBody(bytes.NewReader(overLimit)); err == nil {
		t.Fatal("read one byte over the limit succeeded")
	}
}

// TestS3ListOversizedResponseErrors drives the bound through the real HTTP
// path: a 200 list response larger than the cap must error, not be read
// into memory without bound.
func TestS3ListOversizedResponseErrors(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		_, _ = w.Write(bytes.Repeat([]byte("x"), maxS3ListResponseBytes+1))
	}))
	defer server.Close()

	store := NewS3Store()
	store.SetClient(server.Client())
	ep := covmediaS3EP(server)

	for name, list := range map[string]func() error{
		// Both list entry points share the bounded read; a regression in
		// either one re-opens the unbounded allocation.
		"List": func() error {
			_, err := store.List(context.Background(), ep, "files/")
			return err
		},
		"ListObjects": func() error {
			_, err := store.ListObjects(context.Background(), ep, "files/")
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			err := list()
			if err == nil || !strings.Contains(err.Error(), "exceeds the") {
				t.Fatalf("error = %v, want an over-limit refusal", err)
			}
		})
	}
}

// TestS3ListPageCapErrors makes the endpoint paginate forever (IsTruncated
// always true) and asserts the client stops at the fixed page cap instead of
// following server-controlled pagination without bound.
func TestS3ListPageCapErrors(t *testing.T) {
	pages := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pages++
		w.Header().Set("Content-Type", "application/xml")
		_, _ = fmt.Fprint(w, `<?xml version="1.0" encoding="UTF-8"?>`+
			`<ListBucketResult><IsTruncated>true</IsTruncated>`+
			`<NextContinuationToken>tok</NextContinuationToken>`+
			`<Contents><Key>files/a</Key><Size>10</Size></Contents>`+
			`</ListBucketResult>`)
	}))
	defer server.Close()

	store := NewS3Store()
	store.SetClient(server.Client())
	ep := covmediaS3EP(server)

	for name, list := range map[string]func() error{
		"List": func() error {
			_, err := store.List(context.Background(), ep, "files/")
			return err
		},
		"ListObjects": func() error {
			_, err := store.ListObjects(context.Background(), ep, "files/")
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			pages = 0
			err := list()
			if err == nil || !strings.Contains(err.Error(), "exceeded") {
				t.Fatalf("error = %v, want a page-cap refusal", err)
			}
			if pages != maxS3ListPages {
				t.Fatalf("endpoint saw %d pages, want exactly the cap %d", pages, maxS3ListPages)
			}
		})
	}
}

// TestS3ListContinuationTokenEscapedRoundTrip feeds a token full of query-
// breaking characters and asserts: the wire query carries it percent-escaped
// (no parameter injection), the server decodes it back to the exact token,
// and the SigV4 signature still verifies against the escaped wire form.
func TestS3ListContinuationTokenEscapedRoundTrip(t *testing.T) {
	// '&', '=', '+', '%', '/', '?' all break or ambiguity a raw query
	// splice. The XML response carries the token XML-escaped (& → &amp;);
	// xml.Unmarshal hands the client the raw token again.
	const nastyToken = "a&b=c+d%e/f?g"
	const nastyTokenXML = "a&amp;b=c+d%e/f?g"

	var secondRawQuery string
	var secondDecoded string
	page := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := covmediaVerifySigV4(r, nil, "AKIDEXAMPLE", "secretkey"); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		page++
		if page == 2 {
			secondRawQuery = r.URL.RawQuery
			secondDecoded = r.URL.Query().Get("continuation-token")
		}
		w.Header().Set("Content-Type", "application/xml")
		if page == 1 {
			_, _ = fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?>`+
				`<ListBucketResult><IsTruncated>true</IsTruncated>`+
				`<NextContinuationToken>%s</NextContinuationToken>`+
				`<Contents><Key>files/a</Key><Size>10</Size></Contents>`+
				`</ListBucketResult>`, nastyTokenXML)
			return
		}
		_, _ = fmt.Fprint(w, `<?xml version="1.0" encoding="UTF-8"?>`+
			`<ListBucketResult><IsTruncated>false</IsTruncated>`+
			`<Contents><Key>files/b</Key><Size>20</Size></Contents>`+
			`</ListBucketResult>`)
	}))
	defer server.Close()

	store := NewS3Store()
	store.SetClient(server.Client())
	ep := covmediaS3EP(server)

	keys, err := store.List(context.Background(), ep, "files/")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(keys) != 2 {
		t.Fatalf("List keys = %v, want 2 keys", keys)
	}
	// No raw injection: the wire query must carry the percent-escaped token,
	// not the raw one (a raw splice would turn '&b=' into a live parameter).
	if strings.Contains(secondRawQuery, "continuation-token="+nastyToken) || strings.Contains(secondRawQuery, "&b=") {
		t.Fatalf("token was spliced unescaped into the query: %q", secondRawQuery)
	}
	if want := "continuation-token=" + url.QueryEscape(nastyToken); !strings.Contains(secondRawQuery, want) {
		t.Fatalf("wire query %q does not carry the escaped token %q", secondRawQuery, want)
	}
	// Round trip: the endpoint decodes the wire form back to the exact token.
	if secondDecoded != nastyToken {
		t.Fatalf("decoded token = %q, want %q", secondDecoded, nastyToken)
	}
}
