package server

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/internal/jobs"
	"github.com/i5heu/MentisEterna/internal/media"
	"github.com/i5heu/MentisEterna/pkg/notetype"
)

type openAPIDocument struct {
	Paths      map[string]openAPIPathItem `json:"paths"`
	Components openAPIComponents          `json:"components"`
	// Security is the document-wide security requirement array (nil when
	// absent). Operations without their own security inherit it.
	Security json.RawMessage `json:"security"`
}

type openAPIComponents struct {
	Schemas         map[string]openAPISchema   `json:"schemas"`
	SecuritySchemes map[string]json.RawMessage `json:"securitySchemes"`
}

type openAPISchema struct {
	Ref        string                     `json:"$ref"`
	AllOf      []openAPISchema            `json:"allOf"`
	Required   []string                   `json:"required"`
	Properties map[string]json.RawMessage `json:"properties"`
}

type openAPIPathItem struct {
	Get    *openAPIOperation `json:"get"`
	Head   *openAPIOperation `json:"head"`
	Post   *openAPIOperation `json:"post"`
	Put    *openAPIOperation `json:"put"`
	Patch  *openAPIOperation `json:"patch"`
	Delete *openAPIOperation `json:"delete"`
}

type openAPIOperation struct {
	OperationID string                     `json:"operationId"`
	Parameters  []openAPIParameter         `json:"parameters"`
	Responses   map[string]json.RawMessage `json:"responses"`
	// Security is nil when the operation inherits the document-wide
	// security and the raw JSON array when it overrides it (an explicit
	// "security": [] marks a operation that needs no credentials).
	Security json.RawMessage `json:"security"`
}

type openAPIParameter struct {
	Name string `json:"name"`
}

type openAPIOperationKey struct {
	method string
	path   string
}

type specRequestPlan struct {
	operationID string
	method      string
	specPath    string
	requestPath string
	body        string
	wantStatus  int
	public      bool
	withMedia   bool
	// bearer, when set, is sent as the Authorization token instead of the
	// session token (used by the ingest-token plans). It takes precedence
	// over public: a plan setting both sends the bearer token.
	bearer string
	// bodyContains / bodyNotContains assert discriminating substrings of the
	// response body, using the handlers' real response text. They distinguish
	// status-colliding routes (e.g. a 400 from query validation vs. one from
	// id parsing) and catch an SPA HTML 200 masquerading as an API response.
	bodyContains    string
	bodyNotContains string
	// validate, when set, runs an additional assertion on the response
	// (e.g. JSON array-vs-object shape).
	validate func(t *testing.T, w *httptest.ResponseRecorder)
}

// wantJSONArray asserts the response body is a JSON array (list shapes),
// distinguishing them from detail objects and from an SPA HTML page.
func wantJSONArray(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	body := strings.TrimSpace(w.Body.String())
	if !strings.HasPrefix(body, "[") {
		t.Errorf("body is not a JSON array: %.120s", body)
		return
	}
	var arr []json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &arr); err != nil {
		t.Errorf("body is not a valid JSON array: %v", err)
	}
}

// wantJSONObject asserts the response body is a JSON object (detail shapes),
// distinguishing them from list arrays and from an SPA HTML page.
func wantJSONObject(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	body := strings.TrimSpace(w.Body.String())
	if !strings.HasPrefix(body, "{") {
		t.Errorf("body is not a JSON object: %.120s", body)
		return
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &obj); err != nil {
		t.Errorf("body is not a valid JSON object: %v", err)
	}
}

func loadOpenAPIDocument(t *testing.T) openAPIDocument {
	t.Helper()
	path := filepath.Join("..", "..", "docs", "openapi.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read OpenAPI document %s: %v", path, err)
	}
	var doc openAPIDocument
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("parse OpenAPI document %s: %v", path, err)
	}
	if len(doc.Paths) == 0 {
		t.Fatalf("OpenAPI document %s has no paths", path)
	}
	return doc
}

func (p openAPIPathItem) operations() map[string]openAPIOperation {
	operations := make(map[string]openAPIOperation, 5)
	for method, op := range map[string]*openAPIOperation{
		http.MethodGet: p.Get, http.MethodHead: p.Head, http.MethodPost: p.Post,
		http.MethodPut: p.Put, http.MethodPatch: p.Patch, http.MethodDelete: p.Delete,
	} {
		if op != nil {
			operations[method] = *op
		}
	}
	return operations
}

func documentOperations(doc openAPIDocument) map[openAPIOperationKey]openAPIOperation {
	operations := make(map[openAPIOperationKey]openAPIOperation)
	for path, item := range doc.Paths {
		for method, op := range item.operations() {
			operations[openAPIOperationKey{method: method, path: path}] = op
		}
	}
	return operations
}

type jsonShape struct {
	properties map[string]bool
	required   map[string]bool
}

func newJSONShape() jsonShape {
	return jsonShape{properties: map[string]bool{}, required: map[string]bool{}}
}

func (s *jsonShape) merge(other jsonShape) {
	for name := range other.properties {
		s.properties[name] = true
	}
	for name := range other.required {
		s.required[name] = true
	}
}

func jsonOption(options, want string) bool {
	for _, option := range strings.Split(options, ",") {
		if option == want {
			return true
		}
	}
	return false
}

// goJSONShape derives the wire contract from the same struct tags used by
// encoding/json, including anonymous embedded structs such as NoteSummary.
func goJSONShape(typ reflect.Type) jsonShape {
	shape := newJSONShape()
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	if typ.Kind() != reflect.Struct {
		return shape
	}
	for i := 0; i < typ.NumField(); i++ {
		field := typ.Field(i)
		if field.PkgPath != "" {
			continue
		}
		tag := field.Tag.Get("json")
		if tag == "-" {
			continue
		}
		name, options, _ := strings.Cut(tag, ",")
		if field.Anonymous && name == "" {
			embedded := field.Type
			for embedded.Kind() == reflect.Pointer {
				embedded = embedded.Elem()
			}
			if embedded.Kind() == reflect.Struct {
				shape.merge(goJSONShape(embedded))
				continue
			}
		}
		if name == "" {
			name = field.Name
		}
		shape.properties[name] = true
		if !jsonOption(options, "omitempty") {
			shape.required[name] = true
		}
	}
	return shape
}

func openAPIShape(schema openAPISchema, schemas map[string]openAPISchema, resolving map[string]bool) jsonShape {
	shape := newJSONShape()
	if schema.Ref != "" {
		name := strings.TrimPrefix(schema.Ref, "#/components/schemas/")
		if resolving[name] {
			return shape
		}
		resolving[name] = true
		defer delete(resolving, name)
		return openAPIShape(schemas[name], schemas, resolving)
	}
	for _, part := range schema.AllOf {
		shape.merge(openAPIShape(part, schemas, resolving))
	}
	for name := range schema.Properties {
		shape.properties[name] = true
	}
	for _, name := range schema.Required {
		shape.required[name] = true
	}
	return shape
}

func sortedShapeNames(names map[string]bool) []string {
	out := make([]string, 0, len(names))
	for name := range names {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func compareJSONShape(t *testing.T, emitted, documented jsonShape) {
	t.Helper()
	for _, part := range []struct {
		name     string
		emitted  map[string]bool
		document map[string]bool
	}{
		{name: "properties", emitted: emitted.properties, document: documented.properties},
		{name: "required fields", emitted: emitted.required, document: documented.required},
	} {
		var missing, stale []string
		for name := range part.emitted {
			if !part.document[name] {
				missing = append(missing, name)
			}
		}
		for name := range part.document {
			if !part.emitted[name] {
				stale = append(stale, name)
			}
		}
		sort.Strings(missing)
		sort.Strings(stale)
		if len(missing) > 0 || len(stale) > 0 {
			t.Errorf("%s drift: emitted but undocumented %v; documented but not emitted %v", part.name, missing, stale)
		}
	}
}

func TestOpenAPISpecMatchesEmittedModels(t *testing.T) {
	doc := loadOpenAPIDocument(t)
	models := []struct {
		name string
		typ  reflect.Type
	}{
		{name: "NoteSummary", typ: reflect.TypeOf(NoteSummary{})},
		{name: "PluginDetail", typ: reflect.TypeOf(PluginDetail{})},
		{name: "NoteDetail", typ: reflect.TypeOf(NoteDetail{})},
		{name: "NoteFile", typ: reflect.TypeOf(NoteFile{})},
		{name: "Manifest", typ: reflect.TypeOf(notetype.Manifest{})},
		{name: "SearchResult", typ: reflect.TypeOf(SearchResult{})},
		{name: "SearchStreamEvent", typ: reflect.TypeOf(searchStreamEvent{})},
		{name: "SearchSection", typ: reflect.TypeOf(searchSection{})},
		{name: "RelatedNote", typ: reflect.TypeOf(RelatedNote{})},
		{name: "RelatedNotesResponse", typ: reflect.TypeOf(RelatedNotesResponse{})},
		{name: "JobRun", typ: reflect.TypeOf(jobs.Run{})},
		{name: "JobListResponse", typ: reflect.TypeOf(jobs.ListResponse{})},
		{name: "ChatRouting", typ: reflect.TypeOf(chatRouting{})},
		{name: "ArchiveChatEvent", typ: reflect.TypeOf(chatStreamEvent{})},
		{name: "OCRResult", typ: reflect.TypeOf(media.OCRResult{})},
		{name: "STTResult", typ: reflect.TypeOf(media.STTResult{})},
	}
	for _, model := range models {
		model := model
		t.Run(model.name, func(t *testing.T) {
			schema, ok := doc.Components.Schemas[model.name]
			if !ok {
				t.Fatalf("schema %s is missing", model.name)
			}
			compareJSONShape(t, goJSONShape(model.typ), openAPIShape(schema, doc.Components.Schemas, map[string]bool{}))
		})
	}
}

func TestOpenAPISpecStreamAndTriggerContracts(t *testing.T) {
	doc := loadOpenAPIDocument(t)
	search := doc.Paths["/notes/search"].Get
	if search == nil {
		t.Fatal("GET /notes/search is missing")
	}
	parameters := map[string]bool{}
	for _, parameter := range search.Parameters {
		parameters[parameter.Name] = true
	}
	for _, name := range []string{"q", "types", "tag_only", "stream"} {
		if !parameters[name] {
			t.Errorf("search parameter %q is not documented", name)
		}
	}
	var search200 struct {
		Content map[string]json.RawMessage `json:"content"`
	}
	if raw, ok := search.Responses["200"]; !ok {
		t.Error("search 200 response is missing")
	} else if err := json.Unmarshal(raw, &search200); err != nil {
		t.Fatalf("decode search 200 response: %v", err)
	}
	if _, ok := search200.Content["application/x-ndjson"]; !ok {
		t.Error("search 200 response does not document application/x-ndjson")
	}

	for _, path := range []string{"/files/{fileID}/ocr", "/files/{fileID}/stt"} {
		item := doc.Paths[path]
		if item.Post == nil {
			t.Errorf("POST %s is missing", path)
			continue
		}
		for _, status := range []string{"202", "400", "404", "503"} {
			if _, ok := item.Post.Responses[status]; !ok {
				t.Errorf("POST %s does not document status %s", path, status)
			}
		}
	}

	chatSchema := doc.Components.Schemas["ArchiveChatEvent"]
	var eventType struct {
		Enum []string `json:"enum"`
	}
	if raw, ok := chatSchema.Properties["type"]; !ok {
		t.Error("archive chat event type is missing")
	} else if err := json.Unmarshal(raw, &eventType); err != nil {
		t.Fatalf("decode archive chat event type: %v", err)
	}
	for _, want := range []string{"thinking.delta", "answer.delta"} {
		found := false
		for _, got := range eventType.Enum {
			found = found || got == want
		}
		if !found {
			t.Errorf("archive chat event enum does not include %q", want)
		}
	}
}

func TestOpenAPISearchStreamContract(t *testing.T) {
	s := newTestServer(t)
	token := createTestSession(t, s)
	req := httptest.NewRequest(http.MethodGet, "/notes/search?q=contract&stream=1", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	s.handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("stream status = %d, want 200: %s", w.Code, w.Body.String())
	}
	if got := w.Header().Get("Content-Type"); got != "application/x-ndjson; charset=utf-8" {
		t.Errorf("Content-Type = %q", got)
	}
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q", got)
	}
	if got := w.Header().Get("X-Accel-Buffering"); got != "no" {
		t.Errorf("X-Accel-Buffering = %q", got)
	}

	decoder := json.NewDecoder(w.Body)
	seen := map[string]bool{}
	for {
		var event searchStreamEvent
		err := decoder.Decode(&event)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("decode stream event: %v", err)
		}
		seen[event.Type] = true
	}
	if !seen["status"] || !seen["done"] {
		t.Errorf("stream events = %v, want status and done", sortedShapeNames(seen))
	}
}

func TestOpenAPISpecOperationCoverage(t *testing.T) {
	doc := loadOpenAPIDocument(t)
	operations := documentOperations(doc)
	s := newTestServer(t)
	token := createTestSession(t, s)
	s.mediaService = nil
	s.backupService = nil
	// Deterministic ingest credential. The /ingest/* plans below send it as
	// bearer and probe the authenticated boundary; the 401 boundary (no or
	// wrong token) is probed in TestRouteAuthBoundaries. /ingest/token
	// returns it to a session.
	s.ingestToken = "contract-ingest-token"
	// delete-search-leftovers answers 200 when the vec0 extension is loaded
	// and 503 without it; both statuses are documented.
	leftoversStatus := http.StatusServiceUnavailable
	if s.db.VSSAvailable() {
		leftoversStatus = http.StatusOK
	}

	webauthn, err := newWebAuthn(serverConfig{
		WebAuthnRPID:    "localhost",
		WebAuthnOrigins: []string{"http://localhost"},
	})
	if err != nil {
		t.Fatalf("configure WebAuthn for contract test: %v", err)
	}
	s.webauthn = webauthn

	mediaSvc := media.NewService(s.db, media.Config{CacheDir: t.TempDir()})
	mediaSvc.Store = newFakeMediaStore()

	if err := s.jobManager.RegisterAdHoc("_openapi_contract", []jobs.CronJob{{Name: "noop"}}); err != nil {
		t.Fatalf("register contract job: %v", err)
	}
	retryRunID, err := s.jobManager.Enqueue("_openapi_contract", "noop", []byte(`{"contract":"retry"}`))
	if err != nil {
		t.Fatalf("enqueue retry contract job: %v", err)
	}
	if _, err := s.db.Exec(`UPDATE job_runs SET status = 'errored' WHERE id = ?`, retryRunID); err != nil {
		t.Fatalf("mark retry contract job errored: %v", err)
	}
	cancelRunID, err := s.jobManager.Enqueue("_openapi_contract", "noop", []byte(`{"contract":"cancel"}`))
	if err != nil {
		t.Fatalf("enqueue cancel contract job: %v", err)
	}

	handler := s.handler()
	doRequest := func(method, path, body, authToken string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if authToken != "" {
			req.Header.Set("Authorization", "Bearer "+authToken)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w
	}
	createNote := func(title string) NoteDetail {
		t.Helper()
		w := doRequest(http.MethodPost, "/notes", fmt.Sprintf(`{"title":%q,"body":"contract body"}`, title), token)
		if w.Code != http.StatusCreated {
			t.Fatalf("create setup note %q: status %d: %s", title, w.Code, w.Body.String())
		}
		var note NoteDetail
		mustDecode(t, w, &note)
		return note
	}
	standard := createNote("Contract standard")
	if standard.Tags == nil || standard.AutoTags == nil {
		t.Errorf("empty note tags must be arrays, got tags=%#v auto_tags=%#v", standard.Tags, standard.AutoTags)
	}
	deleted := createNote("Contract deleted")
	notePath := fmt.Sprintf("/notes/%d", standard.ID)

	// A child note so getNoteChildren returns a non-empty ChildNote array:
	// child_count is a ChildNote-only field, which distinguishes the children
	// shape from a NoteDetail object.
	w := doRequest(http.MethodPost, "/notes", fmt.Sprintf(`{"title":"Contract child","body":"child body","parent_id":%d}`, standard.ID), token)
	if w.Code != http.StatusCreated {
		t.Fatalf("create child note: %d: %s", w.Code, w.Body.String())
	}
	// A task note (a type with an ActionHandler) so the plugin-action plans
	// can tell the V2 path-actionID dispatch apart from the legacy
	// body-action dispatch: the task plugin answers unknown actions with
	// "unknown action: <actionID>", echoing which actionID was dispatched.
	res, err := s.db.Exec(`INSERT INTO notes (title, type, high_private) VALUES ('Contract task', 'task', 0)`)
	if err != nil {
		t.Fatalf("insert task note: %v", err)
	}
	taskID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("task note id: %v", err)
	}
	taskPath := fmt.Sprintf("/notes/%d", taskID)

	plans := []specRequestPlan{
		{operationID: "health", method: http.MethodGet, specPath: "/health", requestPath: "/health", wantStatus: http.StatusOK, public: true, bodyContains: `"status":"ok"`},
		{operationID: "login", method: http.MethodPost, specPath: "/login", requestPath: "/login", body: `{"username":"admin","password":"testpass"}`, wantStatus: http.StatusOK, public: true, bodyContains: `"token"`},
		// Password rotation: exercise the non-destructive refusal path (wrong
		// current password) so the contract plan does not rotate the test
		// credential other plans rely on.
		{operationID: "changePassword", method: http.MethodPost, specPath: "/account/password", requestPath: "/account/password", body: `{"current_password":"definitely-wrong","new_password":"newpassword123"}`, wantStatus: http.StatusUnauthorized, bodyContains: "current password is incorrect"},
		{operationID: "webauthnRegisterBegin", method: http.MethodGet, specPath: "/webauthn/register/begin", requestPath: "/webauthn/register/begin", wantStatus: http.StatusOK},
		{operationID: "webauthnRegisterFinish", method: http.MethodPost, specPath: "/webauthn/register/finish", requestPath: "/webauthn/register/finish", body: `{}`, wantStatus: http.StatusBadRequest},
		{operationID: "webauthnLoginBegin", method: http.MethodGet, specPath: "/webauthn/login/begin", requestPath: "/webauthn/login/begin", wantStatus: http.StatusOK, public: true},
		{operationID: "webauthnLoginFinish", method: http.MethodPost, specPath: "/webauthn/login/finish", requestPath: "/webauthn/login/finish", body: `{}`, wantStatus: http.StatusBadRequest, public: true},
		{operationID: "listNoteTypes", method: http.MethodGet, specPath: "/note-types", requestPath: "/note-types", wantStatus: http.StatusOK, validate: wantJSONArray, bodyContains: `"standard"`},
		{operationID: "listNotes", method: http.MethodGet, specPath: "/notes", requestPath: "/notes", wantStatus: http.StatusOK, validate: wantJSONArray},
		{operationID: "createNote", method: http.MethodPost, specPath: "/notes", requestPath: "/notes", body: `{"title":"Spec created","body":"created by spec"}`, wantStatus: http.StatusCreated, validate: wantJSONObject, bodyContains: `"title":"Spec created"`},
		// the 400 must be query validation, not an id-parse error.
		{operationID: "searchNotes", method: http.MethodGet, specPath: "/notes/search", requestPath: "/notes/search", wantStatus: http.StatusBadRequest, bodyContains: "query parameter 'q' is required", bodyNotContains: "invalid id"},
		{operationID: "getNote", method: http.MethodGet, specPath: "/notes/{id}", requestPath: notePath, wantStatus: http.StatusOK, validate: wantJSONObject, bodyContains: `"title":"Contract standard"`},
		{operationID: "updateNote", method: http.MethodPut, specPath: "/notes/{id}", requestPath: notePath, body: `{"title":"Contract updated","body":"updated body"}`, wantStatus: http.StatusOK, validate: wantJSONObject},
		{operationID: "updateNoteContent", method: http.MethodPatch, specPath: "/notes/{id}", requestPath: notePath, body: `{"title":"Contract patched","body":"patched body"}`, wantStatus: http.StatusOK, validate: wantJSONObject},
		{operationID: "deleteNote", method: http.MethodDelete, specPath: "/notes/{id}", requestPath: fmt.Sprintf("/notes/%d", deleted.ID), wantStatus: http.StatusNoContent},
		// history/children/ancestors return JSON arrays (NoteUpdate/ChildNote/
		// NoteSummary), not a NoteDetail object; note_id and child_count are
		// fields only those shapes carry.
		{operationID: "getNoteHistory", method: http.MethodGet, specPath: "/notes/{id}/history", requestPath: notePath + "/history", wantStatus: http.StatusOK, validate: wantJSONArray, bodyContains: `"note_id"`},
		{operationID: "getNoteChildren", method: http.MethodGet, specPath: "/notes/{id}/children", requestPath: notePath + "/children", wantStatus: http.StatusOK, validate: wantJSONArray, bodyContains: `"child_count"`},
		{operationID: "getNoteAncestors", method: http.MethodGet, specPath: "/notes/{id}/ancestors", requestPath: notePath + "/ancestors", wantStatus: http.StatusOK, validate: wantJSONArray},
		{operationID: "getNoteRelated", method: http.MethodGet, specPath: "/notes/{id}/related", requestPath: notePath + "/related", wantStatus: http.StatusOK, validate: wantJSONObject, bodyContains: `"available"`},
		{operationID: "setNotePin", method: http.MethodPost, specPath: "/notes/{id}/pin", requestPath: notePath + "/pin", body: `{"pinned":true}`, wantStatus: http.StatusOK, validate: wantJSONObject},
		{operationID: "setNotePrivacy", method: http.MethodPost, specPath: "/notes/{id}/privacy", requestPath: notePath + "/privacy", body: `{"high_private":true}`, wantStatus: http.StatusOK, validate: wantJSONObject},
		{operationID: "archiveChat", method: http.MethodPost, specPath: "/notes/chat", requestPath: "/notes/chat", body: `{}`, wantStatus: http.StatusBadRequest, bodyContains: "query is required"},
		// Legacy action dispatches the BODY action; V2 dispatches the PATH
		// actionID and ignores the body action. The task plugin echoes the
		// dispatched actionID, so the two routes are distinguishable.
		{operationID: "pluginAction", method: http.MethodPost, specPath: "/notes/{id}/action", requestPath: taskPath + "/action", body: `{"action":"legacyaction"}`, wantStatus: http.StatusNotFound, bodyContains: "unknown action: legacyaction"},
		{operationID: "pluginActionV2", method: http.MethodPost, specPath: "/notes/{id}/actions/{actionID}", requestPath: taskPath + "/actions/v2action", body: `{"action":"legacyaction"}`, wantStatus: http.StatusNotFound, bodyContains: "unknown action: v2action", bodyNotContains: "legacyaction"},
		{operationID: "uploadAttachment", method: http.MethodPost, specPath: "/notes/{id}/files", requestPath: notePath + "/files", wantStatus: http.StatusServiceUnavailable, bodyContains: "media not configured"},
		{operationID: "uploadInlineFile", method: http.MethodPost, specPath: "/notes/{id}/files/inline", requestPath: notePath + "/files/inline", wantStatus: http.StatusServiceUnavailable, bodyContains: "media not configured"},
		{operationID: "deleteAttachment", method: http.MethodDelete, specPath: "/notes/{id}/files/{fileID}", requestPath: notePath + "/files/99999", wantStatus: http.StatusServiceUnavailable, bodyContains: "media not configured"},
		{operationID: "serveFile", method: http.MethodGet, specPath: "/file/{noteID}/{fileID}", requestPath: fmt.Sprintf("/file/%d/99999", standard.ID), wantStatus: http.StatusServiceUnavailable, bodyContains: "media not configured"},
		{operationID: "headFile", method: http.MethodHead, specPath: "/file/{noteID}/{fileID}", requestPath: fmt.Sprintf("/file/%d/99999", standard.ID), wantStatus: http.StatusServiceUnavailable, bodyContains: "media not configured"},
		// OCR/STT read vs trigger are distinguishable by their real error
		// text: the read handler reports the missing file, the trigger
		// handler reports the unconfigured service.
		{operationID: "getFileOCR", method: http.MethodGet, specPath: "/files/{fileID}/ocr", requestPath: "/files/99999/ocr", wantStatus: http.StatusNotFound, withMedia: true, bodyContains: "file not found", bodyNotContains: "media service not configured"},
		{operationID: "triggerFileOCR", method: http.MethodPost, specPath: "/files/{fileID}/ocr", requestPath: "/files/99999/ocr", wantStatus: http.StatusServiceUnavailable, bodyContains: "media service not configured"},
		{operationID: "getFileSTT", method: http.MethodGet, specPath: "/files/{fileID}/stt", requestPath: "/files/99999/stt", wantStatus: http.StatusNotFound, withMedia: true, bodyContains: "file not found", bodyNotContains: "STT service not configured"},
		{operationID: "triggerFileSTT", method: http.MethodPost, specPath: "/files/{fileID}/stt", requestPath: "/files/99999/stt", wantStatus: http.StatusServiceUnavailable, bodyContains: "STT service not configured"},
		{operationID: "listTags", method: http.MethodGet, specPath: "/tags", requestPath: "/tags", wantStatus: http.StatusOK, validate: wantJSONArray},
		{operationID: "listJobs", method: http.MethodGet, specPath: "/jobs", requestPath: "/jobs", wantStatus: http.StatusOK, validate: wantJSONObject, bodyContains: `"pending_count"`},
		{operationID: "retryJob", method: http.MethodPost, specPath: "/jobs/{runID}/retry", requestPath: fmt.Sprintf("/jobs/%d/retry", retryRunID), wantStatus: http.StatusOK, bodyContains: `"retried":true`},
		{operationID: "cancelJob", method: http.MethodPost, specPath: "/jobs/{runID}/cancel", requestPath: fmt.Sprintf("/jobs/%d/cancel", cancelRunID), wantStatus: http.StatusOK, bodyContains: `"cancelled":true`},
		{operationID: "triggerBackup", method: http.MethodPost, specPath: "/backup/trigger", requestPath: "/backup/trigger", wantStatus: http.StatusServiceUnavailable, bodyContains: "Backups are not enabled"},
		{operationID: "triggerPurge", method: http.MethodPost, specPath: "/backup/purge", requestPath: "/backup/purge", wantStatus: http.StatusServiceUnavailable, bodyContains: "Backups are not enabled"},
		{operationID: "listDevices", method: http.MethodGet, specPath: "/devices", requestPath: "/devices", wantStatus: http.StatusOK, validate: wantJSONObject, bodyContains: `"devices"`},
		// public: no Authorization header, so the session used by the other
		// plans is not deleted.
		{operationID: "logout", method: http.MethodPost, specPath: "/logout", requestPath: "/logout", wantStatus: http.StatusNoContent, public: true},
		{operationID: "getSession", method: http.MethodGet, specPath: "/session", requestPath: "/session", wantStatus: http.StatusOK, validate: wantJSONObject, bodyContains: `"authenticated":true`},
		// tools/list proves the JSON-RPC method actually dispatched.
		{operationID: "mcpRequest", method: http.MethodPost, specPath: "/mcp", requestPath: "/mcp", body: `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, wantStatus: http.StatusOK, validate: wantJSONObject, bodyContains: `"list_todos"`},
		// no code/state: the callback renders its HTML error page.
		{operationID: "mastodonOAuthCallback", method: http.MethodGet, specPath: "/oauth/mastodon/callback", requestPath: "/oauth/mastodon/callback", wantStatus: http.StatusBadRequest, bodyContains: "Mastodon login failed"},
		{operationID: "jobStats", method: http.MethodGet, specPath: "/jobs/stats", requestPath: "/jobs/stats", wantStatus: http.StatusOK, validate: wantJSONObject, bodyContains: `"workers"`},
		// no autoTagger on the test server.
		{operationID: "generateAutoTags", method: http.MethodPost, specPath: "/notes/{id}/auto-tags", requestPath: notePath + "/auto-tags", wantStatus: http.StatusServiceUnavailable, bodyContains: "auto tag generation is not configured"},
		// chunked uploads: mediaService is nil, so start/chunk/finish answer
		// 503; status answers 200 with status "not_found" for an unknown
		// upload; cancel answers 404 for an unknown upload; pending lists
		// the (empty) unfinished sessions.
		{operationID: "chunkedUploadStart", method: http.MethodPost, specPath: "/notes/{id}/chunked/start", requestPath: notePath + "/chunked/start", body: `{}`, wantStatus: http.StatusServiceUnavailable, bodyContains: "media not configured"},
		{operationID: "chunkedUploadPending", method: http.MethodGet, specPath: "/notes/{id}/chunked/pending", requestPath: notePath + "/chunked/pending", wantStatus: http.StatusOK, validate: wantJSONArray},
		{operationID: "chunkedUploadStatus", method: http.MethodGet, specPath: "/notes/{id}/chunked/{uploadID}", requestPath: notePath + "/chunked/contract-missing", wantStatus: http.StatusOK, bodyContains: `"status":"not_found"`},
		{operationID: "chunkedUploadChunk", method: http.MethodPost, specPath: "/notes/{id}/chunked/{uploadID}/chunk", requestPath: notePath + "/chunked/contract-missing/chunk", wantStatus: http.StatusServiceUnavailable, bodyContains: "media not configured"},
		{operationID: "chunkedUploadFinish", method: http.MethodPost, specPath: "/notes/{id}/chunked/{uploadID}/finish", requestPath: notePath + "/chunked/contract-missing/finish", wantStatus: http.StatusServiceUnavailable, bodyContains: "media not configured"},
		{operationID: "chunkedUploadCancel", method: http.MethodPost, specPath: "/notes/{id}/chunked/{uploadID}/cancel", requestPath: notePath + "/chunked/contract-missing/cancel", wantStatus: http.StatusNotFound, bodyContains: "upload session not found"},
		// maintenance endpoints: the test server has no LLM/media/backup
		// backends, so all but delete-search-leftovers answer 503 with their
		// specific error text.
		{operationID: "reindexNotes", method: http.MethodPost, specPath: "/maintenance/reindex", requestPath: "/maintenance/reindex", wantStatus: http.StatusServiceUnavailable, bodyContains: "VSS or embedding client not available"},
		{operationID: "reindexOCR", method: http.MethodPost, specPath: "/maintenance/reindex-ocr", requestPath: "/maintenance/reindex-ocr", wantStatus: http.StatusServiceUnavailable, bodyContains: "OCR service not configured"},
		{operationID: "reindexAllOCR", method: http.MethodPost, specPath: "/maintenance/reindex-ocr-all", requestPath: "/maintenance/reindex-ocr-all", wantStatus: http.StatusServiceUnavailable, bodyContains: "OCR service not configured"},
		{operationID: "reindexSTT", method: http.MethodPost, specPath: "/maintenance/reindex-stt", requestPath: "/maintenance/reindex-stt", wantStatus: http.StatusServiceUnavailable, bodyContains: "STT service not configured"},
		{operationID: "reindexAllSTT", method: http.MethodPost, specPath: "/maintenance/reindex-stt-all", requestPath: "/maintenance/reindex-stt-all", wantStatus: http.StatusServiceUnavailable, bodyContains: "STT service not configured"},
		{operationID: "refreshAllAutoTags", method: http.MethodPost, specPath: "/maintenance/refresh-auto-tags", requestPath: "/maintenance/refresh-auto-tags", wantStatus: http.StatusServiceUnavailable, bodyContains: "Chat model not available for auto-tag refresh"},
		{operationID: "recalculateRecipeCategories", method: http.MethodPost, specPath: "/maintenance/recalculate-recipe-categories", requestPath: "/maintenance/recalculate-recipe-categories", wantStatus: http.StatusServiceUnavailable, bodyContains: "Embedding client not available"},
		{operationID: "deleteUnknownS3Files", method: http.MethodPost, specPath: "/maintenance/delete-unknown-s3-files", requestPath: "/maintenance/delete-unknown-s3-files", wantStatus: http.StatusServiceUnavailable, bodyContains: "Media not enabled"},
		{operationID: "deleteSearchLeftovers", method: http.MethodPost, specPath: "/maintenance/delete-search-leftovers", requestPath: "/maintenance/delete-search-leftovers", wantStatus: leftoversStatus, validate: func(t *testing.T, w *httptest.ResponseRecorder) {
			// 200 (VSS loaded) reports per-table orphan counts; 503 (no
			// VSS) reports the missing extension.
			if w.Code == http.StatusOK && !strings.Contains(w.Body.String(), "orphaned") {
				t.Errorf("delete-search-leftovers 200 body lacks per-table counts: %s", w.Body.String())
			}
			if w.Code == http.StatusServiceUnavailable && !strings.Contains(w.Body.String(), "VSS not available") {
				t.Errorf("delete-search-leftovers 503 body: %s", w.Body.String())
			}
		}},
		// system status endpoints always answer 200 and report the backend
		// state in the body; the asserted keys are specific to each payload.
		{operationID: "printerStatus", method: http.MethodGet, specPath: "/system/printer-status", requestPath: "/system/printer-status", wantStatus: http.StatusOK, validate: wantJSONObject, bodyContains: `"connected"`},
		{operationID: "aiStatus", method: http.MethodGet, specPath: "/system/ai-status", requestPath: "/system/ai-status", wantStatus: http.StatusOK, validate: wantJSONObject, bodyContains: `"all_ok"`},
		{operationID: "serverStats", method: http.MethodGet, specPath: "/system/stats", requestPath: "/system/stats", wantStatus: http.StatusOK, validate: wantJSONObject, bodyContains: `"total_notes"`},
		// Ingest endpoints authenticate with the ingest token, not the
		// session. These plans send the ingest token as bearer and probe the
		// authenticated boundary: audio/handwritten reach the media guard
		// (503 without media/STT/OCR backends), and web ingest runs its full
		// hermetic success path (201; the server never fetches the source
		// URL). The 401 boundary (no/wrong token, and a session token not
		// being accepted) is probed in TestRouteAuthBoundaries.
		{operationID: "ingestAudio", method: http.MethodPost, specPath: "/ingest/audio", requestPath: "/ingest/audio", wantStatus: http.StatusServiceUnavailable, bearer: s.ingestToken, bodyContains: "STT service not configured"},
		{operationID: "ingestAudioWithParent", method: http.MethodPost, specPath: "/ingest/audio/{parent_id}", requestPath: "/ingest/audio/123", wantStatus: http.StatusServiceUnavailable, bearer: s.ingestToken, bodyContains: "STT service not configured"},
		{operationID: "ingestAudioWithParentFlag", method: http.MethodPost, specPath: "/ingest/audio/{parent_id}/{flag}", requestPath: "/ingest/audio/123/date", wantStatus: http.StatusServiceUnavailable, bearer: s.ingestToken, bodyContains: "STT service not configured"},
		{operationID: "ingestHandwritten", method: http.MethodPost, specPath: "/ingest/handwritten", requestPath: "/ingest/handwritten", wantStatus: http.StatusServiceUnavailable, bearer: s.ingestToken, bodyContains: "OCR service not configured"},
		{operationID: "ingestHandwrittenWithParent", method: http.MethodPost, specPath: "/ingest/handwritten/{parent_id}", requestPath: "/ingest/handwritten/123", wantStatus: http.StatusServiceUnavailable, bearer: s.ingestToken, bodyContains: "OCR service not configured"},
		{operationID: "ingestHandwrittenWithParentFlag", method: http.MethodPost, specPath: "/ingest/handwritten/{parent_id}/{flag}", requestPath: "/ingest/handwritten/123/date", wantStatus: http.StatusServiceUnavailable, bearer: s.ingestToken, bodyContains: "OCR service not configured"},
		{operationID: "ingestWeb", method: http.MethodPost, specPath: "/ingest/web", requestPath: "/ingest/web", body: `{"url":"https://example.com/page","content":"clipped text","title":"Contract clip"}`, wantStatus: http.StatusCreated, bearer: s.ingestToken, validate: wantJSONObject, bodyContains: `"title":"Contract clip"`},
		{operationID: "getIngestToken", method: http.MethodGet, specPath: "/ingest/token", requestPath: "/ingest/token", wantStatus: http.StatusOK, validate: wantJSONObject, bodyContains: `"token":"contract-ingest-token"`},
	}

	covered := make(map[openAPIOperationKey]bool, len(plans))
	for _, plan := range plans {
		plan := plan
		t.Run(plan.operationID, func(t *testing.T) {
			key := openAPIOperationKey{method: plan.method, path: plan.specPath}
			op, ok := operations[key]
			if !ok {
				t.Errorf("plan references operation absent from spec: %s %s", plan.method, plan.specPath)
				return
			}
			if op.OperationID != plan.operationID {
				t.Errorf("operationId = %q, want %q for %s %s", op.OperationID, plan.operationID, plan.method, plan.specPath)
			}
			if covered[key] {
				t.Errorf("duplicate plan for %s %s", plan.method, plan.specPath)
			}
			covered[key] = true

			if plan.withMedia {
				s.mediaService = mediaSvc
			} else {
				s.mediaService = nil
			}
			authToken := token
			if plan.public {
				authToken = ""
			}
			if plan.bearer != "" {
				authToken = plan.bearer
			}
			w := doRequest(plan.method, plan.requestPath, plan.body, authToken)
			if w.Code != plan.wantStatus {
				t.Errorf("status = %d, want %d: %s", w.Code, plan.wantStatus, w.Body.String())
			}
			status := strconv.Itoa(w.Code)
			if _, ok := op.Responses[status]; !ok {
				documented := make([]string, 0, len(op.Responses))
				for code := range op.Responses {
					documented = append(documented, code)
				}
				sort.Strings(documented)
				t.Errorf("status %s is not documented for %s %s (documented: %s)", status, plan.method, plan.specPath, strings.Join(documented, ", "))
			}
			// Discriminating body assertions: the response must come from the
			// intended handler (real response text), not a status-colliding
			// route or an SPA HTML page.
			if plan.bodyContains != "" && !strings.Contains(w.Body.String(), plan.bodyContains) {
				t.Errorf("body %q does not contain %q", w.Body.String(), plan.bodyContains)
			}
			if plan.bodyNotContains != "" && strings.Contains(w.Body.String(), plan.bodyNotContains) {
				t.Errorf("body %q must not contain %q", w.Body.String(), plan.bodyNotContains)
			}
			if plan.validate != nil {
				plan.validate(t, w)
			}
		})
	}

	var missing []string
	for key := range operations {
		if !covered[key] {
			missing = append(missing, key.method+" "+key.path)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Errorf("documented operations without a contract plan: %s", strings.Join(missing, ", "))
	}
}
