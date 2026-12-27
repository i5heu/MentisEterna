package home

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/i5heu/MentisEterna/internal/db"
	"github.com/i5heu/MentisEterna/pkg/notetype"
	"github.com/i5heu/MentisEterna/pkg/notetype/plugintest"
)

// covhomeNote inserts a note with an explicit created_at (the dashboard's
// recency stats compare ISO timestamps lexicographically).
func covhomeNote(t *testing.T, d *db.DB, title, noteType, createdAt string) int64 {
	t.Helper()
	res, err := d.Exec(`INSERT INTO notes (title, type, created_at) VALUES (?, ?, ?)`, title, noteType, createdAt)
	if err != nil {
		t.Fatalf("insert note: %v", err)
	}
	id, _ := res.LastInsertId()
	return id
}

// TestCovhomeBuildViewDashboard pins the landing-page contract: recent
// notes come newest-first with the LATEST update's body, the result is
// capped at 10, and the stats count notes, updates, task statuses, and the
// 7/30-day recency windows. Failure mode prevented: a dashboard that shows
// stale bodies, unbounded lists, or wrong counters.
func TestCovhomeBuildViewDashboard(t *testing.T) {
	d := plugintest.DB(t, &HomePlugin{})
	ctx := context.Background()
	now := time.Now().UTC()

	// Task counters read ct_task_config best-effort; create a minimal
	// stand-in with the status column the stats query filters on.
	if _, err := d.Exec(`CREATE TABLE ct_task_config (note_id INTEGER PRIMARY KEY, status TEXT NOT NULL DEFAULT 'todo')`); err != nil {
		t.Fatalf("create task stand-in: %v", err)
	}

	fresh := covhomeNote(t, d, "Fresh", "standard", now.Format("2006-01-02T15:04:05.000Z"))
	tenDays := covhomeNote(t, d, "TenDays", "standard", now.Add(-10*24*time.Hour).Format("2006-01-02T15:04:05.000Z"))
	old := covhomeNote(t, d, "Old", "standard", "2020-01-01T00:00:00.000Z")

	// Bodies live in updates; the latest update wins for both body and
	// the updated_at ordering key.
	if _, err := d.Exec(`INSERT INTO updates (note_id, body, created_at) VALUES (?, 'first body', ?)`,
		fresh, now.Add(-2*time.Hour).Format("2006-01-02T15:04:05.000Z")); err != nil {
		t.Fatalf("insert update 1: %v", err)
	}
	if _, err := d.Exec(`INSERT INTO updates (note_id, body, created_at) VALUES (?, 'latest body', ?)`,
		fresh, now.Add(-1*time.Hour).Format("2006-01-02T15:04:05.000Z")); err != nil {
		t.Fatalf("insert update 2: %v", err)
	}
	if _, err := d.Exec(`INSERT INTO updates (note_id, body, created_at) VALUES (?, 'ten days body', ?)`,
		tenDays, now.Add(-10*24*time.Hour).Format("2006-01-02T15:04:05.000Z")); err != nil {
		t.Fatalf("insert update 3: %v", err)
	}
	// old deliberately has NO updates row: body must fall back to '' and
	// updated_at to the note's own created_at (LEFT JOIN + COALESCE).

	taskID := 1000
	for status, n := range map[string]int{"todo": 2, "in_progress": 1, "done": 3} {
		for i := 0; i < n; i++ {
			taskID++
			if _, err := d.Exec(`INSERT INTO ct_task_config (note_id, status) VALUES (?, ?)`, taskID, status); err != nil {
				t.Fatalf("insert task %s: %v", status, err)
			}
		}
	}

	viewAny, err := (&HomePlugin{}).BuildView(ctx, d.DB, 0, 1)
	if err != nil {
		t.Fatalf("BuildView: %v", err)
	}
	view, ok := viewAny.(*HomeData)
	if !ok {
		t.Fatalf("BuildView returned %T, want *HomeData", viewAny)
	}

	if len(view.RecentNotes) != 3 {
		t.Fatalf("recent notes = %d, want 3", len(view.RecentNotes))
	}
	// Newest activity first: fresh (latest update) → tenDays → old.
	if view.RecentNotes[0].ID != fresh || view.RecentNotes[1].ID != tenDays || view.RecentNotes[2].ID != old {
		t.Errorf("recent order wrong: %+v", view.RecentNotes)
	}
	if view.RecentNotes[0].Body != "latest body" {
		t.Errorf("body must come from the LATEST update, got %q", view.RecentNotes[0].Body)
	}
	if view.RecentNotes[2].Body != "" {
		t.Errorf("note without updates must have empty body, got %q", view.RecentNotes[2].Body)
	}
	if view.RecentNotes[2].UpdatedAt != "2020-01-01T00:00:00.000Z" {
		t.Errorf("updated_at must fall back to created_at, got %q", view.RecentNotes[2].UpdatedAt)
	}

	st := view.Stats
	if st.TotalNotes != 3 {
		t.Errorf("total_notes = %d, want 3", st.TotalNotes)
	}
	if st.TotalUpdates != 3 {
		t.Errorf("total_updates = %d, want 3", st.TotalUpdates)
	}
	if st.TasksTodo != 2 || st.TasksInProgress != 1 || st.TasksDone != 3 {
		t.Errorf("task counters = %+v, want 2/1/3", st)
	}
	// Recency windows: fresh in both, tenDays only in 30, old in neither.
	if st.NotesLast7Days != 1 {
		t.Errorf("notes_last_7_days = %d, want 1", st.NotesLast7Days)
	}
	if st.NotesLast30Days != 2 {
		t.Errorf("notes_last_30_days = %d, want 2", st.NotesLast30Days)
	}
	if view.MindDump != "" {
		t.Errorf("mind_dump must always be empty (frontend-owned), got %q", view.MindDump)
	}
}

// TestCovhomeRecentNotesLimit pins the cap: more notes than the limit must
// truncate to the newest ones, and an empty database yields a non-nil empty
// list (the frontend ranges over it without a nil check).
func TestCovhomeRecentNotesLimit(t *testing.T) {
	d := plugintest.DB(t, &HomePlugin{})

	// Empty database: non-nil empty slice, no error.
	notes, err := loadRecentNotes(d.DB, 10)
	if err != nil {
		t.Fatalf("loadRecentNotes empty: %v", err)
	}
	if notes == nil || len(notes) != 0 {
		t.Fatalf("empty db must yield a non-nil empty slice, got %#v", notes)
	}

	for i := 0; i < 15; i++ {
		covhomeNote(t, d, fmt.Sprintf("N%02d", i), "standard",
			time.Now().UTC().Add(time.Duration(i)*time.Minute).Format("2006-01-02T15:04:05.000Z"))
	}
	notes, err = loadRecentNotes(d.DB, 10)
	if err != nil {
		t.Fatalf("loadRecentNotes: %v", err)
	}
	if len(notes) != 10 {
		t.Fatalf("limit not applied: got %d notes, want 10", len(notes))
	}
	// The newest note (highest minute offset) leads the list.
	if notes[0].Title != "N14" {
		t.Errorf("newest note must lead, got %q", notes[0].Title)
	}
}

// TestCovhomeErrorPaths pins that database failures propagate as errors
// instead of rendering an empty (lying) dashboard.
func TestCovhomeErrorPaths(t *testing.T) {
	d := plugintest.DB(t, &HomePlugin{})
	if _, err := d.Exec(`DROP TABLE notes`); err != nil {
		t.Fatalf("drop notes: %v", err)
	}

	if _, err := loadRecentNotes(d.DB, 10); err == nil {
		t.Error("loadRecentNotes against a dropped notes table must error")
	}
	if _, err := computeHomeStats(d.DB); err == nil {
		t.Error("computeHomeStats against a dropped notes table must error")
	}
	if _, err := (&HomePlugin{}).BuildView(context.Background(), d.DB, 0, 1); err == nil {
		t.Error("BuildView must propagate the database error")
	}
}

// TestCovhomeStatsWithoutTaskTable pins the best-effort task counters: a
// database without the task plugin's table reads as zero, not an error.
func TestCovhomeStatsWithoutTaskTable(t *testing.T) {
	d := plugintest.DB(t, &HomePlugin{})
	covhomeNote(t, d, "Only", "standard", time.Now().UTC().Format("2006-01-02T15:04:05.000Z"))

	st, err := computeHomeStats(d.DB)
	if err != nil {
		t.Fatalf("computeHomeStats without ct_task_config: %v", err)
	}
	if st.TasksTodo != 0 || st.TasksInProgress != 0 || st.TasksDone != 0 {
		t.Errorf("missing task table must read as zero counters, got %+v", st)
	}
	if st.TotalNotes != 1 || st.NotesLast7Days != 1 || st.NotesLast30Days != 1 {
		t.Errorf("note counters wrong: %+v", st)
	}
}

// TestCovhomeActionAlwaysUnknown pins the view-only contract: the
// mind_dump action is frontend-handled, so every backend action dispatch
// returns an error wrapping notetype.ErrUnknownAction (HTTP 404).
func TestCovhomeActionAlwaysUnknown(t *testing.T) {
	d := plugintest.DB(t, &HomePlugin{})
	p := &HomePlugin{}
	for _, action := range []string{"mind_dump", "nope", ""} {
		_, err := p.HandleAction(context.Background(), d.DB, 0, 1, action, nil)
		if !errors.Is(err, notetype.ErrUnknownAction) {
			t.Errorf("action %q error = %v, want ErrUnknownAction", action, err)
		}
	}
}

// TestCovhomePluginSurface pins the static surface: no tables, no cron
// jobs, view+actions declared (the server validates the capability flags
// against the implemented interfaces at startup).
func TestCovhomePluginSurface(t *testing.T) {
	p := &HomePlugin{}
	if err := p.InitSchema(nil); err != nil {
		t.Errorf("InitSchema must be a no-op, got %v", err)
	}
	if len(p.CronJobs()) != 0 {
		t.Error("home declares no cron jobs")
	}
	m := p.Manifest()
	if m.HasConfig || !m.HasView || !m.HasActions {
		t.Errorf("manifest capability flags wrong: %+v", m)
	}
}
