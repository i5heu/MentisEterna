package llminferencer

import (
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/internal/llm"
)

// TestCovliResolveNilDB pins the nil-database path: resolution degrades to
// the config.toml fallback (never a panic), and an unknown usage still
// errors — the harness dry-run contract.
func TestCovliResolveNilDB(t *testing.T) {
	client, res, err := ResolveChat(nil, "rss_classify")
	if err != nil {
		t.Fatalf("ResolveChat(nil): %v", err)
	}
	if client == nil {
		t.Fatal("nil db must still yield the config fallback client")
	}
	if res.Source != SourceConfig {
		t.Errorf("source = %q, want config fallback", res.Source)
	}
	if _, _, err := ResolveChat(nil, "no-such-usage"); err == nil {
		t.Error("unknown usage must error even with a nil db")
	}
}

// TestCovliResolveLocalPinUnknownUsage pins the local-pin branch's guard: a
// foreign row pinning an usage id outside the catalog must error (no client
// exists for it) instead of returning a nil client with a nil error.
func TestCovliResolveLocalPinUnknownUsage(t *testing.T) {
	db := testDB(t)
	noteID := createNote(t, db, "Inferencer", PluginID, 0)
	// Plant a foreign row directly (SaveConfig would drop the unknown id).
	if _, err := db.Exec(`INSERT INTO ct_llm_inferencer_config (note_id, provider, usages_json)
		VALUES (?, 'openrouter', '{"bogus-usage":{"local":true}}')`, noteID); err != nil {
		t.Fatalf("plant row: %v", err)
	}
	if _, _, err := ResolveChat(db, "bogus-usage"); err == nil {
		t.Error("a local pin on an unknown usage must error")
	}
}

// TestCovliResolveNoBaseURLError pins the endpoint-resolution failure: a
// note bound to a provider with no built-in default and no configured base
// URL cannot yield a client — the error must surface, not a client that
// dials a empty URL.
func TestCovliResolveNoBaseURLError(t *testing.T) {
	db := testDB(t)
	noteID := createNote(t, db, "Inferencer", PluginID, 0)
	// "compatible" has no default endpoint; plant the row directly since
	// SaveConfig rightly refuses to save it.
	if _, err := db.Exec(`INSERT INTO ct_llm_inferencer_config (note_id, provider, base_url, usages_json)
		VALUES (?, 'compatible', '', '{"chat":{"tier":"big"}}')`, noteID); err != nil {
		t.Fatalf("plant config: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO ct_llm_inferencer_tiers (note_id, tier, model) VALUES (?, 'big', 'prov/big')`, noteID); err != nil {
		t.Fatalf("plant tier: %v", err)
	}
	if _, _, err := ResolveChat(db, "chat"); err == nil || !strings.Contains(err.Error(), "no base URL") {
		t.Fatalf("missing base URL must error, got %v", err)
	}
}

// TestCovliResolveSecondNoteBindsOnly pins the legacy multi-note resolution
// when only the HIGHER id binds: it wins without a warning (the warning is
// for several notes binding the same usage, not for note count alone).
func TestCovliResolveSecondNoteBindsOnly(t *testing.T) {
	db := testDB(t)
	a := createNote(t, db, "A", PluginID, 0)
	saveCfg(t, db, a, `{"provider":"openrouter"}`) // binds nothing
	b := createNote(t, db, "B", PluginID, 0)
	saveCfg(t, db, b, `{"provider":"openrouter","usages":{"chat":{"model":"prov/chat"}}}`)

	client, res := resolveFor(t, db, "chat")
	if res.InferencerNoteID != b || client.Model != "prov/chat" {
		t.Fatalf("the binding note must win: %+v", res)
	}
	if res.Warning != "" {
		t.Errorf("no warning when only one note binds, got %q", res.Warning)
	}
}

// TestCovliLoadInferencerRowEdges pins the row loader's failure modes:
// missing row, corrupted usages_json, a dropped tiers table, and a closed
// database all surface distinctly.
func TestCovliLoadInferencerRowEdges(t *testing.T) {
	db := testDB(t)

	// No config row: ok=false, no error.
	if row, ok, err := loadInferencerRow(db, 424242); err != nil || ok || row != nil {
		t.Fatalf("missing row = (%v, %v, %v), want (nil, false, nil)", row, ok, err)
	}

	// Corrupted usages_json: error.
	noteID := createNote(t, db, "Inferencer", PluginID, 0)
	if _, err := db.Exec(`INSERT INTO ct_llm_inferencer_config (note_id, provider, usages_json) VALUES (?, 'openrouter', 'not-json{')`, noteID); err != nil {
		t.Fatalf("plant row: %v", err)
	}
	if _, _, err := loadInferencerRow(db, noteID); err == nil {
		t.Error("corrupted usages_json must error")
	}

	// Dropped tiers table: error (after a valid config row exists).
	db2 := testDB(t)
	note2 := createNote(t, db2, "Inferencer", PluginID, 0)
	saveCfg(t, db2, note2, `{"provider":"openrouter"}`)
	if _, err := db2.Exec(`DROP TABLE ct_llm_inferencer_tiers`); err != nil {
		t.Fatalf("drop: %v", err)
	}
	if _, _, err := loadInferencerRow(db2, note2); err == nil {
		t.Error("dropped tiers table must error")
	}

	// Closed database: error.
	closed := testDB(t)
	if err := closed.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if _, _, err := loadInferencerRow(closed, noteID); err == nil {
		t.Error("closed database must error")
	}
}

// TestCovliEffectiveBaseURLEdges pins the endpoint precedence directly:
// per-tier override > note base_url > provider default, with trimming, and
// the no-endpoint error for providers without a default.
func TestCovliEffectiveBaseURLEdges(t *testing.T) {
	row := &inferencerRow{
		NoteID:   7,
		Provider: ProviderOpenRouter,
		BaseURL:  "  https://note.example/api  ",
		Tiers: map[string]TierBinding{
			"big": {Model: "m", BaseURL: "  https://tier.example/api  "},
		},
	}
	// Per-tier override wins and is trimmed.
	if got, err := row.effectiveBaseURL("big"); err != nil || got != "https://tier.example/api" {
		t.Errorf("tier override = (%q, %v)", got, err)
	}
	// A tier without an override falls through to the note base_url.
	if got, err := row.effectiveBaseURL("small"); err != nil || got != "https://note.example/api" {
		t.Errorf("note base_url = (%q, %v)", got, err)
	}
	// An invalid tier name also falls through to the note base_url.
	if got, err := row.effectiveBaseURL("huge"); err != nil || got != "https://note.example/api" {
		t.Errorf("invalid tier fallthrough = (%q, %v)", got, err)
	}
	// No note base_url: the provider default applies.
	row.BaseURL = ""
	if got, err := row.effectiveBaseURL("small"); err != nil || got != providerDefaultBaseURL[ProviderOpenRouter] {
		t.Errorf("provider default = (%q, %v)", got, err)
	}
	// A provider without a default and no configured URL: error.
	row.Provider = ProviderCompatible
	if _, err := row.effectiveBaseURL("small"); err == nil {
		t.Error("compatible provider without any base URL must error")
	}
}

// TestCovliResolveDBErrors pins that infrastructure failures propagate
// through the resolver (a broken database must not silently fall back to the
// local LLM — that would misroute billable traffic).
func TestCovliResolveDBErrors(t *testing.T) {
	closed := testDB(t)
	if err := closed.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if _, _, err := ResolveChat(closed, "chat"); err == nil {
		t.Error("ResolveChat on a closed database must error")
	}
	if _, err := inferencerNotesWhere(closed, "1=1"); err == nil {
		t.Error("inferencerNotesWhere on a closed database must error")
	}
	if _, _, err := findBinding(closed, "chat"); err == nil {
		t.Error("findBinding on a closed database must error")
	}
}

// TestCovliNoteIsHighPrivateEdges pins the privacy flag reader's guards:
// nil db, non-positive ids, and missing notes are all "not private" (the
// guard only concerns notes that exist), while a database failure errors.
func TestCovliNoteIsHighPrivateEdges(t *testing.T) {
	db := testDB(t)

	if private, err := NoteIsHighPrivate(nil, 1); err != nil || private {
		t.Errorf("nil db = (%v, %v), want (false, nil)", private, err)
	}
	for _, id := range []int64{0, -3} {
		if private, err := NoteIsHighPrivate(db, id); err != nil || private {
			t.Errorf("id %d = (%v, %v), want (false, nil)", id, private, err)
		}
	}
	if private, err := NoteIsHighPrivate(db, 424242); err != nil || private {
		t.Errorf("missing note = (%v, %v), want (false, nil)", private, err)
	}

	closed := testDB(t)
	if err := closed.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if _, err := NoteIsHighPrivate(closed, 1); err == nil {
		t.Error("closed database must error")
	}
}

// TestCovliAnyNoteHighPrivateEdges pins the multi-note privacy scan: nil db,
// empty/id-less input, and non-private sets are all false; any private note
// flips it true; a database failure errors.
func TestCovliAnyNoteHighPrivateEdges(t *testing.T) {
	db := testDB(t)
	public := createNote(t, db, "Public", "standard", 0)
	private := createNote(t, db, "Private", "standard", 0)
	if _, err := db.Exec(`UPDATE notes SET high_private = 1 WHERE id = ?`, private); err != nil {
		t.Fatalf("mark private: %v", err)
	}

	if v, err := AnyNoteHighPrivate(nil, public); err != nil || v {
		t.Errorf("nil db = (%v, %v), want (false, nil)", v, err)
	}
	if v, err := AnyNoteHighPrivate(db); err != nil || v {
		t.Errorf("no ids = (%v, %v), want (false, nil)", v, err)
	}
	// Non-positive ids are ignored entirely.
	if v, err := AnyNoteHighPrivate(db, 0, -1); err != nil || v {
		t.Errorf("id-less input = (%v, %v), want (false, nil)", v, err)
	}
	if v, err := AnyNoteHighPrivate(db, public); err != nil || v {
		t.Errorf("public only = (%v, %v), want (false, nil)", v, err)
	}
	if v, err := AnyNoteHighPrivate(db, public, 0, private); err != nil || !v {
		t.Errorf("mixed with private = (%v, %v), want (true, nil)", v, err)
	}

	closed := testDB(t)
	if err := closed.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if _, err := AnyNoteHighPrivate(closed, public); err == nil {
		t.Error("closed database must error")
	}
}

// TestCovliResolveChatForNotesEdges pins the privacy guard's remaining
// routing edges: unknown usages error, a remote resolution over PUBLIC notes
// passes through untouched, and the downgrade warning names the note ids
// (non-positive ids filtered) so the user can find them.
func TestCovliResolveChatForNotesEdges(t *testing.T) {
	db := testDB(t)

	// Unknown usage: the resolution error propagates.
	if _, _, err := ResolveChatForNotes(db, "no-such-usage", 1); err == nil {
		t.Error("unknown usage must error")
	}

	// Remote binding over public notes: passes through as "note".
	inferencer := createNote(t, db, "Inferencer", PluginID, 0)
	saveCfg(t, db, inferencer, `{"provider":"openrouter","usages":{"chat":{"model":"prov/chat"}}}`)
	publicA := createNote(t, db, "PublicA", "standard", 0)
	publicB := createNote(t, db, "PublicB", "standard", 0)
	client, res, err := ResolveChatForNotes(db, "chat", publicA, publicB)
	if err != nil {
		t.Fatalf("ResolveChatForNotes: %v", err)
	}
	if res.Source != SourceNote || client.Model != "prov/chat" {
		t.Errorf("public notes must keep the remote routing: %+v", res)
	}

	// One private note among several: downgrade, and the warning names the
	// ids (0 filtered out) so the user can find the private note.
	private := createNote(t, db, "Private", "standard", 0)
	if _, err := db.Exec(`UPDATE notes SET high_private = 1 WHERE id = ?`, private); err != nil {
		t.Fatalf("mark private: %v", err)
	}
	client, res, err = ResolveChatForNotes(db, "chat", 0, publicA, private)
	if err != nil {
		t.Fatalf("ResolveChatForNotes (private): %v", err)
	}
	if res.Source != SourceConfig {
		t.Errorf("private note must downgrade to config, got %+v", res)
	}
	if client.Model != llm.FeatureModel("chat") {
		t.Errorf("downgrade must use the local feature client, got %q", client.Model)
	}
	wantIDs := formatIDList([]int64{publicA, private})
	if !strings.Contains(res.Warning, wantIDs) {
		t.Errorf("warning %q must name the note ids %q", res.Warning, wantIDs)
	}
	if strings.Contains(res.Warning, " 0") {
		t.Errorf("non-positive ids must be filtered from the warning: %q", res.Warning)
	}
}

// TestCovliFormatIDList pins the id-list rendering used in warnings.
func TestCovliFormatIDList(t *testing.T) {
	if got := formatIDList([]int64{1, 2, 3}); got != "1, 2, 3" {
		t.Errorf("formatIDList = %q", got)
	}
	if got := formatIDList(nil); got != "" {
		t.Errorf("formatIDList(nil) = %q, want empty", got)
	}
}
