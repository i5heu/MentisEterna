package mcp

// Coverage top-up tests for internal/mcp: the error-type Error() methods, the
// duplicate-tool panic, the Tools() accessor, a request-shape parse error, the
// toolResultContent branches, and trimJSONSpace. Helpers carry the covmcp
// prefix to avoid colliding with other agents' files.

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
)

// TestCovmcpErrorMethods pins that InvalidParamsError and PublicError report
// their Message through Error() (so errors.Is/As and %v formatting work).
// Failure mode prevented: an Error() that returned a zero value would make
// these typed errors invisible in logs and error chains.
func TestCovmcpErrorMethods(t *testing.T) {
	invalid := InvalidParamsf("bad input %d", 7)
	var ip *InvalidParamsError
	if !errors.As(invalid, &ip) {
		t.Fatal("InvalidParamsf must build an *InvalidParamsError")
	}
	if ip.Error() != "bad input 7" {
		t.Errorf("InvalidParamsError.Error() = %q, want %q", ip.Error(), "bad input 7")
	}

	pub := Publicf("no such item %d", 42)
	var pe *PublicError
	if !errors.As(pub, &pe) {
		t.Fatal("Publicf must build a *PublicError")
	}
	if pe.Error() != "no such item 42" {
		t.Errorf("PublicError.Error() = %q, want %q", pe.Error(), "no such item 42")
	}
}

// TestCovmcpAddToolDuplicatePanics pins that registering a duplicate tool name
// panics (a programming error the caller must fix). Failure mode prevented: a
// silent duplicate would make tools/call dispatch ambiguous.
func TestCovmcpAddToolDuplicatePanics(t *testing.T) {
	reg := NewServer("s", "1")
	def := ToolDefinition{Tool: Tool{Name: "dup", InputSchema: json.RawMessage(`{}`)}}
	reg.AddTool(def)
	defer func() {
		if r := recover(); r == nil {
			t.Error("duplicate AddTool must panic")
		} else if !strings.Contains(r.(string), "dup") {
			t.Errorf("panic = %v, want it to name the duplicate tool", r)
		}
	}()
	reg.AddTool(def) // duplicate name → must panic
}

// TestCovmcpToolsReturnsDeclarations pins that Tools() returns the registered
// declarations in registration order (a copy, not the internal slice).
// Failure mode prevented: an accessor that returned the internal slice would
// let callers mutate the registry behind the server's back.
func TestCovmcpToolsReturnsDeclarations(t *testing.T) {
	reg := NewServer("s", "1")
	reg.AddTool(ToolDefinition{Tool: Tool{Name: "alpha", Description: "first", InputSchema: json.RawMessage(`{"type":"object"}`)}})
	reg.AddTool(ToolDefinition{Tool: Tool{Name: "beta", Description: "second", InputSchema: json.RawMessage(`{"type":"object"}`)}})

	tools := reg.Tools()
	gotNames := []string{tools[0].Name, tools[1].Name}
	if want := []string{"alpha", "beta"}; !cmp.Equal(gotNames, want) {
		t.Errorf("Tools() names = %v, want %v (registration order)", gotNames, want)
	}
	if len(tools) != 2 {
		t.Fatalf("Tools() returned %d tools, want 2", len(tools))
	}
	if tools[0].Description != "first" || len(tools[0].InputSchema) == 0 {
		t.Errorf("Tools()[0] = %+v, want description+schema preserved", tools[0])
	}
	// Mutating the returned slice must not affect a subsequent call.
	tools[0].Name = "clobbered"
	if again := reg.Tools(); again[0].Name != "alpha" {
		t.Error("Tools() must return a copy; mutation leaked into the registry")
	}
}

// TestCovmcpHandleMethodTypeMismatch covers the branch where the body is valid
// JSON but cannot decode into the Request struct (a non-string method).
// Failure mode prevented: a malformed-but-parseable request must be answered
// with a JSON-RPC parse error, not a zero-method dispatch or a panic.
func TestCovmcpHandleMethodTypeMismatch(t *testing.T) {
	reg := NewServer("s", "1")
	// "method" is a number → json.Unmarshal into Request fails.
	body := []byte(`{"jsonrpc":"2.0","id":1,"method":123}`)
	resp, respond := reg.Handle(context.Background(), body)
	if !respond {
		t.Fatal("a type-mismatched request must still be answered")
	}
	if resp.Error == nil || resp.Error.Code != CodeParseError {
		t.Errorf("error = %+v, want code %d (parse error)", resp.Error, CodeParseError)
	}
}

// TestCovmcpToolResultContentBranches covers toolResultContent's nil,
// CallToolResult-passthrough, and marshal-failure branches. Failure mode
// prevented: a handler returning nil or a structured result must produce a
// well-formed content block, and an unmarshalable result must become an
// in-band error rather than crashing the dispatch.
func TestCovmcpToolResultContentBranches(t *testing.T) {
	// nil result → default "OK" text.
	if got := toolResultContent(nil); len(got.Content) != 1 || got.Content[0].Text != "OK" || got.IsError {
		t.Errorf("toolResultContent(nil) = %+v, want a single OK text block", got)
	}

	// A CallToolResult passes through verbatim (not re-wrapped).
	want := CallToolResult{Content: []Content{{Type: "text", Text: "raw"}}, IsError: true}
	if got := toolResultContent(want); !cmp.Equal(got, want) {
		t.Errorf("toolResultContent(CallToolResult) = %+v, want passthrough %+v", got, want)
	}

	// An unmarshalable result (a func) becomes an in-band encode error.
	got := toolResultContent(func() {})
	if !got.IsError {
		t.Errorf("toolResultContent(func) = %+v, want isError", got)
	}
	if len(got.Content) != 1 || !strings.Contains(got.Content[0].Text, "encode tool result") {
		t.Errorf("toolResultContent(func) content = %+v, want an encode-error message", got.Content)
	}
}

// TestCovmcpTrimJSONSpace pins that trimJSONSpace strips only LEADING JSON
// whitespace (space/tab/CR/LF) and leaves trailing whitespace intact.
// Failure mode prevented: over-trimming could corrupt a string id that
// legitimately ends in whitespace, and under-trimming would misclassify a
// whitespace-padded "null" id as a real request id.
func TestCovmcpTrimJSONSpace(t *testing.T) {
	cases := map[string]struct {
		in   string
		want string
	}{
		// Each leading whitespace byte is stripped.
		"leading space": {in: " x", want: "x"},
		"leading tab":   {in: "\tx", want: "x"},
		"leading CR":    {in: "\rx", want: "x"},
		"leading LF":    {in: "\nx", want: "x"},
		// A mix of all four is fully stripped.
		"leading mix": {in: " \t\r\nx", want: "x"},
		// No leading whitespace: unchanged.
		"no whitespace": {in: "x", want: "x"},
		// Empty input stays empty.
		"empty": {in: "", want: ""},
		// All-whitespace reduces to empty.
		"all whitespace": {in: "  \t\n", want: ""},
		// Trailing whitespace is NOT stripped (leading-only contract).
		"trailing kept": {in: "x  ", want: "x  "},
		// A whitespace-padded null is recognized after trimming.
		"padded null": {in: "  null", want: "null"},
	}
	for name, tc := range cases {
		if got := string(trimJSONSpace(json.RawMessage(tc.in))); got != tc.want {
			t.Errorf("%s: trimJSONSpace(%q) = %q, want %q", name, tc.in, got, tc.want)
		}
	}

	// isNotification trims leading whitespace before comparing to "null", so a
	// leading-padded null id is a notification while a numeric id is not.
	// (json.RawMessage from the decoder is already compact, so only leading
	// padding is realistic; trailing whitespace is deliberately not trimmed.)
	if !isNotification(json.RawMessage("  null")) {
		t.Error("isNotification must treat a leading-padded null id as a notification")
	}
	if !isNotification(json.RawMessage("null")) {
		t.Error("isNotification must treat a null id as a notification")
	}
	if isNotification(json.RawMessage(" 7 ")) {
		t.Error("isNotification must treat a numeric id as a real request")
	}
	if !isNotification(json.RawMessage("")) {
		t.Error("isNotification must treat an absent id as a notification")
	}
}
