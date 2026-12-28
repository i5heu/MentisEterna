package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/pkg/notetype"
	_ "github.com/i5heu/MentisEterna/pkg/notetype/builtins"
)

// initPluginSchemas runs the plugin InitSchema loop that Server.Start
// performs — unit tests construct the server via New() and never Start it.
func initPluginSchemas(t *testing.T, s *Server) {
	t.Helper()
	for _, plugin := range notetype.Registry {
		if err := plugin.InitSchema(s.db.DB); err != nil {
			t.Fatalf("init schema for %s: %v", plugin.ID(), err)
		}
	}
}

// A JSON null custom_data must count as "no config sent". The frontend
// sends custom_data: null whenever its customData ref is null — e.g. after
// a failed note fetch fell back to the config-less sidebar summary — and
// a plugin's delete-then-insert SaveConfig turns that null payload into a
// full wipe of the persisted config. These tests pin the distinction:
// null/omitted preserves, an explicit empty payload clears.
func TestUpdateNoteNullCustomDataPreservesPluginConfig(t *testing.T) {
	s := newTestServer(t)
	initPluginSchemas(t, s)
	created := helperCreateNoteRaw(t, s, `{"title":"T","body":"","type":"table","custom_data":{"columns":[{"key":"c1","name":"A"},{"key":"c2","name":"B"}],"rows":[{"key":"r1","cells":{"c1":"x","c2":"y"}}]}}`)

	getConfig := func() string {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/notes/%d", created.ID), nil)
		w := httptest.NewRecorder()
		s.getNote(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("getNote: expected 200, got %d", w.Code)
		}
		var n NoteDetail
		if err := json.NewDecoder(w.Body).Decode(&n); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if n.Plugin == nil {
			t.Fatal("getNote: plugin detail missing")
		}
		raw, _ := json.Marshal(n.Plugin.Config)
		return string(raw)
	}

	put := func(payload string) {
		t.Helper()
		r := httptest.NewRequest(http.MethodPut, fmt.Sprintf("/notes/%d", created.ID), strings.NewReader(payload))
		w := httptest.NewRecorder()
		s.updateNote(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("updateNote: expected 200, got %d: %s", w.Code, w.Body.String())
		}
	}

	before := getConfig()
	if !strings.Contains(before, `"x"`) {
		t.Fatalf("setup: config missing grid data: %s", before)
	}

	// 1. Explicit JSON null — the destructive case.
	put(`{"title":"T2","body":"","type":"table","custom_data":null}`)
	if after := getConfig(); after != before {
		t.Errorf("null custom_data wiped the config:\nbefore: %s\nafter:  %s", before, after)
	}

	// 2. Field omitted entirely — must also preserve.
	put(`{"title":"T3","body":"","type":"table"}`)
	if after := getConfig(); after != before {
		t.Errorf("omitted custom_data wiped the config:\nbefore: %s\nafter:  %s", before, after)
	}

	// 3. An explicit empty payload still clears the grid.
	put(`{"title":"T4","body":"","type":"table","custom_data":{"columns":[],"rows":[]}}`)
	if after := getConfig(); after == before {
		t.Errorf("explicit empty config did not clear the grid: %s", after)
	}
}

// The same null-wipe exists on the create path: creating a plugin note
// with custom_data: null must not fail validation or persist anything
// surprising — it is simply "no config".
func TestCreateNoteNullCustomDataIsAbsent(t *testing.T) {
	s := newTestServer(t)
	initPluginSchemas(t, s)
	n := helperCreateNoteRaw(t, s, `{"title":"T","body":"","type":"table","custom_data":null}`)
	if n.Type != "table" {
		t.Fatalf("type: got %q, want table", n.Type)
	}
	r := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/notes/%d", n.ID), nil)
	w := httptest.NewRecorder()
	s.getNote(w, r)
	var detail NoteDetail
	if err := json.NewDecoder(w.Body).Decode(&detail); err != nil {
		t.Fatalf("decode: %v", err)
	}
	raw, _ := json.Marshal(detail.Plugin.Config)
	if strings.Contains(string(raw), `"columns":[{`) {
		t.Errorf("null custom_data created config rows: %s", raw)
	}
}
