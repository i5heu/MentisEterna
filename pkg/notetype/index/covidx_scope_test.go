package index

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	internaldb "github.com/i5heu/MentisEterna/internal/db"
	"github.com/i5heu/MentisEterna/pkg/notetype/plugintest"
)

// covidxInsertNote inserts a note with an optional parent and returns its ID.
func covidxInsertNote(t *testing.T, d *internaldb.DB, title string, parentID *int64) int64 {
	t.Helper()
	var res sql.Result
	var err error
	if parentID == nil {
		res, err = d.Exec(`INSERT INTO notes (title, type) VALUES (?, 'standard')`, title)
	} else {
		res, err = d.Exec(`INSERT INTO notes (title, type, parent_id) VALUES (?, 'standard', ?)`, title, *parentID)
	}
	if err != nil {
		t.Fatalf("insert note %q: %v", title, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("last insert id for %q: %v", title, err)
	}
	return id
}

// covidxInsertTag inserts a tag and returns its ID.
func covidxInsertTag(t *testing.T, d *internaldb.DB, name string) int64 {
	t.Helper()
	res, err := d.Exec(`INSERT INTO tags (name) VALUES (?)`, name)
	if err != nil {
		t.Fatalf("insert tag %q: %v", name, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("last insert id for tag %q: %v", name, err)
	}
	return id
}

// covidxTagUser attaches a user tag to a note.
func covidxTagUser(t *testing.T, d *internaldb.DB, noteID, tagID int64) {
	t.Helper()
	if _, err := d.Exec(`INSERT INTO tags_refs (note_id, tag_id) VALUES (?, ?)`, noteID, tagID); err != nil {
		t.Fatalf("insert user tag ref: %v", err)
	}
}

// covidxTagAuto attaches an auto tag to a note.
func covidxTagAuto(t *testing.T, d *internaldb.DB, noteID, tagID int64) {
	t.Helper()
	if _, err := d.Exec(`INSERT INTO auto_tags_refs (note_id, tag_id) VALUES (?, ?)`, noteID, tagID); err != nil {
		t.Fatalf("insert auto tag ref: %v", err)
	}
}

// covidxSortedIDs sorts IDs for order-insensitive comparison.
func covidxSortedIDs(ids []int64) []int64 {
	out := append([]int64(nil), ids...)
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

// TestCovidxLocalScopeIDs_Hierarchy covers the local-scope resolution: root
// notes, nested parents, siblings, and multi-level descendants.
func TestCovidxLocalScopeIDs_Hierarchy(t *testing.T) {
	t.Parallel()

	t.Run("RootNoteScopesAllRootsAndDescendants", func(t *testing.T) {
		// A root-level index note must see every root note plus all descendants; failure would hide sibling branches from a local index.
		d := plugintest.DB(t, &IndexPlugin{})
		rootA := covidxInsertNote(t, d, "Root A", nil)
		rootB := covidxInsertNote(t, d, "Root B", nil)
		childA := covidxInsertNote(t, d, "Child A", &rootA)
		grandA := covidxInsertNote(t, d, "Grand A", &childA)
		childB := covidxInsertNote(t, d, "Child B", &rootB)

		got, err := localScopeIDs(d.DB, rootA)
		if err != nil {
			t.Fatalf("localScopeIDs: %v", err)
		}
		want := []int64{rootA, rootB, childA, grandA, childB}
		if diff := cmp.Diff(covidxSortedIDs(want), covidxSortedIDs(got)); diff != "" {
			t.Fatalf("scope mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("ChildNoteScopesSiblingsAndTheirDescendants", func(t *testing.T) {
		// A nested index note must see its siblings and their descendants, but NOT its parent or unrelated roots; failure would leak out-of-branch notes into a local index.
		d := plugintest.DB(t, &IndexPlugin{})
		parent := covidxInsertNote(t, d, "Parent", nil)
		note := covidxInsertNote(t, d, "Note", &parent)
		sibling := covidxInsertNote(t, d, "Sibling", &parent)
		child := covidxInsertNote(t, d, "Child", &note)
		grandchild := covidxInsertNote(t, d, "Grandchild", &child)
		siblingChild := covidxInsertNote(t, d, "Sibling child", &sibling)
		unrelatedRoot := covidxInsertNote(t, d, "Unrelated", nil)
		unrelatedChild := covidxInsertNote(t, d, "Unrelated child", &unrelatedRoot)

		got, err := localScopeIDs(d.DB, note)
		if err != nil {
			t.Fatalf("localScopeIDs: %v", err)
		}
		want := []int64{note, sibling, child, grandchild, siblingChild}
		if diff := cmp.Diff(covidxSortedIDs(want), covidxSortedIDs(got)); diff != "" {
			t.Fatalf("scope mismatch (-want +got):\n%s", diff)
		}
		// The unrelated branch must be explicitly absent, not just unlisted.
		for _, id := range got {
			if id == unrelatedRoot || id == unrelatedChild || id == parent {
				t.Fatalf("scope contains out-of-branch note %d", id)
			}
		}
	})

	t.Run("LeafNoteWithParentScopesOnlySiblings", func(t *testing.T) {
		// A leaf note must scope to exactly its sibling group; failure would pull in ancestors or unrelated notes.
		d := plugintest.DB(t, &IndexPlugin{})
		parent := covidxInsertNote(t, d, "Parent", nil)
		note := covidxInsertNote(t, d, "Note", &parent)
		sibling := covidxInsertNote(t, d, "Sibling", &parent)

		got, err := localScopeIDs(d.DB, note)
		if err != nil {
			t.Fatalf("localScopeIDs: %v", err)
		}
		want := []int64{note, sibling}
		if diff := cmp.Diff(covidxSortedIDs(want), covidxSortedIDs(got)); diff != "" {
			t.Fatalf("scope mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("DeepChainTraversesAllLevels", func(t *testing.T) {
		// The BFS must traverse arbitrarily deep chains; failure would truncate deep branches.
		d := plugintest.DB(t, &IndexPlugin{})
		root := covidxInsertNote(t, d, "L0", nil)
		prev := root
		chain := []int64{root}
		for i := 1; i <= 5; i++ {
			id := covidxInsertNote(t, d, "Ln", &prev)
			chain = append(chain, id)
			prev = id
		}

		got, err := localScopeIDs(d.DB, root)
		if err != nil {
			t.Fatalf("localScopeIDs: %v", err)
		}
		if diff := cmp.Diff(covidxSortedIDs(chain), covidxSortedIDs(got)); diff != "" {
			t.Fatalf("scope mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("NonexistentNoteErrors", func(t *testing.T) {
		// An index note that does not exist must error, not silently return an empty scope.
		d := plugintest.DB(t, &IndexPlugin{})
		if _, err := localScopeIDs(d.DB, 999999); err == nil {
			t.Fatal("localScopeIDs for nonexistent note = nil, want error")
		}
	})
}

// TestCovidxBuildIndex_Modes covers global vs local mode and the selected-tags
// filter of buildIndex/queryTagIndex.
func TestCovidxBuildIndex_Modes(t *testing.T) {
	t.Parallel()

	// setup builds a two-branch hierarchy with tags inside and outside the local scope.
	setup := func(t *testing.T) (*internaldb.DB, int64, int64, int64) {
		d := plugintest.DB(t, &IndexPlugin{})
		parent := covidxInsertNote(t, d, "Parent", nil)
		inScope := covidxInsertNote(t, d, "In scope", &parent)
		outScopeRoot := covidxInsertNote(t, d, "Out root", nil)
		outScope := covidxInsertNote(t, d, "Out scope", &outScopeRoot)
		tagAlpha := covidxInsertTag(t, d, "alpha")
		tagBeta := covidxInsertTag(t, d, "beta")
		covidxTagUser(t, d, inScope, tagAlpha)
		covidxTagUser(t, d, outScope, tagAlpha)
		covidxTagAuto(t, d, outScope, tagBeta)
		return d, parent, inScope, outScope
	}

	t.Run("GlobalModeIncludesAllTaggedNotes", func(t *testing.T) {
		// Global mode must aggregate tags across the whole database; failure would hide notes from the global index.
		d, _, inScope, outScope := setup(t)
		entries, err := buildIndex(d.DB, inScope, Payload{Mode: "global"})
		if err != nil {
			t.Fatalf("buildIndex: %v", err)
		}
		if len(entries) != 2 {
			t.Fatalf("entries = %d, want 2 tags", len(entries))
		}
		// Entries are ordered by tag name.
		if entries[0].Tag != "alpha" || entries[1].Tag != "beta" {
			t.Fatalf("entry order = %q, %q, want alpha, beta", entries[0].Tag, entries[1].Tag)
		}
		if entries[0].Count != 2 {
			t.Fatalf("alpha count = %d, want 2 (both branches)", entries[0].Count)
		}
		noteIDs := []int64{entries[0].Notes[0].NoteID, entries[0].Notes[1].NoteID}
		if diff := cmp.Diff(covidxSortedIDs([]int64{inScope, outScope}), covidxSortedIDs(noteIDs)); diff != "" {
			t.Fatalf("alpha notes mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("LocalModeRestrictsToScope", func(t *testing.T) {
		// Local mode must exclude tagged notes outside the index note's branch; failure would leak other branches into a local index.
		d, parent, inScope, _ := setup(t)
		// The index note is "inScope"; its scope = {inScope} plus siblings (none) — parent is NOT included.
		entries, err := buildIndex(d.DB, inScope, Payload{Mode: "local"})
		if err != nil {
			t.Fatalf("buildIndex: %v", err)
		}
		if len(entries) != 1 || entries[0].Tag != "alpha" {
			t.Fatalf("entries = %+v, want only alpha", entries)
		}
		if entries[0].Count != 1 || entries[0].Notes[0].NoteID != inScope {
			t.Fatalf("alpha notes = %+v, want only in-scope note %d", entries[0].Notes, inScope)
		}
		_ = parent
	})

	t.Run("LocalModeFromRootSeesEverything", func(t *testing.T) {
		// A local index on a ROOT note scopes all roots + descendants, so it must match the global result here; failure would shrink root-level local indexes.
		d, parent, _, _ := setup(t)
		entries, err := buildIndex(d.DB, parent, Payload{Mode: "local"})
		if err != nil {
			t.Fatalf("buildIndex: %v", err)
		}
		if len(entries) != 2 {
			t.Fatalf("entries = %d, want both tags visible from a root-level local index", len(entries))
		}
	})

	t.Run("SelectedTagsFilter", func(t *testing.T) {
		// selected_tags must restrict the index to exactly those tags; failure would show unrequested tags.
		d, _, inScope, _ := setup(t)
		entries, err := buildIndex(d.DB, inScope, Payload{Mode: "global", SelectedTags: []string{"beta"}})
		if err != nil {
			t.Fatalf("buildIndex: %v", err)
		}
		if len(entries) != 1 || entries[0].Tag != "beta" {
			t.Fatalf("entries = %+v, want only beta", entries)
		}
		if entries[0].Source != "auto" || entries[0].AutoCount != 1 || entries[0].UserCount != 0 {
			t.Fatalf("beta entry = %+v, want auto-only source", entries[0])
		}
	})

	t.Run("SelectedTagsMatchingNothing", func(t *testing.T) {
		// A selected tag with no notes must yield an empty entry list, not an error.
		d, _, inScope, _ := setup(t)
		entries, err := buildIndex(d.DB, inScope, Payload{Mode: "global", SelectedTags: []string{"nonexistent"}})
		if err != nil {
			t.Fatalf("buildIndex: %v", err)
		}
		if len(entries) != 0 {
			t.Fatalf("entries = %+v, want empty", entries)
		}
	})

	t.Run("EmptyDatabaseYieldsNoEntries", func(t *testing.T) {
		// No tags at all must yield an empty (non-nil) entry list.
		d := plugintest.DB(t, &IndexPlugin{})
		noteID := covidxInsertNote(t, d, "Lonely", nil)
		entries, err := buildIndex(d.DB, noteID, Payload{Mode: "global"})
		if err != nil {
			t.Fatalf("buildIndex: %v", err)
		}
		if entries == nil || len(entries) != 0 {
			t.Fatalf("entries = %#v, want non-nil empty slice", entries)
		}
	})
}

// TestCovidxClassifyTagSource_Table covers all four source-classification
// branches.
func TestCovidxClassifyTagSource_Table(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		hasUser bool
		hasAuto bool
		want    string
	}{
		// Both sources must classify as mixed; failure would mislabel dually-tagged entries.
		"both": {hasUser: true, hasAuto: true, want: "mixed"},
		// User only.
		"user only": {hasUser: true, hasAuto: false, want: "user"},
		// Auto only.
		"auto only": {hasUser: false, hasAuto: true, want: "auto"},
		// Neither must classify as unknown; failure would mislabel untagged rows.
		"neither": {hasUser: false, hasAuto: false, want: "unknown"},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if got := classifyTagSource(tc.hasUser, tc.hasAuto); got != tc.want {
				t.Fatalf("classifyTagSource(%v, %v) = %q, want %q", tc.hasUser, tc.hasAuto, got, tc.want)
			}
		})
	}
}

// TestCovidxPlaceholders_Table covers the placeholder-list builder's edge cases.
func TestCovidxPlaceholders_Table(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		n    int
		want string
	}{
		// Zero must produce an empty string; failure would generate invalid SQL for empty filters.
		"zero": {n: 0, want: ""},
		// Negative must produce an empty string like zero.
		"negative": {n: -3, want: ""},
		// One placeholder has no comma.
		"one": {n: 1, want: "?"},
		// Multiple placeholders are comma-separated.
		"three": {n: 3, want: "?,?,?"},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if got := placeholders(tc.n); got != tc.want {
				t.Fatalf("placeholders(%d) = %q, want %q", tc.n, got, tc.want)
			}
		})
	}
}

// TestCovidxInt64sToAnys covers the int64-to-any conversion used by the scope
// query's parameter binding.
func TestCovidxInt64sToAnys(t *testing.T) {
	t.Parallel()

	// Empty input must yield an empty (non-nil) slice; failure would break the BFS parameter binding.
	if got := int64sToAnys(nil); got == nil || len(got) != 0 {
		t.Fatalf("int64sToAnys(nil) = %#v, want non-nil empty slice", got)
	}
	got := int64sToAnys([]int64{5, 6, 7})
	want := []any{int64(5), int64(6), int64(7)}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Fatalf("int64sToAnys mismatch (-want +got):\n%s", diff)
	}
}

// TestCovidxBuildView_Response covers BuildView's config reflection and error
// propagation.
func TestCovidxBuildView_Response(t *testing.T) {
	t.Parallel()

	p := &IndexPlugin{}
	ctx := context.Background()

	t.Run("ReflectsConfigAndEntries", func(t *testing.T) {
		// The view must echo the stored mode/selected_tags and carry the built entries; failure would desync the frontend from the saved config.
		d := plugintest.DB(t, p)
		noteID := plugintest.CreateNote(t, d, "Index", p)
		tagID := covidxInsertTag(t, d, "alpha")
		taggedNote := covidxInsertNote(t, d, "Tagged", nil)
		covidxTagUser(t, d, taggedNote, tagID)

		tx, err := d.Begin()
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		if err := p.SaveConfig(ctx, tx, 0, noteID, json.RawMessage(`{"mode":"global","selected_tags":["alpha"]}`)); err != nil {
			_ = tx.Rollback()
			t.Fatalf("SaveConfig: %v", err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatalf("commit: %v", err)
		}

		view, err := p.BuildView(ctx, d.DB, 0, noteID)
		if err != nil {
			t.Fatalf("BuildView: %v", err)
		}
		resp, ok := view.(*Response)
		if !ok {
			t.Fatalf("view type = %T, want *Response", view)
		}
		if resp.Mode != "global" {
			t.Fatalf("mode = %q, want global", resp.Mode)
		}
		if diff := cmp.Diff([]string{"alpha"}, resp.SelectedTags); diff != "" {
			t.Fatalf("selected tags mismatch (-want +got):\n%s", diff)
		}
		if len(resp.Entries) != 1 || resp.Entries[0].Tag != "alpha" || resp.Entries[0].Count != 1 {
			t.Fatalf("entries = %+v, want one alpha entry with 1 note", resp.Entries)
		}
	})

	t.Run("DefaultConfigWhenNoRow", func(t *testing.T) {
		// Without a stored config the view must fall back to global mode with no selection.
		d := plugintest.DB(t, p)
		noteID := plugintest.CreateNote(t, d, "Index", p)
		view, err := p.BuildView(ctx, d.DB, 0, noteID)
		if err != nil {
			t.Fatalf("BuildView: %v", err)
		}
		resp := view.(*Response)
		if resp.Mode != "global" {
			t.Fatalf("mode = %q, want global default", resp.Mode)
		}
		if len(resp.SelectedTags) != 0 {
			t.Fatalf("selected tags = %v, want empty", resp.SelectedTags)
		}
		if resp.Entries == nil {
			t.Fatal("entries must be non-nil even when empty")
		}
	})

	t.Run("ConfigLoadFailurePropagates", func(t *testing.T) {
		// A dropped config table must fail the view; failure would render a silent empty index over corrupt state.
		d := plugintest.DB(t, p)
		noteID := plugintest.CreateNote(t, d, "Index", p)
		if _, err := d.Exec(`DROP TABLE ct_index_config`); err != nil {
			t.Fatalf("drop table: %v", err)
		}
		if _, err := p.BuildView(ctx, d.DB, 0, noteID); err == nil {
			t.Fatal("BuildView with dropped ct_index_config = nil, want error")
		}
	})

	t.Run("LocalModeEndToEnd", func(t *testing.T) {
		// A local-mode view must restrict entries to the note's branch through the full BuildView path.
		d := plugintest.DB(t, p)
		noteID := plugintest.CreateNote(t, d, "Index", p)
		parent := covidxInsertNote(t, d, "Parent", nil)
		if _, err := d.Exec(`UPDATE notes SET parent_id = ? WHERE id = ?`, parent, noteID); err != nil {
			t.Fatalf("reparent index note: %v", err)
		}
		sibling := covidxInsertNote(t, d, "Sibling", &parent)
		outside := covidxInsertNote(t, d, "Outside", nil)
		tagID := covidxInsertTag(t, d, "alpha")
		covidxTagUser(t, d, sibling, tagID)
		covidxTagUser(t, d, outside, tagID)

		tx, err := d.Begin()
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		if err := p.SaveConfig(ctx, tx, 0, noteID, json.RawMessage(`{"mode":"local"}`)); err != nil {
			_ = tx.Rollback()
			t.Fatalf("SaveConfig: %v", err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatalf("commit: %v", err)
		}

		view, err := p.BuildView(ctx, d.DB, 0, noteID)
		if err != nil {
			t.Fatalf("BuildView: %v", err)
		}
		resp := view.(*Response)
		if resp.Mode != "local" {
			t.Fatalf("mode = %q, want local", resp.Mode)
		}
		if len(resp.Entries) != 1 {
			t.Fatalf("entries = %+v, want exactly one tag", resp.Entries)
		}
		entry := resp.Entries[0]
		if entry.Count != 1 || entry.Notes[0].NoteID != sibling {
			t.Fatalf("entry = %+v, want only the in-scope sibling %d", entry, sibling)
		}
	})
}

// TestCovidxEntryAggregation verifies per-entry count/source aggregation across
// user and auto tags in one pass.
func TestCovidxEntryAggregation(t *testing.T) {
	t.Parallel()

	d := plugintest.DB(t, &IndexPlugin{})
	noteID := covidxInsertNote(t, d, "Index note", nil)
	noteUser := covidxInsertNote(t, d, "User note", nil)
	noteAuto := covidxInsertNote(t, d, "Auto note", nil)
	noteBoth := covidxInsertNote(t, d, "Both note", nil)
	tagID := covidxInsertTag(t, d, "alpha")
	covidxTagUser(t, d, noteUser, tagID)
	covidxTagAuto(t, d, noteAuto, tagID)
	covidxTagUser(t, d, noteBoth, tagID)
	covidxTagAuto(t, d, noteBoth, tagID)

	entries, err := buildIndex(d.DB, noteID, Payload{Mode: "global"})
	if err != nil {
		t.Fatalf("buildIndex: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("entries = %d, want 1", len(entries))
	}
	entry := entries[0]
	want := IndexEntry{Tag: "alpha", Source: "mixed", Count: 3, UserCount: 2, AutoCount: 2}
	got := IndexEntry{Tag: entry.Tag, Source: entry.Source, Count: entry.Count, UserCount: entry.UserCount, AutoCount: entry.AutoCount}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Fatalf("entry aggregate mismatch (-want +got):\n%s", diff)
	}
	// Per-note sources must be classified individually.
	sources := map[int64]string{}
	for _, n := range entry.Notes {
		sources[n.NoteID] = n.Source
	}
	wantSources := map[int64]string{noteUser: "user", noteAuto: "auto", noteBoth: "mixed"}
	if diff := cmp.Diff(wantSources, sources, cmpopts.EquateEmpty()); diff != "" {
		t.Fatalf("per-note sources mismatch (-want +got):\n%s", diff)
	}
}
