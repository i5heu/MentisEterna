package server

import (
	"net/http"
	"strings"
)

// routeEntry describes one HTTP operation exposed by the server.
//
// The ordered route catalog (Server.routeCatalog) is the single source of
// truth for both production registration and the OpenAPI conformance tests:
// routes() registers exactly this catalog and the tests enumerate exactly
// this catalog, so the documented API cannot drift from the registered
// routes.
type routeEntry struct {
	// method is the HTTP method of the operation. It is catalog metadata
	// (compared against the OpenAPI document and exercised by the contract
	// plans); dispatch itself is driven entirely by match and by the
	// handler's own method enforcement.
	method string
	// path is the OpenAPI path template of the operation, e.g.
	// "/notes/{id}/history". Empty marks an entry that is not an OpenAPI
	// operation: either a non-HTTP transport (the /ws websocket, explicitly
	// allowlisted in the conformance test) or internal dispatch plumbing
	// (internal=true).
	path string
	// operationID is the OpenAPI operationId of the operation.
	operationID string
	// internal marks dispatch plumbing that is not an API operation of its
	// own (subtree catch-alls delegating to a production dispatcher).
	// Internal entries must not carry a path or operationID; the
	// conformance test asserts this so the flag cannot hide an
	// undocumented operation.
	internal bool
	// match reports whether a request belongs to this entry. Entries of a
	// pattern are evaluated in catalog order and the first match wins, so
	// catalog order IS the dispatch order. Nil matches every request
	// (fixed patterns and catch-all entries).
	match func(*http.Request) bool
	// handler serves the operation.
	handler http.HandlerFunc
}

// routeGroup registers one http.ServeMux pattern and the entries dispatched
// under it.
type routeGroup struct {
	// pattern is the http.ServeMux pattern, e.g. "/notes" or "/notes/".
	pattern string
	// public registers the pattern without the session middleware. Public
	// handlers enforce their own credential check where one is needed
	// (password login, ingest token, MCP token).
	public bool
	// security declares the documented authentication alternatives for the
	// group's operations as OpenAPI security scheme names (OR-ed
	// alternatives). nil inherits the document-wide session security
	// (bearerAuth/cookieAuth); an empty non-nil slice documents "no
	// credentials" (an explicit "security": []); a non-empty slice documents
	// explicit alternatives (ingestAuth for the /ingest/* token routes, or
	// mcpAuth|bearerAuth|cookieAuth for /mcp). TestRouteCatalogMatchesOpenAPI
	// compares this structurally against each operation's effective security
	// in openapi.json, so the documented auth cannot drift from the handlers'
	// real credential checks.
	security []string
	// fallback answers requests that match no entry. Nil answers 405
	// "method not allowed".
	fallback http.HandlerFunc
	// entries are evaluated in order; the first matching entry serves the
	// request.
	entries []routeEntry
}

// methodMatch matches requests by HTTP method.
func methodMatch(method string) func(*http.Request) bool {
	return func(r *http.Request) bool { return r.Method == method }
}

// suffixMatch matches requests whose URL path ends with suffix.
func suffixMatch(suffix string) func(*http.Request) bool {
	return func(r *http.Request) bool { return strings.HasSuffix(r.URL.Path, suffix) }
}

// containsMatch matches requests whose URL path contains substr.
func containsMatch(substr string) func(*http.Request) bool {
	return func(r *http.Request) bool { return strings.Contains(r.URL.Path, substr) }
}

// andMatch matches requests accepted by both a and b.
func andMatch(a, b func(*http.Request) bool) func(*http.Request) bool {
	return func(r *http.Request) bool { return a(r) && b(r) }
}

// methodOnly enforces method before calling h. It reproduces the dispatcher
// level 405 for handlers that do not check the request method themselves
// (getNoteHistory, getNoteChildren, getNoteAncestors): the path still claims
// the request, but a wrong method is answered with 405 instead of falling
// through to the generic /notes/{id} method switch.
func methodOnly(method string, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !requireMethod(w, r, method) {
			return
		}
		h(w, r)
	}
}

// chunkedRest returns the path segment after "/notes/{id}/chunked", using the
// same parsing as handleChunkedRoute.
func chunkedRest(path string) (string, bool) {
	seg := strings.TrimPrefix(path, "/notes/")
	idx := strings.Index(seg, "/chunked/")
	if idx < 0 {
		return "", false
	}
	return strings.TrimPrefix(seg[idx+len("/chunked"):], "/"), true
}

// chunkedActionMatch matches /notes/{id}/chunked/... requests by the action
// segment handleChunkedRoute dispatches on: "start", "pending", or the
// segment after the upload ID ("" = upload status). This is attribution
// metadata only: every chunked entry delegates to handleChunkedRoute, which
// parses and validates the path itself, so the catalog cannot change chunked
// routing behavior.
func chunkedActionMatch(want string) func(*http.Request) bool {
	return func(r *http.Request) bool {
		rest, ok := chunkedRest(r.URL.Path)
		if !ok {
			return false
		}
		if want == "start" || want == "pending" {
			return rest == want
		}
		parts := strings.SplitN(rest, "/", 2)
		if parts[0] == "" {
			return false
		}
		action := ""
		if len(parts) > 1 {
			action = parts[1]
		}
		return action == want
	}
}

// jobActionMatch matches /jobs/{id}/{action} requests by action. Attribution
// metadata only: every /jobs/ entry delegates to handleJobByID, which parses
// and validates the path itself.
func jobActionMatch(want string) func(*http.Request) bool {
	return func(r *http.Request) bool {
		parts := strings.SplitN(strings.TrimPrefix(r.URL.Path, "/jobs/"), "/", 2)
		return len(parts) == 2 && parts[1] == want
	}
}

// routeCatalog returns the ordered route table that routes() registers and
// the OpenAPI conformance tests enumerate.
//
// Dispatch order within the dynamic /notes/ and /files/ patterns is exactly
// the historical suffix-dispatch order: /actions/ before /action, chunked
// before /files, /files/inline before /files, the /files/{fileID} DELETE
// before the generic /notes/{id} method switch, and the generic switch last.
// Handlers that do not enforce their own method (the note CRUD handlers and
// the history/children/ancestors handlers) are paired with method matches or
// methodOnly wrappers so the 405 behavior is unchanged.
func (s *Server) routeCatalog() []routeGroup {
	return []routeGroup{
		{pattern: "/login", public: true, security: []string{}, entries: []routeEntry{
			{method: http.MethodPost, path: "/login", operationID: "login", handler: s.handleLogin},
		}},
		{pattern: "/logout", public: true, security: []string{}, entries: []routeEntry{
			{method: http.MethodPost, path: "/logout", operationID: "logout", handler: s.handleLogout},
		}},
		{pattern: "/session", entries: []routeEntry{
			{method: http.MethodGet, path: "/session", operationID: "getSession", handler: s.handleSession},
		}},
		{pattern: "/account/password", entries: []routeEntry{
			// Password rotation (there 3.15 residual); the handler enforces
			// POST itself via requireMethod.
			{method: http.MethodPost, path: "/account/password", operationID: "changePassword", handler: s.handleAccountPassword},
		}},
		{pattern: "/devices", entries: []routeEntry{
			{method: http.MethodGet, path: "/devices", operationID: "listDevices", handler: s.handleDevices},
		}},
		{pattern: "/health", public: true, security: []string{}, entries: []routeEntry{
			{method: http.MethodGet, path: "/health", operationID: "health", handler: s.handleHealth},
		}},
		{pattern: "/oauth/mastodon/callback", entries: []routeEntry{
			{method: http.MethodGet, path: "/oauth/mastodon/callback", operationID: "mastodonOAuthCallback", handler: s.handleMastodonOAuthCallback},
		}},
		{pattern: "/mcp", public: true, security: []string{"mcpAuth", "bearerAuth", "cookieAuth"}, entries: []routeEntry{
			// Streamable-HTTP JSON-RPC transport; handleMCP enforces POST
			// and its own token/session auth.
			{method: http.MethodPost, path: "/mcp", operationID: "mcpRequest", handler: s.handleMCP},
		}},
		{pattern: "/ws", entries: []routeEntry{
			// Websocket transport (live event stream), not an OpenAPI HTTP
			// operation: allowlisted in the conformance test.
			{method: http.MethodGet, handler: s.handleWebSocket},
		}},
		{pattern: "/notes", entries: []routeEntry{
			{method: http.MethodGet, path: "/notes", operationID: "listNotes", match: methodMatch(http.MethodGet), handler: s.listNotes},
			{method: http.MethodPost, path: "/notes", operationID: "createNote", match: methodMatch(http.MethodPost), handler: s.createNote},
		}},
		{pattern: "/note-types", entries: []routeEntry{
			{method: http.MethodGet, path: "/note-types", operationID: "listNoteTypes", match: methodMatch(http.MethodGet), handler: s.handleNoteTypes},
		}},
		{pattern: "/notes/search", entries: []routeEntry{
			{method: http.MethodGet, path: "/notes/search", operationID: "searchNotes", match: methodMatch(http.MethodGet), handler: s.searchNotes},
		}},
		{pattern: "/notes/chat", entries: []routeEntry{
			// archiveChat enforces POST itself.
			{method: http.MethodPost, path: "/notes/chat", operationID: "archiveChat", handler: s.archiveChat},
		}},
		{pattern: "/notes/", entries: []routeEntry{
			{method: http.MethodGet, path: "/notes/{id}/history", operationID: "getNoteHistory",
				match: suffixMatch("/history"), handler: methodOnly(http.MethodGet, s.getNoteHistory)},
			{method: http.MethodGet, path: "/notes/{id}/children", operationID: "getNoteChildren",
				match: suffixMatch("/children"), handler: methodOnly(http.MethodGet, s.getNoteChildren)},
			{method: http.MethodGet, path: "/notes/{id}/ancestors", operationID: "getNoteAncestors",
				match: suffixMatch("/ancestors"), handler: methodOnly(http.MethodGet, s.getNoteAncestors)},
			{method: http.MethodGet, path: "/notes/{id}/related", operationID: "getNoteRelated",
				match: suffixMatch("/related"), handler: s.getNoteRelated},
			{method: http.MethodPost, path: "/notes/{id}/privacy", operationID: "setNotePrivacy",
				match: suffixMatch("/privacy"), handler: s.setNotePrivacy},
			// /actions/ must be checked before /action.
			{method: http.MethodPost, path: "/notes/{id}/actions/{actionID}", operationID: "pluginActionV2",
				match: containsMatch("/actions/"), handler: s.handlePluginActionV2},
			{method: http.MethodPost, path: "/notes/{id}/action", operationID: "pluginAction",
				match: suffixMatch("/action"), handler: s.handlePluginAction},
			{method: http.MethodPost, path: "/notes/{id}/pin", operationID: "setNotePin",
				match: suffixMatch("/pin"), handler: s.setNotePin},
			{method: http.MethodPost, path: "/notes/{id}/auto-tags", operationID: "generateAutoTags",
				match: suffixMatch("/auto-tags"), handler: s.handleAutoTags},
			// Chunked uploads dispatch through handleChunkedRoute
			// (chunked_upload.go), which parses and validates the path
			// itself; the entries attribute the sub-routes for the catalog
			// and the internal catch-all keeps every /chunked/ path on that
			// production dispatcher.
			{method: http.MethodPost, path: "/notes/{id}/chunked/start", operationID: "chunkedUploadStart",
				match: chunkedActionMatch("start"), handler: s.handleChunkedRoute},
			{method: http.MethodGet, path: "/notes/{id}/chunked/pending", operationID: "chunkedUploadPending",
				match: chunkedActionMatch("pending"), handler: s.handleChunkedRoute},
			{method: http.MethodGet, path: "/notes/{id}/chunked/{uploadID}", operationID: "chunkedUploadStatus",
				match: chunkedActionMatch(""), handler: s.handleChunkedRoute},
			{method: http.MethodPost, path: "/notes/{id}/chunked/{uploadID}/chunk", operationID: "chunkedUploadChunk",
				match: chunkedActionMatch("chunk"), handler: s.handleChunkedRoute},
			{method: http.MethodPost, path: "/notes/{id}/chunked/{uploadID}/finish", operationID: "chunkedUploadFinish",
				match: chunkedActionMatch("finish"), handler: s.handleChunkedRoute},
			{method: http.MethodPost, path: "/notes/{id}/chunked/{uploadID}/cancel", operationID: "chunkedUploadCancel",
				match: chunkedActionMatch("cancel"), handler: s.handleChunkedRoute},
			{internal: true, match: containsMatch("/chunked/"), handler: s.handleChunkedRoute},
			{method: http.MethodPost, path: "/notes/{id}/files/inline", operationID: "uploadInlineFile",
				match: suffixMatch("/files/inline"), handler: s.uploadInlineFile},
			{method: http.MethodPost, path: "/notes/{id}/files", operationID: "uploadAttachment",
				match: suffixMatch("/files"), handler: s.uploadAttachment},
			// DELETE /notes/{id}/files/{fileID} must be checked before the
			// generic note method switch; other methods fall through to it.
			{method: http.MethodDelete, path: "/notes/{id}/files/{fileID}", operationID: "deleteAttachment",
				match: andMatch(containsMatch("/files/"), methodMatch(http.MethodDelete)), handler: s.deleteAttachment},
			// Generic /notes/{id} method switch, reached only when no suffix
			// entry matched.
			{method: http.MethodGet, path: "/notes/{id}", operationID: "getNote",
				match: methodMatch(http.MethodGet), handler: s.getNote},
			{method: http.MethodPut, path: "/notes/{id}", operationID: "updateNote",
				match: methodMatch(http.MethodPut), handler: s.updateNote},
			{method: http.MethodPatch, path: "/notes/{id}", operationID: "updateNoteContent",
				match: methodMatch(http.MethodPatch), handler: s.updateNoteContent},
			{method: http.MethodDelete, path: "/notes/{id}", operationID: "deleteNote",
				match: methodMatch(http.MethodDelete), handler: s.deleteNote},
		}},
		// WebAuthn routes
		{pattern: "/webauthn/register/begin", entries: []routeEntry{
			{method: http.MethodGet, path: "/webauthn/register/begin", operationID: "webauthnRegisterBegin", handler: s.handleWebAuthnRegisterBegin},
		}},
		{pattern: "/webauthn/register/finish", entries: []routeEntry{
			{method: http.MethodPost, path: "/webauthn/register/finish", operationID: "webauthnRegisterFinish", handler: s.handleWebAuthnRegisterFinish},
		}},
		{pattern: "/webauthn/login/begin", public: true, security: []string{}, entries: []routeEntry{
			{method: http.MethodGet, path: "/webauthn/login/begin", operationID: "webauthnLoginBegin", handler: s.handleWebAuthnLoginBegin},
		}},
		{pattern: "/webauthn/login/finish", public: true, security: []string{}, entries: []routeEntry{
			{method: http.MethodPost, path: "/webauthn/login/finish", operationID: "webauthnLoginFinish", handler: s.handleWebAuthnLoginFinish},
		}},
		// Tag autocomplete
		{pattern: "/tags", entries: []routeEntry{
			{method: http.MethodGet, path: "/tags", operationID: "listTags", handler: s.handleTags},
		}},
		// Job routes
		{pattern: "/jobs", entries: []routeEntry{
			{method: http.MethodGet, path: "/jobs", operationID: "listJobs", handler: s.handleJobs},
		}},
		{pattern: "/jobs/stats", entries: []routeEntry{
			{method: http.MethodGet, path: "/jobs/stats", operationID: "jobStats", handler: s.handleJobStats},
		}},
		{pattern: "/jobs/", entries: []routeEntry{
			// Both entries delegate to handleJobByID (jobs_api.go), which
			// parses the path, enforces POST, and dispatches the action
			// itself; the fallback preserves its 400/404/405 edge behavior.
			{method: http.MethodPost, path: "/jobs/{runID}/retry", operationID: "retryJob",
				match: jobActionMatch("retry"), handler: s.handleJobByID},
			{method: http.MethodPost, path: "/jobs/{runID}/cancel", operationID: "cancelJob",
				match: jobActionMatch("cancel"), handler: s.handleJobByID},
		}, fallback: s.handleJobByID},
		// On-demand backup trigger
		{pattern: "/backup/trigger", entries: []routeEntry{
			{method: http.MethodPost, path: "/backup/trigger", operationID: "triggerBackup", handler: s.handleBackupTrigger},
		}},
		{pattern: "/backup/purge", entries: []routeEntry{
			{method: http.MethodPost, path: "/backup/purge", operationID: "triggerPurge", handler: s.handleBackupPurge},
		}},
		// Maintenance reindex endpoints
		{pattern: "/maintenance/reindex", entries: []routeEntry{
			{method: http.MethodPost, path: "/maintenance/reindex", operationID: "reindexNotes", handler: s.handleReindexNotes},
		}},
		{pattern: "/maintenance/reindex-ocr", entries: []routeEntry{
			{method: http.MethodPost, path: "/maintenance/reindex-ocr", operationID: "reindexOCR", handler: s.handleReindexOCR},
		}},
		{pattern: "/maintenance/reindex-ocr-all", entries: []routeEntry{
			{method: http.MethodPost, path: "/maintenance/reindex-ocr-all", operationID: "reindexAllOCR", handler: s.handleReindexAllOCR},
		}},
		{pattern: "/maintenance/reindex-stt", entries: []routeEntry{
			{method: http.MethodPost, path: "/maintenance/reindex-stt", operationID: "reindexSTT", handler: s.handleReindexSTT},
		}},
		{pattern: "/maintenance/reindex-stt-all", entries: []routeEntry{
			{method: http.MethodPost, path: "/maintenance/reindex-stt-all", operationID: "reindexAllSTT", handler: s.handleReindexAllSTT},
		}},
		{pattern: "/maintenance/refresh-auto-tags", entries: []routeEntry{
			{method: http.MethodPost, path: "/maintenance/refresh-auto-tags", operationID: "refreshAllAutoTags", handler: s.handleRefreshAllAutoTags},
		}},
		{pattern: "/maintenance/recalculate-recipe-categories", entries: []routeEntry{
			{method: http.MethodPost, path: "/maintenance/recalculate-recipe-categories", operationID: "recalculateRecipeCategories", handler: s.handleRecalculateRecipeIngredientCategories},
		}},
		{pattern: "/maintenance/delete-unknown-s3-files", entries: []routeEntry{
			{method: http.MethodPost, path: "/maintenance/delete-unknown-s3-files", operationID: "deleteUnknownS3Files", handler: s.handleDeleteUnknownS3Files},
		}},
		{pattern: "/maintenance/delete-search-leftovers", entries: []routeEntry{
			{method: http.MethodPost, path: "/maintenance/delete-search-leftovers", operationID: "deleteSearchLeftovers", handler: s.handleDeleteSearchLeftovers},
		}},
		// System status endpoints
		{pattern: "/system/printer-status", entries: []routeEntry{
			{method: http.MethodGet, path: "/system/printer-status", operationID: "printerStatus", handler: s.handlePrinterStatus},
		}},
		{pattern: "/system/ai-status", entries: []routeEntry{
			{method: http.MethodGet, path: "/system/ai-status", operationID: "aiStatus", handler: s.handleAIStatus},
		}},
		{pattern: "/system/stats", entries: []routeEntry{
			{method: http.MethodGet, path: "/system/stats", operationID: "serverStats", handler: s.handleServerStats},
		}},
		{pattern: "/file/", entries: []routeEntry{
			// serveFile enforces GET/HEAD itself and answers 405 for other
			// methods; the fallback keeps that behavior for any path.
			{method: http.MethodGet, path: "/file/{noteID}/{fileID}", operationID: "serveFile",
				match: methodMatch(http.MethodGet), handler: s.serveFile},
			{method: http.MethodHead, path: "/file/{noteID}/{fileID}", operationID: "headFile",
				match: methodMatch(http.MethodHead), handler: s.serveFile},
		}, fallback: s.serveFile},
		// Files routes: OCR and STT results. POST triggers a fresh run,
		// any other method reads the stored result (the read handlers
		// enforce GET themselves).
		{pattern: "/files/", entries: []routeEntry{
			{method: http.MethodPost, path: "/files/{fileID}/stt", operationID: "triggerFileSTT",
				match: andMatch(suffixMatch("/stt"), methodMatch(http.MethodPost)), handler: s.handleTriggerSTT},
			{method: http.MethodGet, path: "/files/{fileID}/stt", operationID: "getFileSTT",
				match: suffixMatch("/stt"), handler: s.handleFileSTT},
			{method: http.MethodPost, path: "/files/{fileID}/ocr", operationID: "triggerFileOCR",
				match: andMatch(suffixMatch("/ocr"), methodMatch(http.MethodPost)), handler: s.handleTriggerOCR},
			{method: http.MethodGet, path: "/files/{fileID}/ocr", operationID: "getFileOCR",
				match: suffixMatch("/ocr"), handler: s.handleFileOCR},
		}, fallback: func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "not found", http.StatusNotFound)
		}},
		// Ingest routes authenticate with the INGEST_TOKEN bearer token
		// inside the handlers instead of a session.
		{pattern: "/ingest/audio", public: true, security: []string{"ingestAuth"}, entries: []routeEntry{
			{method: http.MethodPost, path: "/ingest/audio", operationID: "ingestAudio", handler: s.handleAudioIngest},
		}},
		{pattern: "/ingest/audio/{parent_id}", public: true, security: []string{"ingestAuth"}, entries: []routeEntry{
			{method: http.MethodPost, path: "/ingest/audio/{parent_id}", operationID: "ingestAudioWithParent", handler: s.handleAudioIngest},
		}},
		{pattern: "/ingest/audio/{parent_id}/{flag}", public: true, security: []string{"ingestAuth"}, entries: []routeEntry{
			{method: http.MethodPost, path: "/ingest/audio/{parent_id}/{flag}", operationID: "ingestAudioWithParentFlag", handler: s.handleAudioIngest},
		}},
		{pattern: "/ingest/handwritten", public: true, security: []string{"ingestAuth"}, entries: []routeEntry{
			{method: http.MethodPost, path: "/ingest/handwritten", operationID: "ingestHandwritten", handler: s.handleHandwrittenIngest},
		}},
		{pattern: "/ingest/handwritten/{parent_id}", public: true, security: []string{"ingestAuth"}, entries: []routeEntry{
			{method: http.MethodPost, path: "/ingest/handwritten/{parent_id}", operationID: "ingestHandwrittenWithParent", handler: s.handleHandwrittenIngest},
		}},
		{pattern: "/ingest/handwritten/{parent_id}/{flag}", public: true, security: []string{"ingestAuth"}, entries: []routeEntry{
			{method: http.MethodPost, path: "/ingest/handwritten/{parent_id}/{flag}", operationID: "ingestHandwrittenWithParentFlag", handler: s.handleHandwrittenIngest},
		}},
		{pattern: "/ingest/web", public: true, security: []string{"ingestAuth"}, entries: []routeEntry{
			{method: http.MethodPost, path: "/ingest/web", operationID: "ingestWeb", handler: s.handleWebIngest},
		}},
		{pattern: "/ingest/token", entries: []routeEntry{
			// handleIngestToken answers every method; GET is the documented
			// usage (the in-app recorder fetches the token with its session).
			{method: http.MethodGet, path: "/ingest/token", operationID: "getIngestToken", handler: s.handleIngestToken},
		}},
	}
}

// dispatch builds the handler for one route group: a single entry that
// matches every request is registered directly, otherwise the entries are
// evaluated in catalog order and the first match serves the request.
func (g routeGroup) dispatch() http.Handler {
	if len(g.entries) == 1 && g.entries[0].match == nil {
		return g.entries[0].handler
	}
	fallback := g.fallback
	if fallback == nil {
		fallback = func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	}
	entries := g.entries
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, entry := range entries {
			if entry.match == nil || entry.match(r) {
				entry.handler(w, r)
				return
			}
		}
		fallback(w, r)
	})
}

// routes registers the application API without the SPA catch-all. Start and
// contract tests both use handler below so they cannot drift apart.
// Registration is driven entirely by routeCatalog, which the OpenAPI
// conformance tests enumerate as well.
func (s *Server) routes() *http.ServeMux {
	mux := http.NewServeMux()
	for _, group := range s.routeCatalog() {
		handler := group.dispatch()
		if !group.public {
			handler = s.requireAuth(handler)
		}
		mux.Handle(group.pattern, handler)
	}
	return mux
}

// handler builds the complete production HTTP handler, including the SPA
// catch-all and the security middleware around the API router.
func (s *Server) handler() http.Handler {
	mux := s.routes()
	mux.Handle("/", newSPAHandler("./FrontEndDist", s.appCSP()))
	return s.withSecurityHeaders(s.requireTrustedRequest(mux))
}
