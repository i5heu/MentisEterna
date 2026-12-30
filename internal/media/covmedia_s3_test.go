package media

// Coverage tests for s3.go: the SigV4-signing S3Store against httptest
// servers. The signature verification below re-implements AWS Signature V4
// independently (from the spec, not via the package's own helpers) so the
// signing wiring is genuinely pinned, not just self-consistent.

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"testing"
)

// covmediaS3EP builds a path-style endpoint config pointing at a test server.
func covmediaS3EP(server *httptest.Server) EndpointConfig {
	return EndpointConfig{
		ID:              "test",
		Bucket:          "bucket",
		Region:          "us-east-1",
		Endpoint:        server.URL,
		AccessKeyID:     "AKIDEXAMPLE",
		SecretAccessKey: "secretkey",
		ForcePathStyle:  true,
	}
}

// --- Independent SigV4 verification (spec re-implementation) ---

func covmediaAWSEncode(s string) string {
	var b strings.Builder
	for _, c := range []byte(s) {
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

func covmediaCanonicalQuery(rawQuery string) string {
	if rawQuery == "" {
		return ""
	}
	var params []string
	for _, p := range strings.Split(rawQuery, "&") {
		kv := strings.SplitN(p, "=", 2)
		// Decode first, then AWS-encode: SigV4 canonicalization encodes the
		// DECODED value exactly once, so an already-escaped value on the
		// wire (e.g. the percent-escaped continuation token) must not be
		// double-encoded here.
		k := covmediaAWSEncode(covmediaQueryUnescapeOrRaw(kv[0]))
		v := ""
		if len(kv) == 2 {
			v = covmediaAWSEncode(covmediaQueryUnescapeOrRaw(kv[1]))
		}
		params = append(params, k+"="+v)
	}
	sort.Strings(params)
	return strings.Join(params, "&")
}

// covmediaQueryUnescapeOrRaw decodes a percent-escaped query component,
// returning the input unchanged when it is not validly escaped.
func covmediaQueryUnescapeOrRaw(s string) string {
	if u, err := url.QueryUnescape(s); err == nil {
		return u
	}
	return s
}

func covmediaCanonicalPath(path string) string {
	segs := strings.Split(strings.TrimPrefix(path, "/"), "/")
	for i, s := range segs {
		segs[i] = covmediaAWSEncode(s)
	}
	return "/" + strings.Join(segs, "/")
}

func covmediaHMAC(key, data []byte) []byte {
	m := hmac.New(sha256.New, key)
	m.Write(data)
	return m.Sum(nil)
}

// covmediaVerifySigV4 recomputes the AWS Signature V4 signature of a received
// request independently and returns a descriptive error on any mismatch.
func covmediaVerifySigV4(r *http.Request, body []byte, wantAccessKey, secret string) error {
	auth := r.Header.Get("Authorization")
	if !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 ") {
		return fmt.Errorf("missing/invalid Authorization header: %q", auth)
	}
	var credential, signedHeaders, signature string
	for _, p := range strings.Split(strings.TrimPrefix(auth, "AWS4-HMAC-SHA256 "), ", ") {
		kv := strings.SplitN(p, "=", 2)
		if len(kv) != 2 {
			return fmt.Errorf("bad auth part %q", p)
		}
		switch kv[0] {
		case "Credential":
			credential = kv[1]
		case "SignedHeaders":
			signedHeaders = kv[1]
		case "Signature":
			signature = kv[1]
		}
	}
	if credential == "" || signedHeaders == "" || signature == "" {
		return fmt.Errorf("incomplete Authorization header: %q", auth)
	}
	credParts := strings.Split(credential, "/")
	if len(credParts) != 5 {
		return fmt.Errorf("bad credential scope %q", credential)
	}
	accessKey, date, region, service := credParts[0], credParts[1], credParts[2], credParts[3]
	if accessKey != wantAccessKey {
		return fmt.Errorf("access key = %q, want %q", accessKey, wantAccessKey)
	}
	if service != "s3" || credParts[4] != "aws4_request" {
		return fmt.Errorf("bad credential scope %q", credential)
	}

	amzDate := r.Header.Get("X-Amz-Date")
	if amzDate == "" {
		return errors.New("missing X-Amz-Date")
	}
	if !strings.HasPrefix(amzDate, date) {
		return fmt.Errorf("X-Amz-Date %q does not match credential date %q", amzDate, date)
	}

	payloadHash := fmt.Sprintf("%x", sha256.Sum256(body))
	if got := r.Header.Get("X-Amz-Content-SHA256"); got != payloadHash {
		return fmt.Errorf("X-Amz-Content-SHA256 = %q, want %q", got, payloadHash)
	}

	var canonHeaders strings.Builder
	for _, name := range strings.Split(signedHeaders, ";") {
		var val string
		if name == "host" {
			val = r.Host
		} else {
			val = r.Header.Get(name)
		}
		canonHeaders.WriteString(name + ":" + strings.TrimSpace(val) + "\n")
	}

	canonicalRequest := strings.Join([]string{
		r.Method,
		covmediaCanonicalPath(r.URL.Path),
		covmediaCanonicalQuery(r.URL.RawQuery),
		canonHeaders.String(),
		signedHeaders,
		payloadHash,
	}, "\n")

	scope := date + "/" + region + "/" + service + "/aws4_request"
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		scope,
		fmt.Sprintf("%x", sha256.Sum256([]byte(canonicalRequest))),
	}, "\n")

	kDate := covmediaHMAC([]byte("AWS4"+secret), []byte(date))
	kRegion := covmediaHMAC(kDate, []byte(region))
	kService := covmediaHMAC(kRegion, []byte(service))
	kSigning := covmediaHMAC(kService, []byte("aws4_request"))
	want := hex.EncodeToString(covmediaHMAC(kSigning, []byte(stringToSign)))
	if signature != want {
		return fmt.Errorf("signature mismatch:\n got %s\nwant %s\ncanonical request:\n%s",
			signature, want, canonicalRequest)
	}
	return nil
}

// covmediaErrReader always fails on Read.
type covmediaErrReader struct{ err error }

func (r *covmediaErrReader) Read([]byte) (int, error) { return 0, r.err }

// covmediaBadSeeker fails on Seek.
type covmediaBadSeeker struct{}

func (covmediaBadSeeker) Read([]byte) (int, error)       { return 0, io.EOF }
func (covmediaBadSeeker) Seek(int64, int) (int64, error) { return 0, errors.New("seek failed") }

// --- Tests ---

// TestCovmediaS3RoundTrip drives Put/Get/Delete against a stateful httptest
// server that independently verifies the SigV4 signature of every request.
func TestCovmediaS3RoundTrip(t *testing.T) {
	objects := map[string][]byte{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if err := covmediaVerifySigV4(r, body, "AKIDEXAMPLE", "secretkey"); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		key := strings.TrimPrefix(r.URL.Path, "/bucket/")
		switch r.Method {
		case http.MethodPut:
			objects[key] = body
			w.Header().Set("ETag", `"etag-123"`)
			w.WriteHeader(http.StatusOK)
		case http.MethodGet:
			data, ok := objects[key]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = w.Write(data)
		case http.MethodDelete:
			delete(objects, key)
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer server.Close()

	store := NewS3Store()
	store.SetClient(server.Client())
	ep := covmediaS3EP(server)
	ctx := context.Background()

	// Put with a seeker reader (hashReadSeeker path).
	etag, err := store.Put(ctx, ep, "files/a.txt", bytes.NewReader([]byte("hello s3")), 8)
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	if etag != "etag-123" {
		t.Errorf("etag = %q, want quotes trimmed to %q", etag, "etag-123")
	}

	// Get it back.
	rc, err := store.Get(ctx, ep, "files/a.txt")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	data, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if string(data) != "hello s3" {
		t.Errorf("Get body = %q, want %q", data, "hello s3")
	}

	// Delete, then Get -> not found; deleting again is not an error.
	if err := store.Delete(ctx, ep, "files/a.txt"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := store.Get(ctx, ep, "files/a.txt"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("Get after delete: err = %v, want 'not found'", err)
	}
	if err := store.Delete(ctx, ep, "files/a.txt"); err != nil {
		t.Errorf("Delete of missing object must not error, got %v", err)
	}
}

// TestCovmediaS3PutNonSeekerReader exercises the temp-file payload path.
func TestCovmediaS3PutNonSeekerReader(t *testing.T) {
	var gotBody []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if err := covmediaVerifySigV4(r, body, "AKIDEXAMPLE", "secretkey"); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		gotBody = body
		w.Header().Set("ETag", `"e"`)
	}))
	defer server.Close()

	store := NewS3Store()
	store.SetClient(server.Client())
	ep := covmediaS3EP(server)

	// A reader that is NOT an io.ReadSeeker forces the temp-file path.
	nonSeeker := struct{ io.Reader }{strings.NewReader("streamed payload")}
	if _, err := store.Put(context.Background(), ep, "k", nonSeeker, 16); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if string(gotBody) != "streamed payload" {
		t.Errorf("server got body %q, want %q", gotBody, "streamed payload")
	}
}

// TestCovmediaS3PutNilReader exercises the nil-source payload path.
func TestCovmediaS3PutNilReader(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if err := covmediaVerifySigV4(r, body, "AKIDEXAMPLE", "secretkey"); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if len(body) != 0 {
			t.Errorf("nil source must upload an empty body, got %d bytes", len(body))
		}
		w.Header().Set("ETag", `"e"`)
	}))
	defer server.Close()

	store := NewS3Store()
	store.SetClient(server.Client())
	if _, err := store.Put(context.Background(), covmediaS3EP(server), "k", nil, 0); err != nil {
		t.Fatalf("Put with nil source: %v", err)
	}
}

func TestCovmediaS3PutHTTPError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte("AccessDenied: nope"))
	}))
	defer server.Close()

	store := NewS3Store()
	store.SetClient(server.Client())
	_, err := store.Put(context.Background(), covmediaS3EP(server), "k", strings.NewReader("x"), 1)
	if err == nil || !strings.Contains(err.Error(), "HTTP 403") || !strings.Contains(err.Error(), "AccessDenied") {
		t.Errorf("Put error = %v, want HTTP 403 with body", err)
	}
}

func TestCovmediaS3PutPreparePayloadError(t *testing.T) {
	store := NewS3Store()
	// No server needed: payload preparation fails before any HTTP call.
	_, err := store.Put(context.Background(), EndpointConfig{Endpoint: "http://127.0.0.1:1", Bucket: "b"},
		"k", &covmediaErrReader{err: errors.New("read exploded")}, 5)
	if err == nil || !strings.Contains(err.Error(), "prepare payload") {
		t.Errorf("Put error = %v, want 'prepare payload'", err)
	}

	// A ReadSeeker whose Seek fails also fails payload preparation.
	_, err = store.Put(context.Background(), EndpointConfig{Endpoint: "http://127.0.0.1:1", Bucket: "b"},
		"k", covmediaBadSeeker{}, 5)
	if err == nil || !strings.Contains(err.Error(), "prepare payload") {
		t.Errorf("Put with bad seeker: err = %v, want 'prepare payload'", err)
	}
}

func TestCovmediaS3GetHTTPError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("boom"))
	}))
	defer server.Close()

	store := NewS3Store()
	store.SetClient(server.Client())
	_, err := store.Get(context.Background(), covmediaS3EP(server), "k")
	if err == nil || !strings.Contains(err.Error(), "HTTP 500") || !strings.Contains(err.Error(), "boom") {
		t.Errorf("Get error = %v, want HTTP 500 with body", err)
	}
}

func TestCovmediaS3DeleteHTTPError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("boom"))
	}))
	defer server.Close()

	store := NewS3Store()
	store.SetClient(server.Client())
	err := store.Delete(context.Background(), covmediaS3EP(server), "k")
	if err == nil || !strings.Contains(err.Error(), "HTTP 500") {
		t.Errorf("Delete error = %v, want HTTP 500", err)
	}
}

// TestCovmediaS3CancelledContext covers the client.Do error branches.
func TestCovmediaS3CancelledContext(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("request must not reach the server with a cancelled context")
	}))
	defer server.Close()

	store := NewS3Store()
	store.SetClient(server.Client())
	ep := covmediaS3EP(server)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := store.Put(ctx, ep, "k", strings.NewReader("x"), 1); err == nil {
		t.Error("Put with cancelled ctx: expected error")
	}
	if _, err := store.Get(ctx, ep, "k"); err == nil {
		t.Error("Get with cancelled ctx: expected error")
	}
	if err := store.Delete(ctx, ep, "k"); err == nil {
		t.Error("Delete with cancelled ctx: expected error")
	}
	if _, err := store.List(ctx, ep, "files/"); err == nil {
		t.Error("List with cancelled ctx: expected error")
	}
	if _, err := store.ListObjects(ctx, ep, "files/"); err == nil {
		t.Error("ListObjects with cancelled ctx: expected error")
	}
}

// TestCovmediaS3ListPagination verifies ListObjectsV2 pagination, query
// parameters, and per-request signatures.
func TestCovmediaS3ListPagination(t *testing.T) {
	var rawQueries []string
	var decodedTokens []string
	page := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := covmediaVerifySigV4(r, nil, "AKIDEXAMPLE", "secretkey"); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		rawQueries = append(rawQueries, r.URL.RawQuery)
		decodedTokens = append(decodedTokens, r.URL.Query().Get("continuation-token"))
		page++
		w.Header().Set("Content-Type", "application/xml")
		if page == 1 {
			_, _ = fmt.Fprint(w, `<?xml version="1.0" encoding="UTF-8"?>`+
				`<ListBucketResult><IsTruncated>true</IsTruncated>`+
				`<NextContinuationToken>tok/1+2</NextContinuationToken>`+
				`<Contents><Key>files/a</Key><Size>10</Size></Contents>`+
				`<Contents><Key>files/b</Key><Size>20</Size></Contents>`+
				`</ListBucketResult>`)
			return
		}
		_, _ = fmt.Fprint(w, `<?xml version="1.0" encoding="UTF-8"?>`+
			`<ListBucketResult><IsTruncated>false</IsTruncated>`+
			`<Contents><Key>files/c</Key><Size>30</Size></Contents>`+
			`<Contents><Key></Key><Size>0</Size></Contents>`+ // empty keys are skipped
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
	want := []string{"files/a", "files/b", "files/c"}
	if len(keys) != len(want) {
		t.Fatalf("List keys = %v, want %v", keys, want)
	}
	for i := range want {
		if keys[i] != want[i] {
			t.Errorf("List keys = %v, want %v", keys, want)
			break
		}
	}

	if len(rawQueries) != 2 {
		t.Fatalf("expected 2 paginated requests, got %d: %v", len(rawQueries), rawQueries)
	}
	if !strings.Contains(rawQueries[0], "list-type=2") || !strings.Contains(rawQueries[0], "prefix=files/") {
		t.Errorf("first request query = %q, want list-type=2 and prefix=files/", rawQueries[0])
	}
	if strings.Contains(rawQueries[0], "continuation-token") {
		t.Errorf("first request must not carry a continuation token: %q", rawQueries[0])
	}
	// The token travels percent-escaped in the query (audit finding: a raw
	// splice let a server-controlled token inject query parameters); the
	// signature canonicalization decodes then re-encodes it exactly once
	// (verified per-request above).
	if !strings.Contains(rawQueries[1], "continuation-token=tok%2F1%2B2") {
		t.Errorf("second request query = %q, want it to contain %q", rawQueries[1], "continuation-token=tok%2F1%2B2")
	}
	// And it round-trips: the server decodes the escaped wire form back to
	// the exact token it issued.
	if got := decodedTokens[1]; got != "tok/1+2" {
		t.Errorf("decoded continuation-token = %q, want %q", got, "tok/1+2")
	}
}

func TestCovmediaS3ListObjects(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := covmediaVerifySigV4(r, nil, "AKIDEXAMPLE", "secretkey"); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/xml")
		_, _ = fmt.Fprint(w, `<ListBucketResult><IsTruncated>false</IsTruncated>`+
			`<Contents><Key>files/a</Key><Size>10</Size></Contents>`+
			`<Contents><Key>files/b</Key><Size>20</Size></Contents>`+
			`</ListBucketResult>`)
	}))
	defer server.Close()

	store := NewS3Store()
	store.SetClient(server.Client())
	objs, err := store.ListObjects(context.Background(), covmediaS3EP(server), "files/")
	if err != nil {
		t.Fatalf("ListObjects: %v", err)
	}
	want := []S3ObjectInfo{{Key: "files/a", Size: 10}, {Key: "files/b", Size: 20}}
	if len(objs) != len(want) {
		t.Fatalf("ListObjects = %+v, want %+v", objs, want)
	}
	for i := range want {
		if objs[i] != want[i] {
			t.Errorf("ListObjects[%d] = %+v, want %+v", i, objs[i], want[i])
		}
	}
}

func TestCovmediaS3ListErrors(t *testing.T) {
	store := NewS3Store()

	t.Run("http error", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("boom"))
		}))
		defer server.Close()
		store.SetClient(server.Client())
		if _, err := store.List(context.Background(), covmediaS3EP(server), "files/"); err == nil ||
			!strings.Contains(err.Error(), "HTTP 500") {
			t.Errorf("List error = %v, want HTTP 500", err)
		}
		if _, err := store.ListObjects(context.Background(), covmediaS3EP(server), "files/"); err == nil ||
			!strings.Contains(err.Error(), "HTTP 500") {
			t.Errorf("ListObjects error = %v, want HTTP 500", err)
		}
	})

	t.Run("invalid xml", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("this is not xml"))
		}))
		defer server.Close()
		store.SetClient(server.Client())
		if _, err := store.List(context.Background(), covmediaS3EP(server), "files/"); err == nil ||
			!strings.Contains(err.Error(), "parse list xml") {
			t.Errorf("List error = %v, want 'parse list xml'", err)
		}
		if _, err := store.ListObjects(context.Background(), covmediaS3EP(server), "files/"); err == nil ||
			!strings.Contains(err.Error(), "parse list xml") {
			t.Errorf("ListObjects error = %v, want 'parse list xml'", err)
		}
	})
}

func TestCovmediaObjectURL(t *testing.T) {
	s := NewS3Store()
	tests := []struct {
		name string
		ep   EndpointConfig
		key  string
		want string
	}{
		{
			name: "path style trims trailing slash",
			ep:   EndpointConfig{Endpoint: "http://localhost:9000/", Bucket: "b", ForcePathStyle: true},
			key:  "k/1",
			want: "http://localhost:9000/b/k/1",
		},
		{
			name: "virtual host style",
			ep:   EndpointConfig{Endpoint: "https://s3.example.com", Bucket: "mybucket"},
			key:  "k",
			want: "https://mybucket.s3.example.com/k",
		},
		{
			name: "virtual host style trims leading slash of key",
			ep:   EndpointConfig{Endpoint: "https://s3.example.com", Bucket: "mybucket"},
			key:  "/k",
			want: "https://mybucket.s3.example.com/k",
		},
		{
			name: "unparseable endpoint falls back to path style",
			ep:   EndpointConfig{Endpoint: "://bad", Bucket: "b"},
			key:  "k",
			want: "://bad/b/k",
		},
		{
			name: "hostless endpoint falls back to path style",
			ep:   EndpointConfig{Endpoint: "notaurl", Bucket: "b"},
			key:  "k",
			want: "notaurl/b/k",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := s.objectURL(tt.ep, tt.key); got != tt.want {
				t.Errorf("objectURL(%+v, %q) = %q, want %q", tt.ep, tt.key, got, tt.want)
			}
		})
	}
}

func TestCovmediaURLEncode(t *testing.T) {
	tests := []struct{ in, want string }{
		{"abcXYZ019-_.~", "abcXYZ019-_.~"},
		{"a b", "a%20b"},
		{"a/b+c=d&e", "a%2Fb%2Bc%3Dd%26e"},
		{"é", "%C3%A9"},
		{"", ""},
	}
	for _, tt := range tests {
		if got := urlEncode(tt.in); got != tt.want {
			t.Errorf("urlEncode(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestCovmediaCanonicalQueryString(t *testing.T) {
	s := NewS3Store()
	tests := []struct{ in, want string }{
		{"", ""},
		{"b=2&a=1", "a=1&b=2"},
		{"prefix=files/a b", "prefix=files%2Fa%20b"},
		{"flag", "flag="},
		{"a=1&a=2", "a=1&a=2"},
	}
	for _, tt := range tests {
		u := &url.URL{RawQuery: tt.in}
		if got := s.canonicalQueryString(u); got != tt.want {
			t.Errorf("canonicalQueryString(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestCovmediaURLEncodePath(t *testing.T) {
	s := NewS3Store()
	tests := []struct{ in, want string }{
		{"/a b/c+d", "/a%20b/c%2Bd"},
		{"a/b", "/a/b"},
		{"/", "/"},
		{"/files/2026/01/02/abc", "/files/2026/01/02/abc"},
	}
	for _, tt := range tests {
		if got := s.urlEncodePath(tt.in); got != tt.want {
			t.Errorf("urlEncodePath(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestCovmediaSha256HexKnownVectors(t *testing.T) {
	if got := sha256Hex(nil); got != "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855" {
		t.Errorf("sha256Hex(nil) = %q", got)
	}
	if got := sha256Hex([]byte("abc")); got != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Errorf("sha256Hex(abc) = %q", got)
	}
	// RFC 4231 test case 1.
	got := hex.EncodeToString(hmacSHA256([]byte("key"), []byte("The quick brown fox jumps over the lazy dog")))
	if got != "f7bc83f430538424b13298e6aa6fb143ef4d59a14946175997479dbc2d1a3cd8" {
		t.Errorf("hmacSHA256 RFC4231 case 1 = %q", got)
	}
}

func TestCovmediaDeriveSigningKey(t *testing.T) {
	s := NewS3Store()
	got := s.deriveSigningKey("secret", "20260101", "us-east-1", "s3")
	// Independent HMAC chain per the SigV4 spec.
	want := covmediaHMAC(
		covmediaHMAC(
			covmediaHMAC(
				covmediaHMAC([]byte("AWS4secret"), []byte("20260101")),
				[]byte("us-east-1")),
			[]byte("s3")),
		[]byte("aws4_request"))
	if !bytes.Equal(got, want) {
		t.Errorf("deriveSigningKey = %x, want %x", got, want)
	}
	if !bytes.Equal(got, s.deriveSigningKey("secret", "20260101", "us-east-1", "s3")) {
		t.Error("deriveSigningKey must be deterministic")
	}
}

// TestCovmediaSignRequestDefaultRegion pins the us-east-1 fallback when the
// endpoint config carries no region.
func TestCovmediaSignRequestDefaultRegion(t *testing.T) {
	var auth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		if err := covmediaVerifySigV4(r, nil, "AKIDEXAMPLE", "secretkey"); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer server.Close()

	store := NewS3Store()
	store.SetClient(server.Client())
	ep := covmediaS3EP(server)
	ep.Region = ""
	if _, err := store.Get(context.Background(), ep, "k"); err != nil {
		t.Fatalf("Get: %v", err)
	}
	if !strings.Contains(auth, "/us-east-1/s3/aws4_request") {
		t.Errorf("Authorization = %q, want default region us-east-1 in scope", auth)
	}
}

func TestCovmediaPreparePayload(t *testing.T) {
	t.Run("nil source", func(t *testing.T) {
		r, hash, cleanup, err := preparePayload(nil)
		if err != nil {
			t.Fatalf("preparePayload(nil): %v", err)
		}
		defer cleanup()
		if hash != sha256Hex(nil) {
			t.Errorf("hash = %q, want empty-sha256", hash)
		}
		b, _ := io.ReadAll(r)
		if len(b) != 0 {
			t.Errorf("nil source must read empty, got %d bytes", len(b))
		}
	})

	t.Run("seeker is hashed and rewound", func(t *testing.T) {
		r, hash, cleanup, err := preparePayload(bytes.NewReader([]byte("abc")))
		if err != nil {
			t.Fatalf("preparePayload: %v", err)
		}
		defer cleanup()
		if hash != sha256Hex([]byte("abc")) {
			t.Errorf("hash = %q", hash)
		}
		b, _ := io.ReadAll(r)
		if string(b) != "abc" {
			t.Errorf("seeker must be rewound before return, read %q", b)
		}
	})

	t.Run("non-seeker is spooled to temp file", func(t *testing.T) {
		nonSeeker := struct{ io.Reader }{strings.NewReader("spooled")}
		r, hash, cleanup, err := preparePayload(nonSeeker)
		if err != nil {
			t.Fatalf("preparePayload: %v", err)
		}
		defer cleanup()
		if hash != sha256Hex([]byte("spooled")) {
			t.Errorf("hash = %q", hash)
		}
		b, _ := io.ReadAll(r)
		if string(b) != "spooled" {
			t.Errorf("read %q, want %q", b, "spooled")
		}
	})

	t.Run("read error", func(t *testing.T) {
		_, _, _, err := preparePayload(&covmediaErrReader{err: errors.New("boom")})
		if err == nil {
			t.Error("expected error from failing reader")
		}
	})

	t.Run("seek error", func(t *testing.T) {
		_, _, _, err := preparePayload(covmediaBadSeeker{})
		if err == nil {
			t.Error("expected error from failing seeker")
		}
	})
}

func TestCovmediaHashReadSeeker(t *testing.T) {
	h, err := hashReadSeeker(bytes.NewReader([]byte("abc")))
	if err != nil {
		t.Fatalf("hashReadSeeker: %v", err)
	}
	if h != sha256Hex([]byte("abc")) {
		t.Errorf("hash = %q", h)
	}
	if _, err := hashReadSeeker(covmediaBadSeeker{}); err == nil {
		t.Error("expected error from failing seeker")
	}
}

func TestCovmediaNewS3StoreAndSetClient(t *testing.T) {
	s := NewS3Store()
	if s == nil || s.client == nil {
		t.Fatal("NewS3Store must return a store with an HTTP client")
	}
	custom := &http.Client{}
	s.SetClient(custom)
	if s.client != custom {
		t.Error("SetClient must swap the HTTP client")
	}
}
