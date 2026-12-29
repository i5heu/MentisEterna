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
}

type openAPIComponents struct {
	Schemas map[string]openAPISchema `json:"schemas"`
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
	doRequest := func(method, path, body string, authenticated bool) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if authenticated {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w
	}
	createNote := func(title string) NoteDetail {
		t.Helper()
		w := doRequest(http.MethodPost, "/notes", fmt.Sprintf(`{"title":%q,"body":"contract body"}`, title), true)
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

	plans := []specRequestPlan{
		{operationID: "health", method: http.MethodGet, specPath: "/health", requestPath: "/health", wantStatus: http.StatusOK, public: true},
		{operationID: "login", method: http.MethodPost, specPath: "/login", requestPath: "/login", body: `{"username":"admin","password":"testpass"}`, wantStatus: http.StatusOK, public: true},
		{operationID: "webauthnRegisterBegin", method: http.MethodGet, specPath: "/webauthn/register/begin", requestPath: "/webauthn/register/begin", wantStatus: http.StatusOK},
		{operationID: "webauthnRegisterFinish", method: http.MethodPost, specPath: "/webauthn/register/finish", requestPath: "/webauthn/register/finish", body: `{}`, wantStatus: http.StatusBadRequest},
		{operationID: "webauthnLoginBegin", method: http.MethodGet, specPath: "/webauthn/login/begin", requestPath: "/webauthn/login/begin", wantStatus: http.StatusOK, public: true},
		{operationID: "webauthnLoginFinish", method: http.MethodPost, specPath: "/webauthn/login/finish", requestPath: "/webauthn/login/finish", body: `{}`, wantStatus: http.StatusBadRequest, public: true},
		{operationID: "listNoteTypes", method: http.MethodGet, specPath: "/note-types", requestPath: "/note-types", wantStatus: http.StatusOK},
		{operationID: "listNotes", method: http.MethodGet, specPath: "/notes", requestPath: "/notes", wantStatus: http.StatusOK},
		{operationID: "createNote", method: http.MethodPost, specPath: "/notes", requestPath: "/notes", body: `{"title":"Spec created","body":"created by spec"}`, wantStatus: http.StatusCreated},
		{operationID: "searchNotes", method: http.MethodGet, specPath: "/notes/search", requestPath: "/notes/search", wantStatus: http.StatusBadRequest},
		{operationID: "getNote", method: http.MethodGet, specPath: "/notes/{id}", requestPath: notePath, wantStatus: http.StatusOK},
		{operationID: "updateNote", method: http.MethodPut, specPath: "/notes/{id}", requestPath: notePath, body: `{"title":"Contract updated","body":"updated body"}`, wantStatus: http.StatusOK},
		{operationID: "updateNoteContent", method: http.MethodPatch, specPath: "/notes/{id}", requestPath: notePath, body: `{"title":"Contract patched","body":"patched body"}`, wantStatus: http.StatusOK},
		{operationID: "deleteNote", method: http.MethodDelete, specPath: "/notes/{id}", requestPath: fmt.Sprintf("/notes/%d", deleted.ID), wantStatus: http.StatusNoContent},
		{operationID: "getNoteHistory", method: http.MethodGet, specPath: "/notes/{id}/history", requestPath: notePath + "/history", wantStatus: http.StatusOK},
		{operationID: "getNoteChildren", method: http.MethodGet, specPath: "/notes/{id}/children", requestPath: notePath + "/children", wantStatus: http.StatusOK},
		{operationID: "getNoteAncestors", method: http.MethodGet, specPath: "/notes/{id}/ancestors", requestPath: notePath + "/ancestors", wantStatus: http.StatusOK},
		{operationID: "getNoteRelated", method: http.MethodGet, specPath: "/notes/{id}/related", requestPath: notePath + "/related", wantStatus: http.StatusOK},
		{operationID: "setNotePin", method: http.MethodPost, specPath: "/notes/{id}/pin", requestPath: notePath + "/pin", body: `{"pinned":true}`, wantStatus: http.StatusOK},
		{operationID: "setNotePrivacy", method: http.MethodPost, specPath: "/notes/{id}/privacy", requestPath: notePath + "/privacy", body: `{"high_private":true}`, wantStatus: http.StatusOK},
		{operationID: "archiveChat", method: http.MethodPost, specPath: "/notes/chat", requestPath: "/notes/chat", body: `{}`, wantStatus: http.StatusBadRequest},
		{operationID: "pluginAction", method: http.MethodPost, specPath: "/notes/{id}/action", requestPath: notePath + "/action", body: `{"action":"missing"}`, wantStatus: http.StatusNotFound},
		{operationID: "pluginActionV2", method: http.MethodPost, specPath: "/notes/{id}/actions/{actionID}", requestPath: notePath + "/actions/missing", body: `{}`, wantStatus: http.StatusNotFound},
		{operationID: "uploadAttachment", method: http.MethodPost, specPath: "/notes/{id}/files", requestPath: notePath + "/files", wantStatus: http.StatusServiceUnavailable},
		{operationID: "uploadInlineFile", method: http.MethodPost, specPath: "/notes/{id}/files/inline", requestPath: notePath + "/files/inline", wantStatus: http.StatusServiceUnavailable},
		{operationID: "deleteAttachment", method: http.MethodDelete, specPath: "/notes/{id}/files/{fileID}", requestPath: notePath + "/files/99999", wantStatus: http.StatusServiceUnavailable},
		{operationID: "serveFile", method: http.MethodGet, specPath: "/file/{noteID}/{fileID}", requestPath: fmt.Sprintf("/file/%d/99999", standard.ID), wantStatus: http.StatusServiceUnavailable},
		{operationID: "headFile", method: http.MethodHead, specPath: "/file/{noteID}/{fileID}", requestPath: fmt.Sprintf("/file/%d/99999", standard.ID), wantStatus: http.StatusServiceUnavailable},
		{operationID: "getFileOCR", method: http.MethodGet, specPath: "/files/{fileID}/ocr", requestPath: "/files/99999/ocr", wantStatus: http.StatusNotFound, withMedia: true},
		{operationID: "triggerFileOCR", method: http.MethodPost, specPath: "/files/{fileID}/ocr", requestPath: "/files/99999/ocr", wantStatus: http.StatusServiceUnavailable},
		{operationID: "getFileSTT", method: http.MethodGet, specPath: "/files/{fileID}/stt", requestPath: "/files/99999/stt", wantStatus: http.StatusNotFound, withMedia: true},
		{operationID: "triggerFileSTT", method: http.MethodPost, specPath: "/files/{fileID}/stt", requestPath: "/files/99999/stt", wantStatus: http.StatusServiceUnavailable},
		{operationID: "listTags", method: http.MethodGet, specPath: "/tags", requestPath: "/tags", wantStatus: http.StatusOK},
		{operationID: "listJobs", method: http.MethodGet, specPath: "/jobs", requestPath: "/jobs", wantStatus: http.StatusOK},
		{operationID: "retryJob", method: http.MethodPost, specPath: "/jobs/{runID}/retry", requestPath: fmt.Sprintf("/jobs/%d/retry", retryRunID), wantStatus: http.StatusOK},
		{operationID: "cancelJob", method: http.MethodPost, specPath: "/jobs/{runID}/cancel", requestPath: fmt.Sprintf("/jobs/%d/cancel", cancelRunID), wantStatus: http.StatusOK},
		{operationID: "triggerBackup", method: http.MethodPost, specPath: "/backup/trigger", requestPath: "/backup/trigger", wantStatus: http.StatusServiceUnavailable},
		{operationID: "triggerPurge", method: http.MethodPost, specPath: "/backup/purge", requestPath: "/backup/purge", wantStatus: http.StatusServiceUnavailable},
		{operationID: "listDevices", method: http.MethodGet, specPath: "/devices", requestPath: "/devices", wantStatus: http.StatusOK},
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
			w := doRequest(plan.method, plan.requestPath, plan.body, !plan.public)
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
