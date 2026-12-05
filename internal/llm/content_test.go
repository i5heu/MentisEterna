package llm

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"pgregory.net/rapid"
)

// decodeFlex is the black-box probe for flexString: it decodes one raw JSON
// content value exactly the way chatCompletionResponse/chatStreamChunk do.
func decodeFlex(t *testing.T, raw string) (flexString, error) {
	t.Helper()
	var f flexString
	err := json.Unmarshal([]byte(raw), &f)
	return f, err
}

func TestFlexStringUnmarshalJSON(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		raw     string
		want    string
		wantErr bool
	}{
		// The majority wire shape: a plain string. Guards against the
		// flexible decoder mangling the path every existing provider uses.
		"plain string": {raw: `"hello world"`, want: "hello world"},
		// Empty content must decode to "", never error — the rest of the
		// pipeline treats empty replies as a backend problem, not a decode crash.
		"empty string": {raw: `""`, want: ""},
		// Backends send null content for tool-call-only or refused replies;
		// failing here would kill calls that legitimately carry no text.
		"json null": {raw: `null`, want: ""},
		// Degenerate array form: no parts, no text — must be "", not an error.
		"empty parts array": {raw: `[]`, want: ""},
		// The exact shape from the bug report (z-ai GLM via OpenRouter): a
		// plain text reply arriving as a single content part. Previously
		// failed the whole call with "cannot unmarshal array into … of
		// type string".
		"single text part": {raw: `[{"type":"text","text":"Hello world"}]`, want: "Hello world"},
		// Multiple text parts concatenate in wire order — the joined text
		// is the reply the caller expects.
		"multiple text parts": {raw: `[{"type":"text","text":"F: "},{"type":"text","text":"what changed"}]`, want: "F: what changed"},
		// Some gateways emit bare strings as array elements; dropping them
		// would silently lose reply text.
		"bare string elements": {raw: `["one ","two"]`, want: "one two"},
		// Untyped objects with a text field are accepted: strictness here
		// would reject providers that omit the type tag.
		"untyped object part": {raw: `[{"text":"note"}]`, want: "note"},
		// Non-text parts (image_url, refusal) carry no text field and must
		// contribute nothing — neither content nor a decode error.
		"non-text parts contribute nothing": {
			raw:  `[{"type":"image_url","image_url":{"url":"https://x"}},{"type":"refusal","refusal":"no"},{"type":"text","text":"ok"}]`,
			want: "ok",
		},
		// Null array elements are transparent padding some providers emit.
		"null element in parts array": {raw: `[null,"x"]`, want: "x"},
		// A part object without a text field is legal (e.g. empty tool
		// placeholders) and yields "".
		"object part without text": {raw: `[{}]`, want: ""},
		// JSON escapes inside part text must round-trip through the stdlib
		// decoder — hand-rolled string handling would corrupt them.
		"escaped unicode in part": {raw: `[{"type":"text","text":"a\"b\u00e9\n"}]`, want: "a\"bé\n"},
		// Unknown top-level shapes must fail loudly: silently coercing them
		// to "" would mask provider contract breaks as empty answers.
		"number is an error":  {raw: `42`, wantErr: true},
		"boolean is an error": {raw: `true`, wantErr: true},
		// Message content is never an object on the OpenAI wire; treating
		// one as text-by-decimal or similar would be a silent data loss.
		"top-level object is an error": {raw: `{"text":"x"}`, wantErr: true},
		// Malformed JSON must error, not panic or half-decode.
		"malformed array is an error": {raw: `[{"type":"text"`, wantErr: true},
		// Non-string, non-object part elements are a provider contract
		// break and must surface as an error.
		"number part is an error": {raw: `[42]`, wantErr: true},
	}
	for name, tc := range cases {
		tc := tc
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := decodeFlex(t, tc.raw)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("decode %s: expected an error, got %q", tc.raw, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("decode %s: %v", tc.raw, err)
			}
			if diff := cmp.Diff(tc.want, string(got)); diff != "" {
				t.Errorf("decode %s: mismatch (-want +got):\n%s", tc.raw, diff)
			}
		})
	}
}

// Property: the plain-string majority path is lossless for arbitrary
// unicode — a custom decoder that mishandles JSON escaping would fail here.
func TestFlexStringStringRoundtripProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		s := rapid.String().Draw(rt, "s")
		quoted, err := json.Marshal(s)
		if err != nil {
			rt.Fatalf("marshal: %v", err)
		}
		got, err := decodeFlex(t, string(quoted))
		if err != nil {
			rt.Fatalf("decode %s: %v", quoted, err)
		}
		if got != flexString(s) {
			rt.Fatalf("roundtrip corrupted %q into %q", s, got)
		}
	})
}

// Property: an array of text parts decodes to the exact in-order
// concatenation of the parts' texts, for any number of parts.
func TestFlexStringPartsConcatProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		parts := rapid.SliceOf(rapid.String()).Draw(rt, "parts")
		raw := "["
		for i, p := range parts {
			if i > 0 {
				raw += ","
			}
			raw += fmt.Sprintf(`{"type":"text","text":%s}`, mustJSON(rt, p))
		}
		raw += "]"
		got, err := decodeFlex(t, raw)
		if err != nil {
			rt.Fatalf("decode: %v", err)
		}
		if want := strings.Join(parts, ""); got != flexString(want) {
			rt.Fatalf("parts %q decoded to %q, want %q", parts, got, want)
		}
	})
}

// Property: null elements inside a parts array are transparent — inserting
// them must never change the decoded text. Guards against special-cased or
// off-by-one part handling.
func TestFlexStringNullTransparencyProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		a := rapid.String().Draw(rt, "a")
		b := rapid.String().Draw(rt, "b")
		raw := fmt.Sprintf(`[{"type":"text","text":%s},null,{"type":"text","text":%s}]`,
			mustJSON(rt, a), mustJSON(rt, b))
		got, err := decodeFlex(t, raw)
		if err != nil {
			rt.Fatalf("decode: %v", err)
		}
		if got != flexString(a+b) {
			rt.Fatalf("null broke transparency: %q != %q", got, a+b)
		}
	})
}

// Property: the two legal wire shapes are equivalent — a single text part
// and the plain string carrying the same text must decode identically.
// This is exactly the equivalence the bug report violated.
func TestFlexStringShapesEquivalentProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		s := rapid.String().Draw(rt, "s")
		plain, err := decodeFlex(t, string(mustJSON(rt, s)))
		if err != nil {
			rt.Fatalf("decode plain: %v", err)
		}
		wrapped, err := decodeFlex(t, fmt.Sprintf(`[{"type":"text","text":%s}]`, mustJSON(rt, s)))
		if err != nil {
			rt.Fatalf("decode wrapped: %v", err)
		}
		if plain != wrapped {
			rt.Fatalf("shapes disagree: plain %q vs wrapped %q", plain, wrapped)
		}
	})
}

func mustJSON(rt *rapid.T, v any) string {
	rt.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		rt.Fatalf("marshal %v: %v", v, err)
	}
	return string(b)
}

// TestCompleteContentPartsArray reproduces the reported failure end to end:
// a non-streaming completion whose reply arrives as a content-parts array
// (z-ai GLM via OpenRouter) previously died with
// `decode response: json: cannot unmarshal array into … content of type
// string`. The full reply text and the usage block must come through.
func TestCompleteContentPartsArray(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read request body: %v", err)
		}
		var req chatCompletionRequest
		if err := json.Unmarshal(body, &req); err != nil {
			t.Errorf("request is not valid JSON: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":[{"type":"text","text":"F: "},{"type":"text","text":"what changed"}]}}],`+
			`"usage":{"prompt_tokens":11,"completion_tokens":7,"total_tokens":18}}`)
	}))
	t.Cleanup(srv.Close)

	client := &ChatClient{BaseURL: srv.URL, Model: "zai-glm-5-3-flash", http: srv.Client()}
	got, err := client.Complete([]ChatMessage{{Role: "user", Content: "summarize"}})
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if want := "F: what changed"; got != want {
		t.Errorf("Complete reply = %q, want %q", got, want)
	}
}

// TestCompleteStreamContentPartsArray: the same provider quirk on the
// streaming path — array delta content used to be silently dropped by the
// frame reader's error tolerance, producing an empty archive-chat answer
// with no error anywhere.
func TestCompleteStreamContentPartsArray(t *testing.T) {
	frames := []string{
		`data: {"choices":[{"delta":{"content":[{"type":"text","text":"Answer "}]}}]}` + "\n\n",
		`data: {"choices":[{"delta":{"content":[{"type":"text","text":"part two."}]}}]}` + "\n\n",
		"data: [DONE]\n\n",
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		for _, f := range frames {
			_, _ = fmt.Fprint(w, f)
			flusher.Flush()
		}
	}))
	t.Cleanup(srv.Close)

	client := &ChatClient{BaseURL: srv.URL, Model: "zai-glm-5-3-flash", http: srv.Client()}
	var deltas []ChatDelta
	answer, _, err := client.CompleteStream([]ChatMessage{{Role: "user", Content: "q"}}, func(d ChatDelta) error {
		deltas = append(deltas, d)
		return nil
	})
	if err != nil {
		t.Fatalf("CompleteStream: %v", err)
	}
	if want := "Answer part two."; answer != want {
		t.Errorf("streamed answer = %q, want %q", answer, want)
	}
	var contents []string
	for _, d := range deltas {
		if d.Content != "" {
			contents = append(contents, d.Content)
		}
	}
	if diff := cmp.Diff([]string{"Answer ", "part two."}, contents); diff != "" {
		t.Errorf("content deltas mismatch (-want +got):\n%s", diff)
	}
}
