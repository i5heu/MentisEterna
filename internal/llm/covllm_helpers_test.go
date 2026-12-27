package llm

// Coverage top-up tests for internal/llm: pure helpers and directly-callable
// unexported functions that had 0% or low coverage. All helpers defined here
// carry the covllm prefix to avoid colliding with other agents' files.

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/go-cmp/cmp"
	"github.com/i5heu/MentisEterna/internal/config"
	"pgregory.net/rapid"
)

// covllmSetMaxEmbeddingChars overrides the MaxEmbeddingChars package var for
// the duration of a test (it is a closure over config; swapping the var is the
// deterministic seam). Restored via t.Cleanup.
func covllmSetMaxEmbeddingChars(t *testing.T, n int) {
	t.Helper()
	old := MaxEmbeddingChars
	MaxEmbeddingChars = func() int { return n }
	t.Cleanup(func() { MaxEmbeddingChars = old })
}

// TestCovllmEmbeddingToJSON pins the VSS JSON-array encoding, including the
// nil-slice edge (marshals to "null", which sqlite-vec rejects — callers must
// not persist nil embeddings). Failure mode prevented: a regression to a
// hand-rolled formatter that emits a different float layout would corrupt
// every stored vector.
func TestCovllmEmbeddingToJSON(t *testing.T) {
	cases := map[string]struct {
		vec  []float64
		want string
	}{
		// Empty-but-non-nil slice must encode as "[]", not "null"..
		"empty non-nil slice": {vec: []float64{}, want: "[]"},
		// Typical small vector round-trips through encoding/json's float fmt.
		"typical vector": {vec: []float64{0.1, 0.2, -3.5}, want: "[0.1,0.2,-3.5]"},
		// Nil slice encodes as "null" — documented so callers know to guard.
		"nil slice": {vec: nil, want: "null"},
	}
	for name, tc := range cases {
		if got := EmbeddingToJSON(tc.vec); got != tc.want {
			t.Errorf("%s: EmbeddingToJSON = %q, want %q", name, got, tc.want)
		}
	}
}

// TestCovllmCombineTitleBody pins the embedding-input join: an empty body
// yields the bare title (no trailing newline), a non-empty body is joined with
// exactly one "\n". Failure mode prevented: an extra separator would shift the
// embedded text and degrade retrieval quality for body-less notes.
func TestCovllmCombineTitleBody(t *testing.T) {
	cases := map[string]struct {
		title, body string
		want        string
	}{
		// Empty body must not leave a dangling newline in the embedding input.
		"empty body": {title: "Title", body: "", want: "Title"},
		// Both empty collapses to the empty title.
		"both empty": {title: "", body: "", want: ""},
		// Non-empty body is appended after a single newline separator.
		"with body": {title: "Title", body: "Body text", want: "Title\nBody text"},
		// Empty title still prefixes the newline when a body exists.
		"empty title": {title: "", body: "Body", want: "\nBody"},
	}
	for name, tc := range cases {
		if got := CombineTitleBody(tc.title, tc.body); got != tc.want {
			t.Errorf("%s: CombineTitleBody(%q,%q) = %q, want %q", name, tc.title, tc.body, got, tc.want)
		}
	}
}

// TestCovllmTruncateForEmbedding exercises each branch of the rune-aware
// truncation. Failure mode prevented: slicing by bytes instead of runes would
// split a multi-byte UTF-8 character and produce invalid text that the
// embedding backend rejects.
func TestCovllmTruncateForEmbedding(t *testing.T) {
	const max = 10
	covllmSetMaxEmbeddingChars(t, max)

	cases := map[string]struct {
		text string
		want string
	}{
		// Under the limit: returned verbatim (early-return branch).
		"under limit unchanged": {text: "short", want: "short"},
		// Exactly at the limit: unchanged (boundary value).
		"at limit unchanged": {text: "0123456789", want: "0123456789"},
		// Over the limit with a late whitespace (> max/2): break on the
		// whitespace boundary and trim it.
		"break on late whitespace": {text: "aaaaaa bbbCCC", want: "aaaaaa"},
		// Over the limit with no whitespace: hard cut at max runes.
		"hard cut no whitespace": {text: "aaaaaaaaaaaaaa", want: "aaaaaaaaaa"},
		// Over the limit with only an early whitespace (<= max/2): the
		// whitespace-break is rejected, so it hard-cuts at max runes (the
		// 10-rune prefix "aa bbbbbbb"; no trailing whitespace to trim).
		"early whitespace hard cut": {text: "aa bbbbbbbbbb", want: "aa bbbbbbb"},
		// Multi-byte runes count as one rune each; the cut must stay on a
		// rune boundary and preserve valid UTF-8.
		"multibyte runes": {text: "éééééééééééééé", want: "éééééééééé"},
	}
	for name, tc := range cases {
		got := TruncateForEmbedding(tc.text)
		if got != tc.want {
			t.Errorf("%s: TruncateForEmbedding(%q) = %q, want %q", name, tc.text, got, tc.want)
		}
		if !utf8.ValidString(got) {
			t.Errorf("%s: result %q is not valid UTF-8", name, got)
		}
	}
}

// TestCovllmTruncateForEmbeddingDefensiveRuneBranch covers the defensive
// second rune-count check (len(runes) <= max) that is unreachable when
// MaxEmbeddingChars is stable, by using a stateful override that reports a
// larger limit on the second read. Failure mode prevented: documents that the
// branch is intentionally defensive rather than silently dead.
func TestCovllmTruncateForEmbeddingDefensiveRuneBranch(t *testing.T) {
	old := MaxEmbeddingChars
	calls := 0
	// First read (line: rune-count gate) reports a tiny limit so a 10-rune
	// input proceeds; second read (len(runes) gate) reports a huge limit so
	// the defensive early-return fires.
	MaxEmbeddingChars = func() int {
		calls++
		if calls == 1 {
			return 5
		}
		return 1000
	}
	t.Cleanup(func() { MaxEmbeddingChars = old })

	text := "0123456789" // 10 runes
	if got := TruncateForEmbedding(text); got != text {
		t.Errorf("defensive branch: got %q, want the input unchanged %q", got, text)
	}
}

// TestCovllmTruncateForEmbeddingProperty is a property-based invariant:
// truncation never exceeds the rune limit, never grows the input, stays valid
// UTF-8, and is idempotent. Failure mode prevented: an off-by-one or
// byte/rune confusion that only manifests on adversarial unicode.
func TestCovllmTruncateForEmbeddingProperty(t *testing.T) {
	const max = 16
	covllmSetMaxEmbeddingChars(t, max)
	rapid.Check(t, func(rt *rapid.T) {
		text := rapid.String().Draw(rt, "text")
		out := TruncateForEmbedding(text)
		// Invariant 1: output never exceeds the rune limit.
		if n := utf8.RuneCountInString(out); n > max {
			rt.Fatalf("output %q has %d runes, exceeds max %d", out, n, max)
		}
		// Invariant 2: truncation never lengthens the input.
		if utf8.RuneCountInString(out) > utf8.RuneCountInString(text) {
			rt.Fatalf("output %q longer than input %q", out, text)
		}
		// Invariant 3: output is always valid UTF-8 (no mid-rune split).
		if !utf8.ValidString(out) {
			rt.Fatalf("output %q is invalid UTF-8", out)
		}
		// Invariant 4: idempotent — re-truncating a truncated string is a no-op.
		if again := TruncateForEmbedding(out); again != out {
			rt.Fatalf("not idempotent: %q then %q", out, again)
		}
	})
}

// TestCovllmUnmarshalLooseJSONObject covers the code-fence stripping, the
// surround-prose brace extraction fallback, and the exported wrapper.
// Failure mode prevented: a model that wraps JSON in markdown fences or
// prose would otherwise fail every structured-output parse (tags, subtasks).
func TestCovllmUnmarshalLooseJSONObject(t *testing.T) {
	type payload struct {
		A int `json:"a"`
	}
	cases := map[string]struct {
		raw     string
		wantA   int
		wantErr bool
	}{
		// Plain JSON object parses directly.
		"plain object": {raw: `{"a":1}`, wantA: 1},
		// ```json fenced block is stripped before parsing.
		"json fence": {raw: "```json\n{\"a\":2}\n```", wantA: 2},
		// Bare ``` fence (no language tag) is also stripped.
		"bare fence": {raw: "```\n{\"a\":3}\n```", wantA: 3},
		// Surrounding prose: the first {...} block is extracted (fallback branch).
		"prose around object": {raw: `result: {"a":4} done`, wantA: 4},
		// No JSON object at all must error, not silently zero-value.
		"no object": {raw: "no json here", wantErr: true},
	}
	for name, tc := range cases {
		var p payload
		err := unmarshalLooseJSONObject(tc.raw, &p)
		if tc.wantErr {
			if err == nil {
				t.Errorf("%s: expected error for %q, got none", name, tc.raw)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: unexpected error: %v", name, err)
			continue
		}
		if p.A != tc.wantA {
			t.Errorf("%s: A = %d, want %d", name, p.A, tc.wantA)
		}
	}

	// The exported wrapper must delegate identically (covers the wrapper body).
	var p payload
	if err := UnmarshalLooseJSONObject(`{"a":7}`, &p); err != nil || p.A != 7 {
		t.Errorf("exported wrapper: A=%d err=%v, want A=7 nil", p.A, err)
	}
}

// TestCovllmTierNamesAndSorted pins the tier catalog ordering and the sorted
// variant. Failure mode prevented: a renamed/retired tier silently dropping
// out of the list would break every consumer that iterates tiers.
func TestCovllmTierNamesAndSorted(t *testing.T) {
	want := []string{TierSmart, TierMedium, TierSmall, TierTiny}
	if got := TierNames(); !cmp.Equal(got, want) {
		t.Errorf("TierNames() = %v, want %v", got, want)
	}
	// Sorted variant must be the alphabetical ordering of the same set.
	gotSorted := TierNamesSorted()
	// Independently compute the expected alphabetical order.
	expected := append([]string(nil), want...)
	for i := 0; i < len(expected); i++ {
		for j := i + 1; j < len(expected); j++ {
			if expected[j] < expected[i] {
				expected[i], expected[j] = expected[j], expected[i]
			}
		}
	}
	if !cmp.Equal(gotSorted, expected) {
		t.Errorf("TierNamesSorted() = %v, want alphabetical %v", gotSorted, expected)
	}
	// Sorted must contain exactly the same members as TierNames.
	if len(gotSorted) != len(want) {
		t.Errorf("TierNamesSorted() has %d entries, want %d", len(gotSorted), len(want))
	}
}

// TestCovllmFeatureTierConfigOverride covers the config-override branch of
// FeatureTier (a [llm.features] tier binding wins over the built-in default,
// lower-cased). Failure mode prevented: an override that is ignored would
// silently route a feature to the wrong-sized model.
func TestCovllmFeatureTierConfigOverride(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	config.Get().LLM.Features = map[string]config.FeatureConfig{
		"title": {Tier: "SMART"}, // upper-case on purpose: must be lower-cased
	}
	if got := FeatureTier("title"); got != TierSmart {
		t.Errorf("FeatureTier(title) with override = %q, want %q", got, TierSmart)
	}
	// A feature with no override still falls back to its built-in default.
	if got := FeatureTier("subtasks"); got != TierSmart {
		t.Errorf("FeatureTier(subtasks) default = %q, want %q", got, TierSmart)
	}
}

// TestCovllmFeatureModelDefaultFallback covers the last-resort branch of
// FeatureModel: when neither a dedicated model nor a tier model is configured,
// the feature's built-in default model is returned. Failure mode prevented: a
// missing default would yield an empty model string and a backend 404.
func TestCovllmFeatureModelDefaultFallback(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	// Clear the tiny tier's model so the title feature (bound to tiny) has no
	// tier model and must fall back to its built-in default.
	setTierModel(TierTiny, "")
	if got := FeatureModel("title"); got != "granite-4.1-3b-Q4_K_M" {
		t.Errorf("FeatureModel(title) with empty tier model = %q, want built-in default", got)
	}
}

// TestCovllmNewTieredOCRClient covers the OCR tier client factory and pins
// that it binds the ocr feature's resolved base URL and model. Failure mode
// prevented: a factory wired to the wrong feature would send vision requests
// to the wrong model/endpoint.
func TestCovllmNewTieredOCRClient(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	c := NewTieredOCRClient()
	if c == nil {
		t.Fatal("NewTieredOCRClient returned nil")
	}
	if c.Model != FeatureModel("ocr") {
		t.Errorf("OCR client model = %q, want FeatureModel(ocr) = %q", c.Model, FeatureModel("ocr"))
	}
	if c.BaseURL != FeatureBaseURL("ocr") {
		t.Errorf("OCR client baseURL = %q, want FeatureBaseURL(ocr) = %q", c.BaseURL, FeatureBaseURL("ocr"))
	}
}

// TestCovllmJevRetryableErrorUnwrap pins that jevRetryableError unwraps to its
// cause so errors.Is/errors.As classify it correctly. Failure mode prevented:
// a missing Unwrap would hide the retryable nature from errors.As and break
// the retry loop's classification.
func TestCovllmJevRetryableErrorUnwrap(t *testing.T) {
	base := errors.New("rate limited")
	rerr := &jevRetryableError{err: base, retryAfter: 2 * time.Second}
	// errors.Is must see through the wrapper to the cause (exercises Unwrap).
	if !errors.Is(rerr, base) {
		t.Error("errors.Is(jevRetryableError, cause) must be true via Unwrap")
	}
	if rerr.Unwrap() != base {
		t.Error("Unwrap() must return the wrapped cause")
	}
	if rerr.Error() != base.Error() {
		t.Errorf("Error() = %q, want %q", rerr.Error(), base.Error())
	}
	// errors.As must recover the typed wrapper from a wrapped chain.
	wrapped := &jevRetryableError{err: base}
	var target *jevRetryableError
	if !errors.As(wrapped, &target) || target != wrapped {
		t.Error("errors.As must recover *jevRetryableError")
	}
}

// TestCovllmDetectImageMIME covers every magic-byte branch of image type
// detection. Failure mode prevented: a mis-detected MIME would make the vision
// backend reject or misinterpret the uploaded image.
func TestCovllmDetectImageMIME(t *testing.T) {
	cases := map[string]struct {
		data []byte
		want string
	}{
		// Too short to sniff: default fallback.
		"short input": {data: []byte{0x89, 0x50}, want: "image/png"},
		// PNG magic \x89PNG.
		"png": {data: []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A}, want: "image/png"},
		// JPEG magic \xFF\xD8\xFF.
		"jpeg": {data: []byte{0xFF, 0xD8, 0xFF, 0xE0}, want: "image/jpeg"},
		// GIF magic GIF8.
		"gif": {data: []byte{0x47, 0x49, 0x46, 0x38, 0x39, 0x61}, want: "image/gif"},
		// WebP: RIFF....WEBP (12+ bytes).
		"webp": {data: []byte{0x52, 0x49, 0x46, 0x46, 0, 0, 0, 0, 0x57, 0x45, 0x42, 0x50}, want: "image/webp"},
		// RIFF but too short to reach the WEBP tag: not webp.
		"riff too short": {data: []byte{0x52, 0x49, 0x46, 0x46, 0, 0, 0, 0}, want: "image/png"},
		// BMP magic BM.
		"bmp": {data: []byte{0x42, 0x4D, 0, 0}, want: "image/bmp"},
		// Unknown magic: default fallback.
		"unknown": {data: []byte{0x00, 0x01, 0x02, 0x03}, want: "image/png"},
	}
	for name, tc := range cases {
		if got := detectImageMIME(tc.data); got != tc.want {
			t.Errorf("%s: detectImageMIME = %q, want %q", name, got, tc.want)
		}
	}
}

// TestCovllmPreviewJSON pins the log-flooding cap: short input passes through,
// input over 120 runes is truncated on a rune boundary with an ellipsis.
// Failure mode prevented: an uncapped preview would let a hostile backend flood
// logs with a multi-megabyte error body.
func TestCovllmPreviewJSON(t *testing.T) {
	short := `{"error":"small"}`
	if got := previewJSON([]byte(short)); got != short {
		t.Errorf("short preview = %q, want %q", got, short)
	}
	// 200 multi-byte runes must truncate to exactly 120 runes + ellipsis and
	// remain valid UTF-8 (never cut mid-rune).
	long := strings.Repeat("é", 200)
	got := previewJSON([]byte(long))
	if !strings.HasSuffix(got, "…") {
		t.Errorf("long preview must end with ellipsis, got %q", got)
	}
	if n := utf8.RuneCountInString(strings.TrimSuffix(got, "…")); n != 120 {
		t.Errorf("long preview kept %d runes, want 120", n)
	}
	if !utf8.ValidString(got) {
		t.Error("long preview is not valid UTF-8")
	}
}

// TestCovllmContentPartText covers the content-part decoder's error branches.
// Failure mode prevented: a malformed part that is silently skipped would
// drop answer text; one that panics would take down the call.
func TestCovllmContentPartText(t *testing.T) {
	cases := map[string]struct {
		part    string
		want    string
		wantErr bool
	}{
		// Null and empty parts are transparent.
		"null part":  {part: `null`, want: ""},
		"empty part": {part: ``, want: ""},
		// Bare string part yields its text.
		"bare string": {part: `"hello"`, want: "hello"},
		// Object part yields its text field.
		"object text": {part: `{"type":"text","text":"world"}`, want: "world"},
		// Object part without text yields empty (images/refusals contribute nothing).
		"object no text": {part: `{"type":"image_url"}`, want: ""},
		// Unterminated string part must error (not silently drop).
		"bad string": {part: `"unterminated`, wantErr: true},
		// Malformed object part must error.
		"bad object": {part: `{"text":`, wantErr: true},
		// A non-string/non-object part (number) is unsupported and must error.
		"unsupported number": {part: `123`, wantErr: true},
	}
	for name, tc := range cases {
		got, err := contentPartText(json.RawMessage(tc.part))
		if tc.wantErr {
			if err == nil {
				t.Errorf("%s: expected error for part %q, got %q", name, tc.part, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: unexpected error: %v", name, err)
			continue
		}
		if got != tc.want {
			t.Errorf("%s: contentPartText = %q, want %q", name, got, tc.want)
		}
	}
}

// TestCovllmFlexStringErrorBranches covers flexString's decode-error paths.
// Failure mode prevented: a provider sending a malformed content shape would
// either crash the decode or silently produce an empty answer.
func TestCovllmFlexStringErrorBranches(t *testing.T) {
	cases := map[string]struct {
		raw     string
		want    flexString
		wantErr bool
	}{
		// Null and empty are transparent.
		"null":  {raw: `null`, want: ""},
		"empty": {raw: ``, want: ""},
		// Plain string content.
		"plain string": {raw: `"hi"`, want: "hi"},
		// Parts array concatenates text parts.
		"parts array": {raw: `[{"type":"text","text":"a"},{"type":"text","text":"b"}]`, want: "ab"},
		// Unterminated plain string must error.
		"bad string": {raw: `"abc`, wantErr: true},
		// Malformed parts array must error.
		"bad array": {raw: `[invalid]`, wantErr: true},
		// A part that itself fails to decode propagates the error.
		"bad part inside array": {raw: `[123]`, wantErr: true},
		// A scalar that is neither string nor array is unsupported.
		"unsupported scalar": {raw: `true`, wantErr: true},
	}
	for name, tc := range cases {
		var f flexString
		err := f.UnmarshalJSON([]byte(tc.raw))
		if tc.wantErr {
			if err == nil {
				t.Errorf("%s: expected error for %q, got %q", name, tc.raw, f)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: unexpected error: %v", name, err)
			continue
		}
		if f != tc.want {
			t.Errorf("%s: flexString = %q, want %q", name, f, tc.want)
		}
	}
}

// TestCovllmLLMRequestTimeout pins the per-request cap: an unset/非-positive
// configured value falls back to the 600s default, a positive value is honored.
// Failure mode prevented: a zero timeout would let a wedged backend hang a
// worker goroutine forever, defeating the job watchdog.
func TestCovllmLLMRequestTimeout(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)

	config.Get().LLM.RequestTimeoutSec = 0
	if got := llmRequestTimeout(); got != 600*time.Second {
		t.Errorf("llmRequestTimeout with 0 = %v, want 600s default", got)
	}
	config.Get().LLM.RequestTimeoutSec = -3 // negative must also fall back
	if got := llmRequestTimeout(); got != 600*time.Second {
		t.Errorf("llmRequestTimeout with -3 = %v, want 600s default", got)
	}
	config.Get().LLM.RequestTimeoutSec = 42
	if got := llmRequestTimeout(); got != 42*time.Second {
		t.Errorf("llmRequestTimeout with 42 = %v, want 42s", got)
	}
}

// TestCovllmNewLLMHTTPClientTLS covers the tls_insecure branch of the shared
// LLM HTTP client and pins the timeout wiring. Failure mode prevented: a
// self-signed LAN backend would fail TLS verification, or a missing timeout
// would hang workers.
func TestCovllmNewLLMHTTPClientTLS(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)

	// Secure default: base transport is the plain default transport.
	config.Get().LLM.TLSInsecure = false
	secure := newLLMHTTPClient()
	tt, ok := secure.Transport.(*throttledTransport)
	if !ok {
		t.Fatalf("transport is %T, want *throttledTransport", secure.Transport)
	}
	if tr, isTransport := tt.base.(*http.Transport); isTransport && tr.TLSClientConfig != nil && tr.TLSClientConfig.InsecureSkipVerify {
		t.Error("secure client must not skip TLS verification")
	}

	// tls_insecure: base transport carries InsecureSkipVerify.
	config.Get().LLM.TLSInsecure = true
	insecure := newLLMHTTPClient()
	tt2 := insecure.Transport.(*throttledTransport)
	tr2, ok := tt2.base.(*http.Transport)
	if !ok {
		t.Fatalf("insecure base is %T, want *http.Transport", tt2.base)
	}
	if tr2.TLSClientConfig == nil || !tr2.TLSClientConfig.InsecureSkipVerify {
		t.Error("tls_insecure client must set InsecureSkipVerify on the base transport")
	}

	// The client carries the configured per-request timeout.
	config.Get().LLM.RequestTimeoutSec = 7
	if got := newLLMHTTPClient().Timeout; got != 7*time.Second {
		t.Errorf("client timeout = %v, want 7s", got)
	}
}

// TestCovllmNewBatchHTTPClientTLS covers the tls_insecure branch of the batch
// client (which deliberately has no retry transport). Failure mode prevented:
// a batch upload to a self-signed provider endpoint would fail TLS verification.
func TestCovllmNewBatchHTTPClientTLS(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	config.Get().LLM.TLSInsecure = true
	c := newBatchHTTPClient()
	tr, ok := c.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("batch transport is %T, want *http.Transport (no retry wrapper)", c.Transport)
	}
	if tr.TLSClientConfig == nil || !tr.TLSClientConfig.InsecureSkipVerify {
		t.Error("tls_insecure batch client must set InsecureSkipVerify")
	}
}

// TestCovllmNewGuardedBaseTransportTLS covers the tls_insecure branch of the
// SSRF-guarded base transport. Failure mode prevented: a note-sourced provider
// URL with a self-signed cert would fail even when the operator opted in.
func TestCovllmNewGuardedBaseTransportTLS(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	config.Get().LLM.TLSInsecure = true
	tr := newGuardedBaseTransport()
	if tr.TLSClientConfig == nil || !tr.TLSClientConfig.InsecureSkipVerify {
		t.Error("guarded transport with tls_insecure must set InsecureSkipVerify")
	}
	// The guarded transport must install a dialer with the SSRF Control hook.
	if tr.DialContext == nil {
		t.Error("guarded transport must install a custom DialContext")
	}
}

// TestCovllmGuardControl exercises the SSRF dial guard's Control hook
// directly across its branches. Failure mode prevented: a guard that mis-parses
// the dial address would either refuse legitimate public providers or allow a
// private-addr SSRF.
func TestCovllmGuardControl(t *testing.T) {
	setAllowPrivateHosts(t, false)

	cases := map[string]struct {
		address string
		wantErr bool
	}{
		// No port: SplitHostPort fails → defensive allow (the dialer always
		// passes host:port, so this is unreachable in practice).
		"missing port defensively allowed": {address: "just-a-host", wantErr: false},
		// Unparseable host IP → refused.
		"unparseable host refused": {address: "not-an-ip:8080", wantErr: true},
		// Loopback → refused (non-public).
		"loopback refused": {address: "127.0.0.1:80", wantErr: true},
		// RFC1918 private → refused.
		"private refused": {address: "192.168.1.5:443", wantErr: true},
		// CGNAT/Tailscale space → refused.
		"cgnat refused": {address: "100.64.0.1:443", wantErr: true},
		// Public IP → allowed.
		"public allowed": {address: "8.8.8.8:443", wantErr: false},
		// Public IPv6 → allowed.
		"public ipv6 allowed": {address: "[2606:4700:4700::1111]:443", wantErr: false},
	}
	for name, tc := range cases {
		err := guardControl("tcp", tc.address, nil)
		if tc.wantErr && err == nil {
			t.Errorf("%s: guardControl(%q) = nil, want refusal", name, tc.address)
		}
		if !tc.wantErr && err != nil {
			t.Errorf("%s: guardControl(%q) = %v, want allow", name, tc.address, err)
		}
	}

	// Escape hatch: everything is allowed when AllowPrivateHosts is set.
	setAllowPrivateHosts(t, true)
	if err := guardControl("tcp", "127.0.0.1:80", nil); err != nil {
		t.Errorf("escape hatch must allow loopback, got %v", err)
	}
}

// TestCovllmShutdownBackendDirect calls shutdownBackend directly across its
// branches: default endpoint when unconfigured, nil injected client, network
// failure, non-2xx status, and an unparseable base URL. Failure mode prevented:
// the idle-stop bookkeeping must never hang or panic regardless of backend
// behavior.
func TestCovllmShutdownBackendDirect(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)

	// Default endpoint branch: empty configured endpoint falls back to
	// "/backend/shutdown".
	config.Get().LLM.BackendStopEndpoint = ""
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	if err := shutdownBackend(srv.URL, "m", srv.Client()); err != nil {
		t.Fatalf("shutdownBackend ok: %v", err)
	}
	if gotPath != "/backend/shutdown" {
		t.Errorf("default endpoint path = %q, want /backend/shutdown", gotPath)
	}

	// Nil injected client: falls back to a bounded default client.
	if err := shutdownBackend(srv.URL, "m", nil); err != nil {
		t.Errorf("shutdownBackend with nil client: %v", err)
	}

	// Non-2xx status must surface an error.
	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("boom"))
	}))
	t.Cleanup(errSrv.Close)
	if err := shutdownBackend(errSrv.URL, "m", errSrv.Client()); err == nil {
		t.Error("shutdownBackend on HTTP 500 must return an error")
	}

	// Network failure (server already closed) must surface an error, not hang.
	deadSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	deadURL := deadSrv.URL
	deadSrv.Close()
	if err := shutdownBackend(deadURL, "m", &http.Client{Timeout: 2 * time.Second}); err == nil {
		t.Error("shutdownBackend to a closed server must return an error")
	}

	// Unparseable base URL must surface a request-construction error.
	if err := shutdownBackend("://bad-url", "m", srv.Client()); err == nil {
		t.Error("shutdownBackend with bad base URL must return an error")
	}
}

// TestCovllmBeginBackendUseNonLease covers the free function's branch for a
// client that does not implement backendLeaseClient (e.g. JevClient, which
// deliberately opts out). Failure mode prevented: a nil-function release would
// panic every caller that defers release().
func TestCovllmBeginBackendUseNonLease(t *testing.T) {
	// A plain struct does not implement backendLeaseClient.
	release := BeginBackendUse(struct{}{})
	if release == nil {
		t.Fatal("BeginBackendUse must return a non-nil release for non-lease clients")
	}
	release() // must be a safe no-op

	// JevClient deliberately does not implement backendLeaseClient.
	jc := &JevClient{BaseURL: "http://example.com", Model: "jev"}
	rel2 := BeginBackendUse(jc)
	if rel2 == nil {
		t.Fatal("BeginBackendUse(JevClient) must return a non-nil no-op release")
	}
	rel2()
}

// TestCovllmBackendBeginEmptyAndStopError covers backendUseRegistry.begin's
// empty-input guard and the idle-stop error-logging path, using a private
// registry instance so the shared global state is untouched. Failure mode
// prevented: an empty base URL/model would key the registry on "" and a failing
// shutdown would either panic or be silently swallowed.
func TestCovllmBackendBeginEmptyAndStopError(t *testing.T) {
	config.Reset()
	t.Cleanup(config.Reset)
	config.Get().LLM.StopBackendOnIdle = true
	config.Get().LLM.StopDelayMS = 0 // synchronous stop on final release

	var reg backendUseRegistry

	// Empty base URL → no-op release (guard branch).
	if rel := reg.begin("", "model", nil); rel == nil {
		t.Error("begin with empty baseURL must return a non-nil no-op")
	} else {
		rel()
	}
	// Whitespace-only base URL trims to empty → no-op.
	if rel := reg.begin("   ", "model", nil); rel == nil {
		t.Error("begin with blank baseURL must return a non-nil no-op")
	} else {
		rel()
	}
	// Empty model → no-op release (guard branch).
	if rel := reg.begin("http://example.com", "", nil); rel == nil {
		t.Error("begin with empty model must return a non-nil no-op")
	} else {
		rel()
	}

	// Idle-stop failure path: a backend that 500s on shutdown must not panic;
	// the error is logged (covers the stop() error branch).
	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(errSrv.Close)
	release := reg.begin(errSrv.URL, "failing-model", errSrv.Client())
	release() // synchronously attempts the stop, which errors and is logged
}

// TestCovllmThinkSplitterExpectGt covers the incremental think-tag splitter's
// boundary case where a tag's closing ">" arrives alone in the next chunk.
// Failure mode prevented: a ">" leaking into the answer text, or a tag
// straddling chunks corrupting the thinking/answer split.
func TestCovllmThinkSplitterExpectGt(t *testing.T) {
	var ts thinkSplitter
	// Chunk ends exactly at "<think" with no ">": the tag matches, "hello" is
	// emitted as content, and the splitter arms expectGt for the next chunk.
	th, co := ts.feed("hello<think")
	if th != "" || co != "hello" {
		t.Errorf("feed(hello<think) = (%q,%q), want (\"\",\"hello\")", th, co)
	}
	// The ">" arrives alone: it is consumed and yields no output (the branch
	// that returns early when nothing remains after consuming ">").
	th, co = ts.feed(">")
	if th != "" || co != "" {
		t.Errorf("feed(>) = (%q,%q), want (\"\",\"\")", th, co)
	}
	// Subsequent text is thinking until the close tag, then answer text.
	th, co = ts.feed("reasoning</think>answer")
	if th != "reasoning" || co != "answer" {
		t.Errorf("feed(reasoning</think>answer) = (%q,%q), want (\"reasoning\",\"answer\")", th, co)
	}
}

// TestCovllmThinkSplitterFlushHeldBack covers flush() emitting a trailing
// partial tag that was held back across chunks. Failure mode prevented: a
// stream ending mid-tag would silently drop the held-back text.
func TestCovllmThinkSplitterFlushHeldBack(t *testing.T) {
	var ts thinkSplitter
	th, co := ts.feed("abc<thi") // "<thi" is a partial open tag, held back
	if th != "" || co != "abc" {
		t.Errorf("feed(abc<thi) = (%q,%q), want (\"\",\"abc\")", th, co)
	}
	// Flush emits the held-back partial tag as content (not inside a think block).
	th, co = ts.flush()
	if th != "" || co != "<thi" {
		t.Errorf("flush() = (%q,%q), want (\"\",\"<thi\")", th, co)
	}
}

// TestCovllmIsPublicIPAddrs adds a few address-class edge cases beyond the
// existing table, guarding the CGNAT boundary and IPv6 unique-local space.
// Failure mode prevented: an off-by-one CIDR boundary would let a Tailscale
// (100.64/10) address through the SSRF guard.
func TestCovllmIsPublicIPAddrs(t *testing.T) {
	cases := map[string]bool{
		"100.63.255.255": true,  // just below CGNAT — public
		"100.64.0.0":     false, // CGNAT network address — refused
		"100.128.0.0":    true,  // just above CGNAT (/10 ends at 100.127.255.255) — public
		"fd00::1":        false, // IPv6 ULA — refused
		"2001:db8::1":    true,  // documentation range — public
	}
	for addr, want := range cases {
		ip := net.ParseIP(addr)
		if ip == nil {
			t.Fatalf("ParseIP(%q) failed", addr)
		}
		if got := IsPublicIP(ip); got != want {
			t.Errorf("IsPublicIP(%s) = %v, want %v", addr, got, want)
		}
	}
}
