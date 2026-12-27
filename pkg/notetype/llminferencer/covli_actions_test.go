package llminferencer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/pkg/notetype"
)

// TestCovliActionTestParamEdges pins the test action's input guards beyond
// the existing bad-request test: malformed params JSON is a 400, and a note
// whose endpoint cannot be resolved (provider without a default, no base
// URL) fails as a caller-visible 400 instead of dialing an empty URL.
func TestCovliActionTestParamEdges(t *testing.T) {
	db := testDB(t)
	noteID := createNote(t, db, "Inferencer", PluginID, 0)
	handler := notetype.Registry[PluginID].(notetype.ActionHandler)

	// Malformed params JSON.
	_, err := handler.HandleAction(context.Background(), db, 0, noteID, "test", json.RawMessage(`{oops`))
	var bad *notetype.BadRequestError
	if !errors.As(err, &bad) {
		t.Fatalf("malformed params must be a BadRequestError, got %T: %v", err, err)
	}

	// Unresolvable endpoint: plant a "compatible" row (no default endpoint)
	// with a tier model — SaveConfig rightly refuses to save this shape.
	if _, err := db.Exec(`INSERT INTO ct_llm_inferencer_config (note_id, provider, base_url, usages_json)
		VALUES (?, 'compatible', '', '{}')`, noteID); err != nil {
		t.Fatalf("plant config: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO ct_llm_inferencer_tiers (note_id, tier, model) VALUES (?, 'big', 'prov/big')`, noteID); err != nil {
		t.Fatalf("plant tier: %v", err)
	}
	_, err = handler.HandleAction(context.Background(), db, 0, noteID, "test", json.RawMessage(`{"tier":"big"}`))
	if !errors.As(err, &bad) {
		t.Fatalf("unresolvable endpoint must be a BadRequestError, got %T: %v", err, err)
	}
	if !strings.Contains(err.Error(), "no base URL") {
		t.Errorf("error must explain the missing endpoint, got %q", err.Error())
	}
}

// TestCovliActionListModelsEdges pins the list_models guards: an unsaved
// note and an unresolvable endpoint are 400s, and a provider failure maps to
// a 400 naming the action (not a 500).
func TestCovliActionListModelsEdges(t *testing.T) {
	allowPrivateLLMHosts(t)
	db := testDB(t)
	handler := notetype.Registry[PluginID].(notetype.ActionHandler)

	// No config row yet.
	fresh := createNote(t, db, "Fresh", PluginID, 0)
	_, err := handler.HandleAction(context.Background(), db, 0, fresh, "list_models", nil)
	var bad *notetype.BadRequestError
	if !errors.As(err, &bad) || !strings.Contains(err.Error(), "save the note's config") {
		t.Fatalf("unsaved note must be a BadRequestError, got %v", err)
	}

	// Unresolvable endpoint (compatible provider, no base URL).
	bare := createNote(t, db, "Bare", PluginID, 0)
	if _, err := db.Exec(`INSERT INTO ct_llm_inferencer_config (note_id, provider, base_url, usages_json)
		VALUES (?, 'compatible', '', '{}')`, bare); err != nil {
		t.Fatalf("plant config: %v", err)
	}
	if _, err := handler.HandleAction(context.Background(), db, 0, bare, "list_models", nil); err == nil {
		t.Fatal("unresolvable endpoint must fail list_models")
	} else if !errors.As(err, &bad) {
		t.Fatalf("must be a BadRequestError, got %T", err)
	}

	// Provider failure: 400 naming the action.
	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = fmt.Fprint(w, `{"error":"boom"}`)
	}))
	defer errSrv.Close()
	failNote := createNote(t, db, "Failing", PluginID, 0)
	saveCfg(t, db, failNote, fmt.Sprintf(`{"provider":"compatible","base_url":%q}`, errSrv.URL))
	_, err = handler.HandleAction(context.Background(), db, 0, failNote, "list_models", nil)
	if !errors.As(err, &bad) || !strings.Contains(err.Error(), "list models") {
		t.Fatalf("provider failure must be a BadRequestError naming the action, got %v", err)
	}
}

// TestCovliFetchProviderModelsEdges pins the catalog fetch directly: the
// 500-entry cap (with the uncapped total preserved for the "truncated"
// flag), malformed JSON, non-2xx errors carrying the called URL, and the
// Authorization header being absent without a key.
func TestCovliFetchProviderModelsEdges(t *testing.T) {
	allowPrivateLLMHosts(t)

	// Cap: 501 catalog entries truncate to 500, total stays 501.
	var b strings.Builder
	b.WriteString(`{"data":[`)
	for i := 0; i < 501; i++ {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `{"id":"m%03d"}`, i)
	}
	b.WriteString(`]}`)
	capSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, b.String())
	}))
	defer capSrv.Close()
	entries, total, err := fetchProviderModels(capSrv.URL, "")
	if err != nil {
		t.Fatalf("fetchProviderModels: %v", err)
	}
	if len(entries) != 500 || total != 501 {
		t.Errorf("cap = (%d entries, %d total), want (500, 501)", len(entries), total)
	}

	// Malformed JSON fails.
	badSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `not json`)
	}))
	defer badSrv.Close()
	if _, _, err := fetchProviderModels(badSrv.URL, ""); err == nil || !strings.Contains(err.Error(), "decode") {
		t.Errorf("malformed catalog must fail with a decode error, got %v", err)
	}

	// Non-2xx carries the called URL (the first thing to check on a 404).
	var gotAuth string
	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusNotFound)
		_, _ = fmt.Fprint(w, `{"error":"no such route"}`)
	}))
	defer errSrv.Close()
	_, _, err = fetchProviderModels(errSrv.URL, "sk-secret")
	if err == nil || !strings.Contains(err.Error(), errSrv.URL) || !strings.Contains(err.Error(), "404") {
		t.Errorf("error must carry the URL and status, got %v", err)
	}
	if gotAuth != "Bearer sk-secret" {
		t.Errorf("Authorization = %q, want the bearer key", gotAuth)
	}

	// Without a key no Authorization header is sent.
	noKeySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		_, _ = fmt.Fprint(w, `{"data":[]}`)
	}))
	defer noKeySrv.Close()
	if _, _, err := fetchProviderModels(noKeySrv.URL, ""); err != nil {
		t.Fatalf("fetchProviderModels: %v", err)
	}
	if gotAuth != "" {
		t.Errorf("keyless fetch must not send Authorization, got %q", gotAuth)
	}
}

// TestCovliActionClearAPIKeyDBError pins the clear action's failure path: a
// database error propagates as a server error (not a 400, not a silent
// success claiming the key is gone).
func TestCovliActionClearAPIKeyDBError(t *testing.T) {
	db := testDB(t)
	noteID := createNote(t, db, "Inferencer", PluginID, 0)
	saveCfg(t, db, noteID, `{"provider":"openrouter","api_key":"sk-x"}`)
	if err := db.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	handler := notetype.Registry[PluginID].(notetype.ActionHandler)
	_, err := handler.HandleAction(context.Background(), db, 0, noteID, "clear_api_key", nil)
	if err == nil {
		t.Fatal("clear_api_key on a closed database must error")
	}
	var bad *notetype.BadRequestError
	if errors.As(err, &bad) {
		t.Errorf("a server-side failure must not be a 400, got %v", err)
	}
}

// TestCovliTrimForJSON pins the response bounding helper: trimming, the
// exact boundary, the ellipsis cap, and rune-awareness for multi-byte text.
func TestCovliTrimForJSON(t *testing.T) {
	if got := trimForJSON("  hello  ", 10); got != "hello" {
		t.Errorf("short string = %q, want trimmed", got)
	}
	if got := trimForJSON(strings.Repeat("a", 10), 10); got != strings.Repeat("a", 10) {
		t.Errorf("exact boundary must be untouched, got %q", got)
	}
	if got := trimForJSON(strings.Repeat("b", 11), 10); got != strings.Repeat("b", 10)+"…" {
		t.Errorf("over-long string = %q, want cap + ellipsis", got)
	}
	if got := trimForJSON(strings.Repeat("ä", 11), 10); got != strings.Repeat("ä", 10)+"…" {
		t.Errorf("rune-aware cap broken: %q", got)
	}
}
