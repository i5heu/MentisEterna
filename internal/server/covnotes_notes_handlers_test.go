package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/internal/db"
	"github.com/i5heu/MentisEterna/internal/llm"
	"github.com/i5heu/MentisEterna/pkg/notetype"
)

// HTTP-handler tests for the note handler files: health, list, create, update,
// delete, pin, privacy, ancestors, children, history, plugin actions, auto-tags,
// and the tag catalog. Error paths are exercised with closed databases and
// failing stubs — no network, no real LLM.

// covnotesPlainPlugin is a registered plugin WITHOUT ActionHandler, for
// the "no actions for this note type" dispatch branch.
type covnotesPlainPlugin struct{ manifest notetype.Manifest }

func (p *covnotesPlainPlugin) ID() string                         { return p.manifest.ID }
func (p *covnotesPlainPlugin) InitSchema(notetype.SchemaDB) error { return nil }
func (p *covnotesPlainPlugin) Manifest() notetype.Manifest        { return p.manifest }
func (p *covnotesPlainPlugin) CronJobs() []notetype.CronJob       { return nil }

// covnotesStubAutoTagger is a controllable llm.AutoTagger.
type covnotesStubAutoTagger struct {
	suggestion llm.AutoTagSuggestion
	err        error
	lastInput  llm.AutoTagSuggestionInput
	calls      int
}

func (g *covnotesStubAutoTagger) SuggestTags(input llm.AutoTagSuggestionInput) (llm.AutoTagSuggestion, error) {
	g.calls++
	g.lastInput = input
	return g.suggestion, g.err
}

// covnotesDoJSON performs a handler call with a JSON body and returns the recorder.
func covnotesDoJSON(t *testing.T, method, path, body string, handler func(http.ResponseWriter, *http.Request)) *httptest.ResponseRecorder {
	t.Helper()
	var r *http.Request
	if body == "" {
		r = httptest.NewRequest(method, path, nil)
	} else {
		r = httptest.NewRequest(method, path, strings.NewReader(body))
	}
	w := httptest.NewRecorder()
	handler(w, r)
	return w
}

func TestCovnotesHandleHealthMethodGuard(t *testing.T) {
	// Why: the health endpoint is unauthenticated; a wrong method must
	// still be rejected so probes can't mutate anything.
	s := newTestServer(t)
	w := covnotesDoJSON(t, http.MethodPost, "/health", "", s.handleHealth)
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /health = %d, want 405", w.Code)
	}
	w = covnotesDoJSON(t, http.MethodGet, "/health", "", s.handleHealth)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /health = %d, want 200", w.Code)
	}
	if !strings.Contains(w.Body.String(), `"ok"`) {
		t.Fatalf("health body = %q, want status ok", w.Body.String())
	}
}

func TestCovnotesListNotesOrderingAndError(t *testing.T) {
	// Why: the note list orders pinned notes first, then by recency — the
	// sidebar depends on it; the error path must 500, not return partial data.
	s := newTestServer(t)
	plain := helperCreateNoteRaw(t, s, `{"title":"Plain","body":"b"}`)
	pinned := helperCreateNoteRaw(t, s, `{"title":"Pinned","body":"b"}`)
	if _, err := s.db.Exec(`UPDATE notes SET pinned = 1 WHERE id = ?`, pinned.ID); err != nil {
		t.Fatalf("pin: %v", err)
	}

	w := covnotesDoJSON(t, http.MethodGet, "/notes", "", s.listNotes)
	if w.Code != http.StatusOK {
		t.Fatalf("listNotes = %d, want 200", w.Code)
	}
	var notes []NoteSummary
	if err := json.NewDecoder(w.Body).Decode(&notes); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(notes) != 2 {
		t.Fatalf("got %d notes, want 2", len(notes))
	}
	if notes[0].ID != pinned.ID {
		t.Fatalf("first note = %d, want pinned note %d first", notes[0].ID, pinned.ID)
	}
	if notes[1].ID != plain.ID {
		t.Fatalf("second note = %d, want %d", notes[1].ID, plain.ID)
	}

	// Closed DB → 500 via writeErr.
	d, err := db.OpenInMemory()
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	s2 := New(d, ":0", nil, nil, nil, nil, nil, nil)
	_ = d.Close()
	// Why: a broken database must surface as 500 so the UI shows an error
	// instead of an empty (misleading) list.
	w = covnotesDoJSON(t, http.MethodGet, "/notes", "", s2.listNotes)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("listNotes on closed DB = %d, want 500", w.Code)
	}
}

func TestCovnotesCreateNoteBadRequestAndErrors(t *testing.T) {
	// Why: plugin config validation errors must map to 400 (client
	// fixable), while infrastructure failures map to 500.
	s := newTestServer(t)
	plugin := &covnotesFakeConfigPlugin{
		covnotesFakePlugin: covnotesFakePlugin{manifest: notetype.Manifest{ID: "covnotes_create", Label: "Create Fake", HasConfig: true}},
		validateErr:        errors.New("config invalid: missing field"),
	}
	covnotesRegisterPlugin(t, plugin)

	// Invalid custom_data → 400 with the validator's message.
	w := covnotesDoJSON(t, http.MethodPost, "/notes",
		`{"title":"X","body":"","type":"covnotes_create","custom_data":{"bad":1}}`, s.createNote)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("invalid custom_data = %d, want 400 (body %q)", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "config invalid") {
		t.Fatalf("400 body = %q, want the validator message", w.Body.String())
	}

	// Malformed JSON body → 400 from decodeJSONBody.
	w = covnotesDoJSON(t, http.MethodPost, "/notes", `{not json`, s.createNote)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("malformed JSON = %d, want 400", w.Code)
	}

	// Valid config → 201 and the plugin's SaveConfig saw the payload.
	plugin.validateErr = nil
	plugin.loadConfig = json.RawMessage(`{"good":true}`)
	w = covnotesDoJSON(t, http.MethodPost, "/notes",
		`{"title":"X","body":"","type":"covnotes_create","custom_data":{"good":true}}`, s.createNote)
	if w.Code != http.StatusCreated {
		t.Fatalf("valid create = %d, want 201 (body %q)", w.Code, w.Body.String())
	}
	if string(plugin.savedConfig) != `{"good":true}` {
		t.Fatalf("SaveConfig got %s, want the custom_data payload", plugin.savedConfig)
	}
	var detail NoteDetail
	if err := json.NewDecoder(w.Body).Decode(&detail); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if detail.Plugin == nil || detail.Plugin.Config == nil {
		t.Fatalf("created note response missing plugin config: %+v", detail.Plugin)
	}

	// Infrastructure failure (closed DB) → 500.
	d, err := db.OpenInMemory()
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	s2 := New(d, ":0", nil, nil, nil, nil, nil, nil)
	_ = d.Close()
	w = covnotesDoJSON(t, http.MethodPost, "/notes", `{"title":"X","body":""}`, s2.createNote)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("create on closed DB = %d, want 500", w.Code)
	}
}

func TestCovnotesCreateNoteCoreDefaultsAndErrors(t *testing.T) {
	// Why: createNoteCore is shared by HTTP and MCP; its defaulting and
	// error typing must be identical on both paths.
	s := newTestServer(t)

	// Empty title and type are defaulted.
	n, err := s.createNoteCore(context.Background(), createNoteInput{})
	if err != nil {
		t.Fatalf("createNoteCore defaults: %v", err)
	}
	if n.Title != "Untitled" {
		t.Errorf("default title = %q, want Untitled", n.Title)
	}
	if n.Type != "standard" {
		t.Errorf("default type = %q, want standard", n.Type)
	}

	// Whitespace-only title also counts as user-absent → Untitled.
	n, err = s.createNoteCore(context.Background(), createNoteInput{Title: "   "})
	if err != nil {
		t.Fatalf("createNoteCore whitespace title: %v", err)
	}
	if n.Title != "Untitled" {
		t.Errorf("whitespace title = %q, want Untitled", n.Title)
	}

	// High-private flag and tags persist.
	n, err = s.createNoteCore(context.Background(), createNoteInput{Title: "T", HighPrivate: true, Tags: []string{"#Foo"}})
	if err != nil {
		t.Fatalf("createNoteCore flags: %v", err)
	}
	if !n.HighPrivate {
		t.Error("high_private not persisted")
	}
	if len(n.Tags) != 1 || n.Tags[0] != "foo" {
		t.Errorf("tags = %v, want [foo]", n.Tags)
	}

	// Invalid plugin config → *notetype.BadRequestError.
	plugin := &covnotesFakeConfigPlugin{
		covnotesFakePlugin: covnotesFakePlugin{manifest: notetype.Manifest{ID: "covnotes_core", Label: "Core Fake", HasConfig: true}},
		validateErr:        errors.New("nope"),
	}
	covnotesRegisterPlugin(t, plugin)
	_, err = s.createNoteCore(context.Background(), createNoteInput{Title: "T", Type: "covnotes_core", CustomData: json.RawMessage(`{"x":1}`)})
	var badReq *notetype.BadRequestError
	if !errors.As(err, &badReq) {
		t.Fatalf("invalid config error = %v, want BadRequestError", err)
	}

	// SaveConfig failure → plain error (500 class), not BadRequestError.
	plugin.validateErr = nil
	plugin.saveErr = errors.New("save exploded")
	_, err = s.createNoteCore(context.Background(), createNoteInput{Title: "T", Type: "covnotes_core", CustomData: json.RawMessage(`{"x":1}`)})
	if err == nil || errors.As(err, &badReq) {
		t.Fatalf("save error = %v, want a non-BadRequest error", err)
	}
	if !strings.Contains(err.Error(), "save exploded") {
		t.Fatalf("save error = %v, want the wrapped cause", err)
	}

	// Singleton conflict → BadRequestError.
	singleton := &covnotesFakePlugin{manifest: notetype.Manifest{ID: "covnotes_coresingle", Label: "Core Single", Singleton: true}}
	covnotesRegisterPlugin(t, singleton)
	if _, err := s.createNoteCore(context.Background(), createNoteInput{Title: "one", Type: "covnotes_coresingle"}); err != nil {
		t.Fatalf("first singleton: %v", err)
	}
	_, err = s.createNoteCore(context.Background(), createNoteInput{Title: "two", Type: "covnotes_coresingle"})
	if !errors.As(err, &badReq) {
		t.Fatalf("second singleton error = %v, want BadRequestError", err)
	}
}

func TestCovnotesUpdateNoteErrorPaths(t *testing.T) {
	// Why: updateNote has many guard branches (validation, singleton,
	// tree integrity, plugin save); each must map to the right status.
	s := newTestServer(t)
	n := helperCreateNoteRaw(t, s, `{"title":"U","body":"b"}`)

	// Malformed JSON → 400.
	w := covnotesDoJSON(t, http.MethodPut, fmt.Sprintf("/notes/%d", n.ID), `{bad`, s.updateNote)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("malformed JSON = %d, want 400", w.Code)
	}

	// Invalid id → 400.
	w = covnotesDoJSON(t, http.MethodPut, "/notes/abc", `{"title":"x"}`, s.updateNote)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("invalid id = %d, want 400", w.Code)
	}

	// Missing note → 404.
	w = covnotesDoJSON(t, http.MethodPut, "/notes/999999", `{"title":"x"}`, s.updateNote)
	if w.Code != http.StatusNotFound {
		t.Fatalf("missing note = %d, want 404", w.Code)
	}

	// Invalid plugin config → 400.
	plugin := &covnotesFakeConfigPlugin{
		covnotesFakePlugin: covnotesFakePlugin{manifest: notetype.Manifest{ID: "covnotes_update", Label: "Update Fake", HasConfig: true}},
		validateErr:        errors.New("bad config"),
	}
	covnotesRegisterPlugin(t, plugin)
	w = covnotesDoJSON(t, http.MethodPut, fmt.Sprintf("/notes/%d", n.ID),
		`{"title":"U","body":"","type":"covnotes_update","custom_data":{"x":1}}`, s.updateNote)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("invalid config = %d, want 400 (body %q)", w.Code, w.Body.String())
	}

	// Plugin SaveConfig failure → 500.
	plugin.validateErr = nil
	plugin.saveErr = errors.New("save exploded")
	w = covnotesDoJSON(t, http.MethodPut, fmt.Sprintf("/notes/%d", n.ID),
		`{"title":"U","body":"","type":"covnotes_update","custom_data":{"x":1}}`, s.updateNote)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("save failure = %d, want 500", w.Code)
	}

	// Self-parent → 400 (tree integrity).
	plugin.saveErr = nil
	w = covnotesDoJSON(t, http.MethodPut, fmt.Sprintf("/notes/%d", n.ID),
		fmt.Sprintf(`{"title":"U","body":"","parent_id":%d}`, n.ID), s.updateNote)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("self-parent = %d, want 400", w.Code)
	}

	// Valid move under a new parent persists parent_id.
	parent := helperCreateNoteRaw(t, s, `{"title":"P","body":"b"}`)
	w = covnotesDoJSON(t, http.MethodPut, fmt.Sprintf("/notes/%d", n.ID),
		fmt.Sprintf(`{"title":"U2","body":"new body","parent_id":%d,"tags":["moved"]}`, parent.ID), s.updateNote)
	if w.Code != http.StatusOK {
		t.Fatalf("valid update = %d, want 200 (body %q)", w.Code, w.Body.String())
	}
	var detail NoteDetail
	if err := json.NewDecoder(w.Body).Decode(&detail); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if detail.ParentID == nil || *detail.ParentID != parent.ID {
		t.Fatalf("parent_id = %v, want %d", detail.ParentID, parent.ID)
	}
	if detail.Title != "U2" || detail.Body != "new body" {
		t.Fatalf("updated fields = title %q body %q", detail.Title, detail.Body)
	}
	if len(detail.Tags) != 1 || detail.Tags[0] != "moved" {
		t.Fatalf("tags = %v, want [moved]", detail.Tags)
	}

	// Closed DB → 500 on the initial existence query.
	d, err := db.OpenInMemory()
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	s2 := New(d, ":0", nil, nil, nil, nil, nil, nil)
	_ = d.Close()
	w = covnotesDoJSON(t, http.MethodPut, "/notes/1", `{"title":"x"}`, s2.updateNote)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("update on closed DB = %d, want 500", w.Code)
	}
}

func TestCovnotesDeleteNoteDetachesChildren(t *testing.T) {
	// Why: deleting a parent must not orphan-delete its children — the FK
	// is ON DELETE SET NULL and the handler notifies the detached ids.
	s := newTestServer(t)
	parent := helperCreateNoteRaw(t, s, `{"title":"Parent","body":"b"}`)
	child := helperCreateNote(t, s, "Child", "b", &parent.ID)
	grandchild := helperCreateNote(t, s, "Grandchild", "b", &child.ID)

	w := covnotesDoJSON(t, http.MethodDelete, fmt.Sprintf("/notes/%d", parent.ID), "", s.deleteNote)
	if w.Code != http.StatusNoContent {
		t.Fatalf("delete = %d, want 204 (body %q)", w.Code, w.Body.String())
	}

	// Parent row is gone.
	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM notes WHERE id = ?`, parent.ID).Scan(&count); err != nil {
		t.Fatalf("count: %v", err)
	}
	if count != 0 {
		t.Fatal("deleted note still present")
	}
	// Child survives with parent_id cleared (SET NULL), grandchild untouched.
	var childParent sql.NullInt64
	if err := s.db.QueryRow(`SELECT parent_id FROM notes WHERE id = ?`, child.ID).Scan(&childParent); err != nil {
		t.Fatalf("load child: %v", err)
	}
	if childParent.Valid {
		t.Fatalf("child parent_id = %v, want NULL after parent delete", childParent.Int64)
	}
	var gcParent sql.NullInt64
	if err := s.db.QueryRow(`SELECT parent_id FROM notes WHERE id = ?`, grandchild.ID).Scan(&gcParent); err != nil {
		t.Fatalf("load grandchild: %v", err)
	}
	if !gcParent.Valid || gcParent.Int64 != child.ID {
		t.Fatalf("grandchild parent_id = %v, want %d", gcParent, child.ID)
	}

	// Deleting a missing note → 404.
	w = covnotesDoJSON(t, http.MethodDelete, "/notes/999999", "", s.deleteNote)
	if w.Code != http.StatusNotFound {
		t.Fatalf("delete missing = %d, want 404", w.Code)
	}

	// Invalid id → 400.
	w = covnotesDoJSON(t, http.MethodDelete, "/notes/xyz", "", s.deleteNote)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("delete invalid id = %d, want 400", w.Code)
	}

	// Closed DB → 500 on the DELETE itself.
	d, err := db.OpenInMemory()
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	s2 := New(d, ":0", nil, nil, nil, nil, nil, nil)
	res, err := d.Exec(`INSERT INTO notes (title) VALUES ('doomed')`)
	if err != nil {
		t.Fatalf("insert: %v", err)
	}
	doomedID, _ := res.LastInsertId()
	_ = d.Close()
	w = covnotesDoJSON(t, http.MethodDelete, fmt.Sprintf("/notes/%d", doomedID), "", s2.deleteNote)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("delete on closed DB = %d, want 500", w.Code)
	}
}

func TestCovnotesSetNotePin(t *testing.T) {
	// Why: pin toggling drives the sidebar order; every guard (method,
	// id, body, existence) must behave before the update lands.
	s := newTestServer(t)
	n := helperCreateNoteRaw(t, s, `{"title":"Pin Me","body":"b"}`)

	// Guard cases are non-mutating, so map order is irrelevant here.
	cases := map[string]struct {
		method, path, body string
		want               int
	}{
		"wrong method":   {http.MethodGet, fmt.Sprintf("/notes/%d/pin", n.ID), "", http.StatusMethodNotAllowed},
		"invalid id":     {http.MethodPost, "/notes/abc/pin", `{"pinned":true}`, http.StatusBadRequest},
		"malformed body": {http.MethodPost, fmt.Sprintf("/notes/%d/pin", n.ID), `{bad`, http.StatusBadRequest},
		"missing note":   {http.MethodPost, "/notes/999999/pin", `{"pinned":true}`, http.StatusNotFound},
	}
	for name, tc := range cases {
		// Why: each row pins one guard branch of the pin endpoint.
		t.Run(name, func(t *testing.T) {
			w := covnotesDoJSON(t, tc.method, tc.path, tc.body, s.setNotePin)
			if w.Code != tc.want {
				t.Fatalf("status = %d, want %d (body %q)", w.Code, tc.want, w.Body.String())
			}
		})
	}

	// Mutating cases run sequentially (NOT in the map above): map
	// iteration order is randomized, and the final state assertion
	// depends on which toggle ran last.
	w := covnotesDoJSON(t, http.MethodPost, fmt.Sprintf("/notes/%d/pin", n.ID), `{"pinned":true}`, s.setNotePin)
	if w.Code != http.StatusOK {
		t.Fatalf("pin = %d, want 200 (body %q)", w.Code, w.Body.String())
	}
	var detail NoteDetail
	if err := json.NewDecoder(w.Body).Decode(&detail); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !detail.Pinned {
		t.Fatal("pin response must carry pinned=true")
	}
	var pinned bool
	if err := s.db.QueryRow(`SELECT pinned FROM notes WHERE id = ?`, n.ID).Scan(&pinned); err != nil {
		t.Fatalf("load pinned: %v", err)
	}
	if !pinned {
		t.Fatal("note not pinned in DB after pin request")
	}

	w = covnotesDoJSON(t, http.MethodPost, fmt.Sprintf("/notes/%d/pin", n.ID), `{"pinned":false}`, s.setNotePin)
	if w.Code != http.StatusOK {
		t.Fatalf("unpin = %d, want 200 (body %q)", w.Code, w.Body.String())
	}
	if err := s.db.QueryRow(`SELECT pinned FROM notes WHERE id = ?`, n.ID).Scan(&pinned); err != nil {
		t.Fatalf("load pinned: %v", err)
	}
	if pinned {
		t.Fatal("note still pinned after unpin request")
	}
}

func TestCovnotesSetNotePrivacyGuards(t *testing.T) {
	// Why: the privacy flag is a safety boundary (remote LLMs must never
	// see these notes); its endpoint guards must be airtight.
	s := newTestServer(t)
	n := helperCreateNoteRaw(t, s, `{"title":"Priv","body":"b"}`)

	cases := map[string]struct {
		method, path, body string
		want               int
	}{
		"wrong method":   {http.MethodGet, fmt.Sprintf("/notes/%d/privacy", n.ID), "", http.StatusMethodNotAllowed},
		"invalid id":     {http.MethodPost, "/notes/abc/privacy", `{"high_private":true}`, http.StatusBadRequest},
		"malformed body": {http.MethodPost, fmt.Sprintf("/notes/%d/privacy", n.ID), `{bad`, http.StatusBadRequest},
		"missing note":   {http.MethodPost, "/notes/999999/privacy", `{"high_private":true}`, http.StatusNotFound},
	}
	for name, tc := range cases {
		// Why: each row pins one guard branch of the privacy endpoint.
		t.Run(name, func(t *testing.T) {
			w := covnotesDoJSON(t, tc.method, tc.path, tc.body, s.setNotePrivacy)
			if w.Code != tc.want {
				t.Fatalf("status = %d, want %d (body %q)", w.Code, tc.want, w.Body.String())
			}
		})
	}

	// Toggle on and off, verifying persistence each time.
	for _, want := range []bool{true, false} {
		w := covnotesDoJSON(t, http.MethodPost, fmt.Sprintf("/notes/%d/privacy", n.ID),
			fmt.Sprintf(`{"high_private":%v}`, want), s.setNotePrivacy)
		if w.Code != http.StatusOK {
			t.Fatalf("privacy toggle = %d, want 200", w.Code)
		}
		var got bool
		if err := s.db.QueryRow(`SELECT high_private FROM notes WHERE id = ?`, n.ID).Scan(&got); err != nil {
			t.Fatalf("load flag: %v", err)
		}
		if got != want {
			t.Fatalf("high_private = %v, want %v", got, want)
		}
		var detail NoteDetail
		if err := json.NewDecoder(w.Body).Decode(&detail); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if detail.HighPrivate != want {
			t.Fatalf("response high_private = %v, want %v", detail.HighPrivate, want)
		}
	}
}

func TestCovnotesGetNoteAncestors(t *testing.T) {
	// Why: breadcrumbs render the ancestor chain root-first; ordering or
	// termination bugs break navigation for every deep note.
	s := newTestServer(t)
	root := helperCreateNoteRaw(t, s, `{"title":"Root","body":"b"}`)
	mid := helperCreateNote(t, s, "Mid", "b", &root.ID)
	leaf := helperCreateNote(t, s, "Leaf", "b", &mid.ID)

	// Invalid id → 400.
	w := covnotesDoJSON(t, http.MethodGet, "/notes/abc/ancestors", "", s.getNoteAncestors)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("invalid id = %d, want 400", w.Code)
	}

	// Chain is root-first: [root, mid, leaf].
	w = covnotesDoJSON(t, http.MethodGet, fmt.Sprintf("/notes/%d/ancestors", leaf.ID), "", s.getNoteAncestors)
	if w.Code != http.StatusOK {
		t.Fatalf("ancestors = %d, want 200", w.Code)
	}
	var chain []NoteSummary
	if err := json.NewDecoder(w.Body).Decode(&chain); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(chain) != 3 {
		t.Fatalf("chain length = %d, want 3", len(chain))
	}
	wantIDs := []int64{root.ID, mid.ID, leaf.ID}
	for i, want := range wantIDs {
		if chain[i].ID != want {
			t.Fatalf("chain[%d] = %d, want %d (root-first order)", i, chain[i].ID, want)
		}
	}

	// Root note's chain is just itself.
	w = covnotesDoJSON(t, http.MethodGet, fmt.Sprintf("/notes/%d/ancestors", root.ID), "", s.getNoteAncestors)
	chain = nil
	if err := json.NewDecoder(w.Body).Decode(&chain); err != nil {
		t.Fatalf("decode root chain: %v", err)
	}
	if len(chain) != 1 || chain[0].ID != root.ID {
		t.Fatalf("root chain = %v, want [self]", chain)
	}

	// Missing note → 200 with an empty chain (nothing to walk).
	w = covnotesDoJSON(t, http.MethodGet, "/notes/999999/ancestors", "", s.getNoteAncestors)
	if w.Code != http.StatusOK {
		t.Fatalf("missing note ancestors = %d, want 200", w.Code)
	}
}

func TestCovnotesGetNoteChildren(t *testing.T) {
	// Why: the children feed powers thread panels; existence checks,
	// child counts, and error paths all live here.
	s := newTestServer(t)
	parent := helperCreateNoteRaw(t, s, `{"title":"P","body":"b"}`)
	childA := helperCreateNote(t, s, "A", "body a", &parent.ID)
	helperCreateNote(t, s, "B", "body b", &parent.ID)
	helperCreateNote(t, s, "A-child", "b", &childA.ID) // gives childA a child_count of 1

	// Invalid id → 400.
	w := covnotesDoJSON(t, http.MethodGet, "/notes/abc/children", "", s.getNoteChildren)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("invalid id = %d, want 400", w.Code)
	}

	// Missing parent → 404.
	w = covnotesDoJSON(t, http.MethodGet, "/notes/999999/children", "", s.getNoteChildren)
	if w.Code != http.StatusNotFound {
		t.Fatalf("missing parent = %d, want 404", w.Code)
	}

	// Children list with child_count populated.
	w = covnotesDoJSON(t, http.MethodGet, fmt.Sprintf("/notes/%d/children", parent.ID), "", s.getNoteChildren)
	if w.Code != http.StatusOK {
		t.Fatalf("children = %d, want 200", w.Code)
	}
	var children []ChildNote
	if err := json.NewDecoder(w.Body).Decode(&children); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(children) != 2 {
		t.Fatalf("got %d children, want 2", len(children))
	}
	for _, c := range children {
		if c.ID == childA.ID && c.ChildCount != 1 {
			t.Errorf("childA child_count = %d, want 1", c.ChildCount)
		}
		if c.ParentID == nil || *c.ParentID != parent.ID {
			t.Errorf("child %d parent_id = %v, want %d", c.ID, c.ParentID, parent.ID)
		}
	}

	// Closed DB → 500 on the existence query.
	d, err := db.OpenInMemory()
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	s2 := New(d, ":0", nil, nil, nil, nil, nil, nil)
	_ = d.Close()
	w = covnotesDoJSON(t, http.MethodGet, "/notes/1/children", "", s2.getNoteChildren)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("children on closed DB = %d, want 500", w.Code)
	}
}

func TestCovnotesGetNoteHistory(t *testing.T) {
	// Why: history powers the restore UI; entries must come back
	// newest-first and the guards must hold.
	s := newTestServer(t)
	n := helperCreateNoteRaw(t, s, `{"title":"H","body":"v1"}`)
	// Add two more revisions directly.
	for _, body := range []string{"v2", "v3"} {
		if _, err := s.db.Exec(`INSERT INTO updates (note_id, body) VALUES (?, ?)`, n.ID, body); err != nil {
			t.Fatalf("insert update: %v", err)
		}
	}

	// Invalid id → 400.
	w := covnotesDoJSON(t, http.MethodGet, "/notes/abc/history", "", s.getNoteHistory)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("invalid id = %d, want 400", w.Code)
	}

	// Missing note → 404.
	w = covnotesDoJSON(t, http.MethodGet, "/notes/999999/history", "", s.getNoteHistory)
	if w.Code != http.StatusNotFound {
		t.Fatalf("missing note = %d, want 404", w.Code)
	}

	// Newest first: v3, v2, v1.
	w = covnotesDoJSON(t, http.MethodGet, fmt.Sprintf("/notes/%d/history", n.ID), "", s.getNoteHistory)
	if w.Code != http.StatusOK {
		t.Fatalf("history = %d, want 200", w.Code)
	}
	var updates []NoteUpdate
	if err := json.NewDecoder(w.Body).Decode(&updates); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(updates) != 3 {
		t.Fatalf("got %d updates, want 3", len(updates))
	}
	wantBodies := []string{"v3", "v2", "v1"}
	for i, want := range wantBodies {
		if updates[i].Body != want {
			t.Fatalf("updates[%d].Body = %q, want %q (newest first)", i, updates[i].Body, want)
		}
		if updates[i].NoteID != n.ID {
			t.Fatalf("updates[%d].NoteID = %d, want %d", i, updates[i].NoteID, n.ID)
		}
	}

	// Closed DB → 500.
	d, err := db.OpenInMemory()
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	s2 := New(d, ":0", nil, nil, nil, nil, nil, nil)
	_ = d.Close()
	w = covnotesDoJSON(t, http.MethodGet, "/notes/1/history", "", s2.getNoteHistory)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("history on closed DB = %d, want 500", w.Code)
	}
}

func TestCovnotesHandlePluginActionGuards(t *testing.T) {
	// Why: the legacy action route shares the dispatcher; its own guards
	// (method, id, body) must reject bad input before dispatch.
	s := newTestServer(t)
	n := helperCreateNoteRaw(t, s, `{"title":"A","body":"b"}`)

	cases := map[string]struct {
		method, path, body string
		want               int
	}{
		"wrong method":   {http.MethodGet, fmt.Sprintf("/notes/%d/action", n.ID), "", http.StatusMethodNotAllowed},
		"invalid id":     {http.MethodPost, "/notes/abc/action", `{"action":"x"}`, http.StatusBadRequest},
		"malformed body": {http.MethodPost, fmt.Sprintf("/notes/%d/action", n.ID), `{bad`, http.StatusBadRequest},
		"missing note":   {http.MethodPost, "/notes/999999/action", `{"action":"x"}`, http.StatusNotFound},
	}
	for name, tc := range cases {
		// Why: each row pins one guard of the legacy action route.
		t.Run(name, func(t *testing.T) {
			w := covnotesDoJSON(t, tc.method, tc.path, tc.body, s.handlePluginAction)
			if w.Code != tc.want {
				t.Fatalf("status = %d, want %d (body %q)", w.Code, tc.want, w.Body.String())
			}
		})
	}
}

func TestCovnotesHandlePluginActionV2Guards(t *testing.T) {
	// Why: the v2 action route parses the action id from the path; its
	// guards must reject bad paths and bodies before dispatch.
	s := newTestServer(t)
	n := helperCreateNoteRaw(t, s, `{"title":"A","body":"b"}`)

	cases := map[string]struct {
		method, path, body string
		want               int
	}{
		"wrong method":        {http.MethodGet, fmt.Sprintf("/notes/%d/actions/x", n.ID), "", http.StatusMethodNotAllowed},
		"path without action": {http.MethodPost, fmt.Sprintf("/notes/%d", n.ID), `{}`, http.StatusBadRequest},
		"empty action id":     {http.MethodPost, fmt.Sprintf("/notes/%d/actions/", n.ID), `{}`, http.StatusBadRequest},
		"invalid note id":     {http.MethodPost, "/notes/abc/actions/x", `{}`, http.StatusBadRequest},
		"malformed body":      {http.MethodPost, fmt.Sprintf("/notes/%d/actions/x", n.ID), `{bad`, http.StatusBadRequest},
		"missing note":        {http.MethodPost, "/notes/999999/actions/x", `{}`, http.StatusNotFound},
	}
	for name, tc := range cases {
		// Why: each row pins one guard of the v2 action route.
		t.Run(name, func(t *testing.T) {
			w := covnotesDoJSON(t, tc.method, tc.path, tc.body, s.handlePluginActionV2)
			if w.Code != tc.want {
				t.Fatalf("status = %d, want %d (body %q)", w.Code, tc.want, w.Body.String())
			}
		})
	}
}

func TestCovnotesDispatchActionBranches(t *testing.T) {
	// Why: dispatchAction maps plugin outcomes to HTTP statuses; each
	// error type (unknown action, bad request, internal) has a distinct
	// status the frontend relies on.
	s := newTestServer(t)

	// Note whose type is not registered at all.
	res, err := s.db.Exec(`INSERT INTO notes (title, type) VALUES ('ghost', 'covnotes_ghost')`)
	if err != nil {
		t.Fatalf("insert ghost: %v", err)
	}
	ghostID, _ := res.LastInsertId()

	// Note of a registered type WITHOUT ActionHandler.
	plain := &covnotesPlainPlugin{manifest: notetype.Manifest{ID: "covnotes_plain", Label: "Plain"}}
	covnotesRegisterPlugin(t, plain)
	res, err = s.db.Exec(`INSERT INTO notes (title, type) VALUES ('plain', 'covnotes_plain')`)
	if err != nil {
		t.Fatalf("insert plain: %v", err)
	}
	plainID, _ := res.LastInsertId()

	// Note of a registered type WITH ActionHandler.
	actionPlugin := &covnotesFakePlugin{
		manifest: notetype.Manifest{
			ID: "covnotes_action", Label: "Action Fake", HasActions: true,
			Actions: []notetype.ActionMeta{{ID: "do", RefreshStrategy: "reload"}},
		},
	}
	covnotesRegisterPlugin(t, actionPlugin)
	res, err = s.db.Exec(`INSERT INTO notes (title, type) VALUES ('act', 'covnotes_action')`)
	if err != nil {
		t.Fatalf("insert act: %v", err)
	}
	actionID, _ := res.LastInsertId()

	cases := map[string]struct {
		noteID   int64
		actionID string
		setup    func()
		want     int
	}{
		"unregistered type is 404":      {ghostID, "do", nil, http.StatusNotFound},
		"plugin without handler is 404": {plainID, "do", nil, http.StatusNotFound},
		"unknown action is 404": {actionID, "nope", func() {
			actionPlugin.actionFunc = func(context.Context, *sql.DB, int, int64, string, json.RawMessage) (any, error) {
				return nil, notetype.ErrUnknownAction
			}
		}, http.StatusNotFound},
		"bad request error is 400": {actionID, "do", func() {
			actionPlugin.actionFunc = func(context.Context, *sql.DB, int, int64, string, json.RawMessage) (any, error) {
				return nil, &notetype.BadRequestError{Message: "bad params"}
			}
		}, http.StatusBadRequest},
		"internal error is 500": {actionID, "do", func() {
			actionPlugin.actionFunc = func(context.Context, *sql.DB, int, int64, string, json.RawMessage) (any, error) {
				return nil, errors.New("boom")
			}
		}, http.StatusInternalServerError},
		"success is 200 with result": {actionID, "do", func() {
			actionPlugin.actionFunc = func(_ context.Context, _ *sql.DB, _ int, noteID int64, action string, params json.RawMessage) (any, error) {
				if noteID != actionID {
					t.Errorf("HandleAction noteID = %d, want %d", noteID, actionID)
				}
				if action != "do" {
					t.Errorf("HandleAction action = %q, want do", action)
				}
				return map[string]any{"ok": true, "note_id": noteID}, nil
			}
		}, http.StatusOK},
	}
	for name, tc := range cases {
		// Why: each row pins one status mapping of the dispatcher.
		t.Run(name, func(t *testing.T) {
			if tc.setup != nil {
				tc.setup()
			}
			w := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/notes/%d/actions/%s", tc.noteID, tc.actionID), strings.NewReader(`{"params":{"a":1}}`))
			s.dispatchAction(w, r, tc.noteID, tc.actionID, json.RawMessage(`{"a":1}`))
			if w.Code != tc.want {
				t.Fatalf("status = %d, want %d (body %q)", w.Code, tc.want, w.Body.String())
			}
			if tc.want == http.StatusOK {
				var result map[string]any
				if err := json.NewDecoder(w.Body).Decode(&result); err != nil {
					t.Fatalf("decode result: %v", err)
				}
				if result["ok"] != true {
					t.Fatalf("result = %v, want ok:true", result)
				}
			}
			if tc.want == http.StatusBadRequest && !strings.Contains(w.Body.String(), "bad params") {
				t.Fatalf("400 body = %q, want the BadRequestError message", w.Body.String())
			}
		})
	}
}

func TestCovnotesHandlePluginActionV2Success(t *testing.T) {
	// Why: the full v2 route (path parsing → optional body → dispatch →
	// JSON result) must work end to end, including an empty body.
	s := newTestServer(t)
	plugin := &covnotesFakePlugin{
		manifest: notetype.Manifest{ID: "covnotes_v2", Label: "V2 Fake", HasActions: true,
			Actions: []notetype.ActionMeta{{ID: "ping", RefreshStrategy: "none"}}},
		actionFunc: func(_ context.Context, _ *sql.DB, _ int, noteID int64, action string, params json.RawMessage) (any, error) {
			return map[string]any{"pong": noteID, "action": action, "params": string(params)}, nil
		},
	}
	covnotesRegisterPlugin(t, plugin)
	res, err := s.db.Exec(`INSERT INTO notes (title, type) VALUES ('v2', 'covnotes_v2')`)
	if err != nil {
		t.Fatalf("insert: %v", err)
	}
	noteID, _ := res.LastInsertId()

	// With a params body.
	w := covnotesDoJSON(t, http.MethodPost, fmt.Sprintf("/notes/%d/actions/ping", noteID), `{"params":{"x":2}}`, s.handlePluginActionV2)
	if w.Code != http.StatusOK {
		t.Fatalf("v2 with body = %d, want 200 (body %q)", w.Code, w.Body.String())
	}
	var result map[string]any
	if err := json.NewDecoder(w.Body).Decode(&result); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if result["action"] != "ping" {
		t.Fatalf("result = %v, want action ping", result)
	}
	if !strings.Contains(fmt.Sprintf("%v", result["params"]), `"x":2`) {
		t.Fatalf("params not forwarded: %v", result["params"])
	}

	// With no body at all (r.Body nil / NoBody) — params stay nil.
	r := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/notes/%d/actions/ping", noteID), nil)
	w = httptest.NewRecorder()
	s.handlePluginActionV2(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("v2 without body = %d, want 200 (body %q)", w.Code, w.Body.String())
	}

	// Legacy route reaches the same dispatcher.
	w = covnotesDoJSON(t, http.MethodPost, fmt.Sprintf("/notes/%d/action", noteID), `{"action":"ping","params":{"y":3}}`, s.handlePluginAction)
	if w.Code != http.StatusOK {
		t.Fatalf("legacy action = %d, want 200 (body %q)", w.Code, w.Body.String())
	}
}

func TestCovnotesHandleAutoTagsBranches(t *testing.T) {
	// Why: the auto-tags endpoint coordinates generator, persistence, and
	// re-indexing; each failure mode has a distinct status.
	s := newTestServer(t)

	// No autoTagger configured → 503.
	n := helperCreateNoteRaw(t, s, `{"title":"T","body":"b"}`)
	w := covnotesDoJSON(t, http.MethodPost, fmt.Sprintf("/notes/%d/auto-tags", n.ID), "", s.handleAutoTags)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("no autoTagger = %d, want 503", w.Code)
	}

	// Wrong method → 405 (checked before the autoTagger guard? No — method
	// first). Verify with a configured tagger to isolate the method guard.
	gen := &covnotesStubAutoTagger{suggestion: llm.AutoTagSuggestion{NewTags: []string{"fresh"}}}
	s.autoTagger = gen
	w = covnotesDoJSON(t, http.MethodGet, fmt.Sprintf("/notes/%d/auto-tags", n.ID), "", s.handleAutoTags)
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("wrong method = %d, want 405", w.Code)
	}

	// Invalid id → 400.
	w = covnotesDoJSON(t, http.MethodPost, "/notes/abc/auto-tags", "", s.handleAutoTags)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("invalid id = %d, want 400", w.Code)
	}

	// Missing note → 404 (generator never called).
	w = covnotesDoJSON(t, http.MethodPost, "/notes/999999/auto-tags", "", s.handleAutoTags)
	if w.Code != http.StatusNotFound {
		t.Fatalf("missing note = %d, want 404", w.Code)
	}

	// Generator error → 500.
	gen.err = errors.New("model down")
	w = covnotesDoJSON(t, http.MethodPost, fmt.Sprintf("/notes/%d/auto-tags", n.ID), "", s.handleAutoTags)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("generator error = %d, want 500", w.Code)
	}

	// Success → 200 with the persisted tags; manual tags are excluded.
	gen.err = nil
	gen.suggestion = llm.AutoTagSuggestion{ExistingTags: []string{"fresh"}, NewTags: []string{"brand new"}}
	w = covnotesDoJSON(t, http.MethodPost, fmt.Sprintf("/notes/%d/auto-tags", n.ID), "", s.handleAutoTags)
	if w.Code != http.StatusOK {
		t.Fatalf("success = %d, want 200 (body %q)", w.Code, w.Body.String())
	}
	var resp struct {
		AutoTags []string `json:"auto_tags"`
	}
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(resp.AutoTags) != 2 {
		t.Fatalf("auto_tags = %v, want 2 tags", resp.AutoTags)
	}
	// The generator saw the note's title and body.
	if gen.lastInput.Title != "T" {
		t.Errorf("generator title = %q, want T", gen.lastInput.Title)
	}
}

func TestCovnotesHandleTags(t *testing.T) {
	// Why: the tag catalog feeds the tag picker; prefix filtering, the
	// empty-state shape ([] not null), and the method guard live here.
	s := newTestServer(t)
	helperCreateNoteRaw(t, s, `{"title":"A","body":"b","tags":["foo","bar"]}`)
	helperCreateNoteRaw(t, s, `{"title":"B","body":"b","tags":["foobar"]}`)

	// Wrong method → 405.
	w := covnotesDoJSON(t, http.MethodPost, "/tags", "", s.handleTags)
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /tags = %d, want 405", w.Code)
	}

	// No query → all tags sorted.
	w = covnotesDoJSON(t, http.MethodGet, "/tags", "", s.handleTags)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /tags = %d, want 200", w.Code)
	}
	var names []string
	if err := json.NewDecoder(w.Body).Decode(&names); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(names) != 3 || names[0] != "bar" || names[1] != "foo" || names[2] != "foobar" {
		t.Fatalf("tags = %v, want [bar foo foobar]", names)
	}

	// Prefix query filters.
	w = covnotesDoJSON(t, http.MethodGet, "/tags?q=fo", "", s.handleTags)
	names = nil
	if err := json.NewDecoder(w.Body).Decode(&names); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(names) != 2 || names[0] != "foo" || names[1] != "foobar" {
		t.Fatalf("filtered tags = %v, want [foo foobar]", names)
	}

	// No matches → [] (not null) so the frontend can iterate safely.
	w = covnotesDoJSON(t, http.MethodGet, "/tags?q=zzz", "", s.handleTags)
	if strings.TrimSpace(w.Body.String()) != "[]" {
		t.Fatalf("empty tag result = %q, want []", w.Body.String())
	}

	// Empty database → [] as well.
	s2 := newTestServer(t)
	w = covnotesDoJSON(t, http.MethodGet, "/tags", "", s2.handleTags)
	if strings.TrimSpace(w.Body.String()) != "[]" {
		t.Fatalf("empty DB tags = %q, want []", w.Body.String())
	}
}

func TestCovnotesGetNoteNotFoundAndInvalid(t *testing.T) {
	// Why: getNote's 404/400 guards protect every note-addressing client
	// from ambiguous responses.
	s := newTestServer(t)
	w := covnotesDoJSON(t, http.MethodGet, "/notes/999999", "", s.getNote)
	if w.Code != http.StatusNotFound {
		t.Fatalf("missing note = %d, want 404", w.Code)
	}
	w = covnotesDoJSON(t, http.MethodGet, "/notes/abc", "", s.getNote)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("invalid id = %d, want 400", w.Code)
	}

	// Closed DB → 500 (not 404): the error is not ErrNoRows.
	d, err := db.OpenInMemory()
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	s2 := New(d, ":0", nil, nil, nil, nil, nil, nil)
	_ = d.Close()
	w = covnotesDoJSON(t, http.MethodGet, "/notes/1", "", s2.getNote)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("getNote on closed DB = %d, want 500", w.Code)
	}
}
