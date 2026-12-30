package server

// Bidirectional route/OpenAPI conformance tests.
//
// The production route catalog (Server.routeCatalog in routes.go) is the
// single source of truth for registration: routes() registers exactly this
// catalog. These tests enumerate the same catalog and compare it against
// docs/openapi.json in both directions, so a registered-but-undocumented
// route and a documented-but-unregistered operation are both caught.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"

	_ "github.com/i5heu/MentisEterna/pkg/notetype/builtins" // register note-type plugins (task actions)
)

// nonOpenAPIRoutes is the explicit allowlist of registered routes that are
// intentionally not OpenAPI operations. Keep this list tiny: every entry
// must justify why the route cannot be documented as an HTTP operation.
var nonOpenAPIRoutes = map[string]string{
	"GET /ws": "websocket live-event transport (RFC 6455 upgrade), not an HTTP request/response operation",
}

// dynamicPatterns are the genuine subtree/dynamic mux patterns whose entries
// legitimately document paths below the registered pattern. Every other
// group must document each entry at exactly its registered pattern
// (group.pattern == entry.path), which catches pattern-vs-document drift.
var dynamicPatterns = map[string]bool{
	"/notes/": true,
	"/files/": true,
	"/jobs/":  true,
	"/file/":  true,
}

// canonicalSecurity normalizes an OpenAPI security requirement array into a
// canonical string: schemes within one requirement object (AND) are sorted
// and joined with "&", and the requirement objects (OR alternatives) are
// sorted and joined with "|". The boolean reports whether the security key
// was present at all (absent = inherit the document-wide security; present
// but empty = an explicit "security": [], i.e. no credentials).
func canonicalSecurity(raw json.RawMessage) (canonical string, present bool) {
	if len(raw) == 0 {
		return "", false
	}
	var requirements []map[string][]string
	if err := json.Unmarshal(raw, &requirements); err != nil {
		return "invalid:" + err.Error(), true
	}
	var alternatives []string
	for _, requirement := range requirements {
		var schemes []string
		for scheme := range requirement {
			schemes = append(schemes, scheme)
		}
		sort.Strings(schemes)
		alternatives = append(alternatives, strings.Join(schemes, "&"))
	}
	sort.Strings(alternatives)
	return strings.Join(alternatives, "|"), true
}

// canonicalAlternatives renders a catalog group's declared security
// alternatives (OR-ed scheme names) in the same canonical form as
// canonicalSecurity.
func canonicalAlternatives(alternatives []string) string {
	sorted := append([]string{}, alternatives...)
	sort.Strings(sorted)
	return strings.Join(sorted, "|")
}

func TestRouteCatalogMatchesOpenAPI(t *testing.T) {
	doc := loadOpenAPIDocument(t)
	documented := documentOperations(doc)
	globalCanonical, globalPresent := canonicalSecurity(doc.Security)
	if !globalPresent || globalCanonical == "" {
		t.Fatalf("openapi.json has no document-wide security requirement to inherit: %s", string(doc.Security))
	}
	s := newTestServer(t)
	groups := s.routeCatalog()

	seenPatterns := map[string]bool{}
	seenOperations := map[openAPIOperationKey]bool{}
	seenOperationIDs := map[string]bool{}
	seenAllowlist := map[string]bool{}

	// Forward direction: every registered operation must be documented.
	for _, group := range groups {
		if seenPatterns[group.pattern] {
			t.Errorf("duplicate route pattern %q", group.pattern)
		}
		seenPatterns[group.pattern] = true
		for _, entry := range group.entries {
			if entry.internal {
				// Internal dispatch plumbing must not smuggle an
				// undocumented operation past the conformance check.
				if entry.path != "" || entry.operationID != "" {
					t.Errorf("internal entry on %q carries path %q / operationID %q; internal entries must not describe operations",
						group.pattern, entry.path, entry.operationID)
				}
				continue
			}
			if entry.path == "" {
				allowKey := entry.method + " " + group.pattern
				if _, ok := nonOpenAPIRoutes[allowKey]; !ok {
					t.Errorf("registered route %s %s is neither documented in openapi.json nor in the nonOpenAPIRoutes allowlist",
						entry.method, group.pattern)
					continue
				}
				seenAllowlist[allowKey] = true
				continue
			}
			key := openAPIOperationKey{method: entry.method, path: entry.path}
			if entry.method == "" {
				t.Errorf("catalog entry for %s has no method", entry.path)
				continue
			}
			if entry.operationID == "" {
				t.Errorf("catalog entry %s %s has no operationID", entry.method, entry.path)
			}
			if seenOperations[key] {
				t.Errorf("duplicate catalog operation %s %s", entry.method, entry.path)
			}
			seenOperations[key] = true
			if entry.operationID != "" {
				if seenOperationIDs[entry.operationID] {
					t.Errorf("duplicate operationID %q", entry.operationID)
				}
				seenOperationIDs[entry.operationID] = true
			}
			op, ok := documented[key]
			if !ok {
				t.Errorf("registered route is not documented: %s %s (operationID %q)",
					entry.method, entry.path, entry.operationID)
				continue
			}
			if op.OperationID != entry.operationID {
				t.Errorf("operationId drift for %s %s: catalog %q, openapi.json %q",
					entry.method, entry.path, entry.operationID, op.OperationID)
			}
			// Pattern-vs-document drift: outside the genuine subtree/dynamic
			// patterns, the registered mux pattern must equal the documented
			// path template.
			if !dynamicPatterns[group.pattern] && entry.path != group.pattern {
				t.Errorf("pattern-vs-document drift: group registers pattern %q but documents entry path %q",
					group.pattern, entry.path)
			}
			// Auth conformance, compared structurally: the operation's
			// effective security (its own requirement array, or the
			// document-wide one when absent) must equal the alternatives the
			// catalog declares for the group.
			opCanonical, opPresent := canonicalSecurity(op.Security)
			effective := opCanonical
			if !opPresent {
				effective = globalCanonical
			}
			switch {
			case group.security == nil:
				// Inherit the document-wide session security.
				if effective != globalCanonical {
					t.Errorf("auth modeling drift for %s %s: effective documented security %q, want the document-wide %q",
						entry.method, entry.path, effective, globalCanonical)
				}
			case len(group.security) == 0:
				// No credentials: must be an explicit empty security array,
				// not an inherited or named requirement.
				if !opPresent || opCanonical != "" {
					t.Errorf("auth modeling drift for %s %s: catalog declares no credentials, documented security present=%v canonical %q",
						entry.method, entry.path, opPresent, opCanonical)
				}
			default:
				want := canonicalAlternatives(group.security)
				if effective != want {
					t.Errorf("auth modeling drift for %s %s: effective documented security %q, catalog declares alternatives %q",
						entry.method, entry.path, effective, want)
				}
			}
			// Every scheme the catalog declares must exist in the document.
			for _, scheme := range group.security {
				if _, ok := doc.Components.SecuritySchemes[scheme]; !ok {
					t.Errorf("catalog declares security scheme %q for %s but openapi.json components.securitySchemes lacks it",
						scheme, group.pattern)
				}
			}
		}
	}

	// Reverse direction: every documented operation must be registered.
	var undocumented []string
	for key, op := range documented {
		if !seenOperations[key] {
			undocumented = append(undocumented, fmt.Sprintf("%s %s (operationID %q)", key.method, key.path, op.OperationID))
		}
	}
	sort.Strings(undocumented)
	for _, problem := range undocumented {
		t.Errorf("documented operation has no production route: %s", problem)
	}

	// The allowlist must not grow stale: every entry must match a real
	// registered route that carries no OpenAPI path.
	for allowKey := range nonOpenAPIRoutes {
		if !seenAllowlist[allowKey] {
			t.Errorf("nonOpenAPIRoutes allowlist entry %q matches no registered route", allowKey)
		}
	}
}

// TestRoutesMuxRegistration builds the production muxes so that http.ServeMux
// registration conflicts (conflicting patterns panic) are exercised by the
// test suite, not just at server start.
func TestRoutesMuxRegistration(t *testing.T) {
	s := newTestServer(t)
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("routes()/handler() panicked (ServeMux registration conflict): %v", r)
		}
	}()
	_ = s.routes()
	_ = s.handler()
}

// TestRouteAuthBoundaries probes the authentication boundaries of the
// token-authenticated and session-protected routes through the full
// production handler (s.handler(), middleware included). Tokens are configured
// explicitly so the results are deterministic and independent of the
// environment. Each negative probe is paired with a positive control so a
// protected->public flip (or vice versa) fails the test.
func TestRouteAuthBoundaries(t *testing.T) {
	s := newTestServer(t)
	token := createTestSession(t, s)
	s.ingestToken = "boundary-ingest-token"
	s.mcpToken = "boundary-mcp-token"
	handler := s.handler()

	do := func(method, path, body, bearer string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w
	}

	cases := []struct {
		name             string
		method           string
		path             string
		body             string
		bearer           string
		wantStatus       int
		wantBodyContains string
	}{
		{
			// /ingest/token is session-protected: no session must be 401.
			// A protected->public flip on this route fails here.
			name:       "ingest token without session is 401",
			method:     http.MethodGet,
			path:       "/ingest/token",
			wantStatus: http.StatusUnauthorized,
		},
		{
			// Positive control: a valid session reaches the handler and
			// gets the token shape.
			name:             "ingest token with session is 200",
			method:           http.MethodGet,
			path:             "/ingest/token",
			bearer:           token,
			wantStatus:       http.StatusOK,
			wantBodyContains: `"token":"boundary-ingest-token"`,
		},
		{
			// /ingest/web accepts ONLY the ingest token: no credential.
			name:       "ingest web without token is 401",
			method:     http.MethodPost,
			path:       "/ingest/web",
			body:       `{}`,
			wantStatus: http.StatusUnauthorized,
		},
		{
			// A wrong ingest token is rejected (not a session fallback).
			name:       "ingest web with wrong token is 401",
			method:     http.MethodPost,
			path:       "/ingest/web",
			body:       `{}`,
			bearer:     "wrong-token",
			wantStatus: http.StatusUnauthorized,
		},
		{
			// A session token is NOT accepted on /ingest/web (ingestAuth
			// only): the session must not substitute for the ingest token.
			name:       "ingest web with session token is 401",
			method:     http.MethodPost,
			path:       "/ingest/web",
			body:       `{}`,
			bearer:     token,
			wantStatus: http.StatusUnauthorized,
		},
		{
			// Positive control: the correct ingest token passes auth and
			// reaches body validation (400 for the empty object).
			name:             "ingest web with correct token reaches validation",
			method:           http.MethodPost,
			path:             "/ingest/web",
			body:             `{}`,
			bearer:           "boundary-ingest-token",
			wantStatus:       http.StatusBadRequest,
			wantBodyContains: "url is required",
		},
		{
			// /mcp without credentials is 401.
			name:       "mcp without credentials is 401",
			method:     http.MethodPost,
			path:       "/mcp",
			body:       `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
			wantStatus: http.StatusUnauthorized,
		},
		{
			// A wrong bearer token is rejected.
			name:       "mcp with wrong token is 401",
			method:     http.MethodPost,
			path:       "/mcp",
			body:       `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
			bearer:     "wrong-token",
			wantStatus: http.StatusUnauthorized,
		},
		{
			// Positive control: the static MCP_TOKEN is accepted.
			name:             "mcp with MCP_TOKEN is 200",
			method:           http.MethodPost,
			path:             "/mcp",
			body:             `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
			bearer:           "boundary-mcp-token",
			wantStatus:       http.StatusOK,
			wantBodyContains: `"jsonrpc"`,
		},
		{
			// Positive control: a regular session token is the documented
			// alternative on /mcp.
			name:             "mcp with session token is 200",
			method:           http.MethodPost,
			path:             "/mcp",
			body:             `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
			bearer:           token,
			wantStatus:       http.StatusOK,
			wantBodyContains: `"jsonrpc"`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := do(tc.method, tc.path, tc.body, tc.bearer)
			if w.Code != tc.wantStatus {
				t.Errorf("status = %d, want %d: %s", w.Code, tc.wantStatus, w.Body.String())
			}
			if tc.wantBodyContains != "" && !strings.Contains(w.Body.String(), tc.wantBodyContains) {
				t.Errorf("body %q does not contain %q", w.Body.String(), tc.wantBodyContains)
			}
		})
	}
}

// TestRouteDispatchOrder pins the dispatch order of the dynamic /notes/,
// /files/, /jobs/ and /file/ patterns through the real production handler.
// Each case comments which routing rule it protects.
func TestRouteDispatchOrder(t *testing.T) {
	s := newTestServer(t)
	token := createTestSession(t, s)
	s.mediaService = nil // attachment handlers answer 503 without media
	handler := s.handler()

	doRequest := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w
	}

	// A standard note for the generic /notes/{id} routes.
	w := doRequest(http.MethodPost, "/notes", `{"title":"dispatch","body":"b"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create standard note: %d: %s", w.Code, w.Body.String())
	}
	var note NoteDetail
	mustDecode(t, w, &note)
	notePath := fmt.Sprintf("/notes/%d", note.ID)

	// A task note (type with an ActionHandler) inserted directly: the action
	// dispatcher only reads the note's type, and the task plugin answers
	// unknown actions with "unknown action: <actionID>" without touching the
	// database, which makes the V2-vs-legacy dispatch order observable.
	res, err := s.db.Exec(`INSERT INTO notes (title, type, high_private) VALUES ('Dispatch task', 'task', 0)`)
	if err != nil {
		t.Fatalf("insert task note: %v", err)
	}
	taskID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("task note id: %v", err)
	}
	taskPath := fmt.Sprintf("/notes/%d", taskID)

	cases := []struct {
		name               string
		method             string
		path               string
		body               string
		wantStatus         int
		wantBodyContains   string
		wantBodyNotContain string
	}{
		{
			// /actions/ must be checked before /action: the path actionID
			// ("action") is dispatched, not the body action ("legacy").
			name:               "actions prefix beats action suffix",
			method:             http.MethodPost,
			path:               taskPath + "/actions/action",
			body:               `{"action":"legacy"}`,
			wantStatus:         http.StatusNotFound,
			wantBodyContains:   "unknown action: action",
			wantBodyNotContain: "legacy",
		},
		{
			// The legacy /action route still dispatches the body action.
			name:             "legacy action route dispatches body action",
			method:           http.MethodPost,
			path:             taskPath + "/action",
			body:             `{"action":"legacy"}`,
			wantStatus:       http.StatusNotFound,
			wantBodyContains: "unknown action: legacy",
		},
		{
			// DELETE /notes/{id}/files/{fileID} must reach deleteAttachment
			// (503 without media), not the generic DELETE → deleteNote
			// (which would delete the note and answer 204).
			name:       "files DELETE beats generic note delete",
			method:     http.MethodDelete,
			path:       notePath + "/files/99999",
			wantStatus: http.StatusServiceUnavailable,
		},
		{
			// The same path with GET falls through the DELETE-only files
			// rule to the generic GET → getNote, which cannot parse the id.
			name:             "files GET falls through to getNote",
			method:           http.MethodGet,
			path:             notePath + "/files/99999",
			wantStatus:       http.StatusBadRequest,
			wantBodyContains: "invalid id",
		},
		{
			// /history claims the path for every method and answers 405
			// itself; it must not fall through to updateNote (PUT) or the
			// 405 default of the generic switch (POST).
			name:       "history rejects PUT with 405",
			method:     http.MethodPut,
			path:       notePath + "/history",
			body:       `{"title":"x","body":"y"}`,
			wantStatus: http.StatusMethodNotAllowed,
		},
		{
			name:       "history rejects POST with 405",
			method:     http.MethodPost,
			path:       notePath + "/history",
			wantStatus: http.StatusMethodNotAllowed,
		},
		{
			name:       "children rejects POST with 405",
			method:     http.MethodPost,
			path:       notePath + "/children",
			wantStatus: http.StatusMethodNotAllowed,
		},
		{
			name:       "ancestors rejects POST with 405",
			method:     http.MethodPost,
			path:       notePath + "/ancestors",
			wantStatus: http.StatusMethodNotAllowed,
		},
		{
			// The chunked catch-all keeps unknown chunked actions on
			// handleChunkedRoute (404) instead of falling through to the
			// generic method switch (405).
			name:             "chunked unknown action stays on chunked dispatcher",
			method:           http.MethodPost,
			path:             notePath + "/chunked/xyz/bogus",
			wantStatus:       http.StatusNotFound,
			wantBodyContains: "unknown chunked action",
		},
		{
			// handleChunkedRoute validates the note id itself.
			name:             "chunked invalid note id",
			method:           http.MethodPost,
			path:             "/notes/abc/chunked/start",
			wantStatus:       http.StatusBadRequest,
			wantBodyContains: "invalid note id",
		},
		{
			// The generic /notes/{id} switch answers 405 for methods it
			// does not serve when no suffix rule matched.
			name:       "unknown notes suffix POST answers 405",
			method:     http.MethodPost,
			path:       notePath + "/unknownsuffix",
			wantStatus: http.StatusMethodNotAllowed,
		},
		{
			// /files/ answers 404 for paths that are neither /ocr nor /stt.
			name:             "files subtree unknown suffix answers 404",
			method:           http.MethodGet,
			path:             "/files/1/bogus",
			wantStatus:       http.StatusNotFound,
			wantBodyContains: "not found",
		},
		{
			// Non-POST methods on /files/{id}/stt must reach the READ
			// handler, not the trigger handler. With mediaService nil the
			// two are distinguishable by their error bodies: the read
			// handler answers "media not configured", the trigger handler
			// "STT service not configured".
			name:               "files stt PUT reaches read handler",
			method:             http.MethodPut,
			path:               "/files/1/stt",
			wantStatus:         http.StatusServiceUnavailable,
			wantBodyContains:   "media not configured",
			wantBodyNotContain: "STT service not configured",
		},
		{
			// /jobs/ delegates unknown actions to handleJobByID (404).
			name:       "jobs unknown action answers 404",
			method:     http.MethodGet,
			path:       "/jobs/1/bogus",
			wantStatus: http.StatusNotFound,
		},
		{
			// handleJobByID enforces POST on retry/cancel itself.
			name:       "jobs retry with GET answers 405",
			method:     http.MethodGet,
			path:       "/jobs/1/retry",
			wantStatus: http.StatusMethodNotAllowed,
		},
		{
			// serveFile enforces GET/HEAD itself for every /file/ path.
			name:       "file POST answers 405",
			method:     http.MethodPost,
			path:       "/file/1/2",
			wantStatus: http.StatusMethodNotAllowed,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := doRequest(tc.method, tc.path, tc.body)
			if w.Code != tc.wantStatus {
				t.Errorf("status = %d, want %d: %s", w.Code, tc.wantStatus, w.Body.String())
			}
			body := w.Body.String()
			if tc.wantBodyContains != "" && !strings.Contains(body, tc.wantBodyContains) {
				t.Errorf("body %q does not contain %q", body, tc.wantBodyContains)
			}
			if tc.wantBodyNotContain != "" && strings.Contains(body, tc.wantBodyNotContain) {
				t.Errorf("body %q must not contain %q", body, tc.wantBodyNotContain)
			}
		})
	}

	// The note must still exist: the DELETE probe above must have reached
	// deleteAttachment, not deleteNote.
	w = doRequest(http.MethodGet, notePath, "")
	if w.Code != http.StatusOK {
		t.Errorf("note survived the files-DELETE probe: GET status = %d, want 200", w.Code)
	}
}

// TestWebSocketRouteAllowlisted verifies the one allowlisted non-OpenAPI
// route: /ws is registered, session-protected, and upgrades websocket
// connections. A plain GET reaches the handler (401 without a session;
// a failed upgrade with one) instead of 404ing.
func TestWebSocketRouteAllowlisted(t *testing.T) {
	s := newTestServer(t)
	token := createTestSession(t, s)
	handler := s.handler()

	// No session: the route is protected like the rest of the API.
	req := httptest.NewRequest(http.MethodGet, "/ws", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Errorf("GET /ws without session: status = %d, want 401", w.Code)
	}

	// With a session but no websocket upgrade headers the request reaches
	// handleWebSocket and the upgrade fails (400), proving the route exists.
	req = httptest.NewRequest(http.MethodGet, "/ws", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code == http.StatusNotFound || w.Code == http.StatusUnauthorized {
		t.Errorf("GET /ws with session: status = %d, want the upgrade attempt (400), not 404/401", w.Code)
	}
}

// TestRouteCatalogShape pins the structural invariant of the dispatch
// mechanism: in a multi-entry group every entry needs a match function,
// because a nil match claims every request and would silently swallow all
// later entries of the group. (Single-entry groups with a nil match are
// registered directly and are safe by construction.)
func TestRouteCatalogShape(t *testing.T) {
	s := newTestServer(t)
	for _, group := range s.routeCatalog() {
		if len(group.entries) == 0 {
			t.Errorf("group %q has no entries", group.pattern)
			continue
		}
		if len(group.entries) == 1 {
			continue
		}
		for i, entry := range group.entries {
			if entry.match == nil {
				t.Errorf("group %q entry %d (%s %s) has no match function; it would swallow all later entries",
					group.pattern, i, entry.method, entry.path)
			}
		}
	}
}
