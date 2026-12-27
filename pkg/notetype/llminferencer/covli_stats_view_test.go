package llminferencer

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/i5heu/MentisEterna/internal/jobs"
	"github.com/i5heu/MentisEterna/internal/llm"
	"github.com/i5heu/MentisEterna/pkg/notetype"
)

// TestCovliLoadStatsViewError pins that a broken ledger table surfaces as an
// error (the view degrades to a warning with an empty stats block rather
// than showing fabricated zeros).
func TestCovliLoadStatsViewError(t *testing.T) {
	db := testDB(t)
	if _, err := db.Exec(`DROP TABLE ct_llm_inferencer_stats`); err != nil {
		t.Fatalf("drop: %v", err)
	}
	if _, err := loadStatsView(db); err == nil {
		t.Error("loadStatsView against a dropped table must error")
	}
}

// TestCovliClearStatsError pins the wipe's failure path: a database error
// propagates through both the helper and the action (the UI must not claim
// "Statistics cleared" when the delete failed).
func TestCovliClearStatsError(t *testing.T) {
	db := testDB(t)
	if _, err := db.Exec(`DROP TABLE ct_llm_inferencer_stats`); err != nil {
		t.Fatalf("drop: %v", err)
	}
	if err := clearStats(db); err == nil {
		t.Error("clearStats against a dropped table must error")
	}
	p := notetype.Registry[PluginID].(notetype.ActionHandler)
	if _, err := p.HandleAction(context.Background(), db, 0, 0, "clear_stats", nil); err == nil {
		t.Error("clear_stats action must propagate the database error")
	} else {
		var bad *notetype.BadRequestError
		if errors.As(err, &bad) {
			t.Errorf("a server-side failure must not be a 400, got %v", err)
		}
	}
}

// TestCovliSweepStatsError pins the retention sweep's failure path.
func TestCovliSweepStatsError(t *testing.T) {
	closed := testDB(t)
	if err := closed.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if _, err := sweepStats(closed); err == nil {
		t.Error("sweepStats on a closed database must error")
	}
}

// TestCovliCronJobError pins the retention task's error propagation: a
// failing sweep fails the run (the scheduler logs it) instead of reporting a
// bogus success summary.
func TestCovliCronJobError(t *testing.T) {
	job := (&Plugin{}).CronJobs()[0]
	closed := testDB(t)
	if err := closed.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if _, err := job.Task(context.Background(), &jobs.RunContext{DB: closed}); err == nil {
		t.Error("the retention task must propagate the sweep error")
	}
}

// TestCovliRecordCallConcurrency pins the ledger's contract from the plugin
// interface: RecordCall must be concurrency-safe (the server reports calls
// from many goroutines), non-blocking, and error-swallowing. Failure mode
// prevented: a data race on the injected db handle or a lost/wedged stats
// write taking down an LLM request.
func TestCovliRecordCallConcurrency(t *testing.T) {
	db := testDB(t)
	p := &Plugin{}
	p.SetCallStatsDB(db)

	const goroutines = 16
	const perGoroutine = 25
	var wg sync.WaitGroup
	wg.Add(goroutines)
	for g := 0; g < goroutines; g++ {
		go func(g int) {
			defer wg.Done()
			for i := 0; i < perGoroutine; i++ {
				p.RecordCall(llm.CallStats{
					Usage: "chat", Source: llm.ChatSourceConfig, Model: "m",
					OK: true, TotalTokens: 1, DurationMS: 1,
				})
			}
		}(g)
	}
	wg.Wait()

	if n := countRows(t, db); n != goroutines*perGoroutine {
		t.Fatalf("ledger has %d rows, want %d (no lost writes)", n, goroutines*perGoroutine)
	}

	// Swapping the db handle (startup wiring) is safe mid-flight, and a
	// nil handle turns recording into a no-op.
	p.SetCallStatsDB(nil)
	p.RecordCall(llm.CallStats{Usage: "chat", OK: true})
	if n := countRows(t, db); n != goroutines*perGoroutine {
		t.Fatalf("recording with a nil handle must not write, got %d rows", n)
	}

	// A fresh plugin (no db injected yet) never panics.
	(&Plugin{}).RecordCall(llm.CallStats{Usage: "chat", OK: true})
}

// TestCovliStatsRecentErrorTrim pins the recent-calls list: a failed call's
// error text is trimmed of surrounding whitespace for display, and the
// first/last recorded window bounds the ledger.
func TestCovliStatsRecentErrorTrim(t *testing.T) {
	db := testDB(t)
	record(t, db,
		callSpec{usage: "chat", source: llm.ChatSourceNote, provider: "openrouter", model: "prov/chat", ok: true, total: 5, duration: 7},
		callSpec{usage: "chat", source: llm.ChatSourceNote, provider: "openrouter", model: "prov/chat", ok: false, errText: "  boom  "},
	)
	view, err := loadStatsView(db)
	if err != nil {
		t.Fatalf("loadStatsView: %v", err)
	}
	if len(view.Recent) != 2 {
		t.Fatalf("recent = %d, want 2", len(view.Recent))
	}
	// Newest first: the failed call leads.
	latest := view.Recent[0]
	if latest.OK {
		t.Error("the failed call must report ok=false")
	}
	if latest.Error != "boom" {
		t.Errorf("error text = %q, want trimmed", latest.Error)
	}
	if latest.Label == "" {
		t.Error("recent calls carry the usage label")
	}
	if view.FirstRecordedAt == "" || view.LastRecordedAt == "" {
		t.Errorf("ledger window missing: %+v", view)
	}
	// The aggregate row counts the error and averages duration over the
	// SUCCESSFUL calls only.
	if len(view.Rows) != 1 {
		t.Fatalf("rows = %d, want 1 aggregate", len(view.Rows))
	}
	row := view.Rows[0]
	if row.Calls != 2 || row.Errors != 1 {
		t.Errorf("aggregate = %+v, want 2 calls / 1 error", row)
	}
	if row.AvgDurationMS != 7 {
		t.Errorf("avg duration = %d, want 7 (successful calls only)", row.AvgDurationMS)
	}
	// Local/remote split: a "note" source call is remote.
	if view.Remote.Calls != 2 || view.Local.Calls != 0 {
		t.Errorf("split = local %+v remote %+v", view.Local, view.Remote)
	}
}

// TestCovliBuildViewNilDB pins the nil-database view: a valid default
// payload with the usage catalog and NO stats block (nil db = no ledger).
func TestCovliBuildViewNilDB(t *testing.T) {
	viewAny, err := (&Plugin{}).BuildView(context.Background(), nil, 0, 1)
	if err != nil {
		t.Fatalf("BuildView nil db: %v", err)
	}
	view := viewAny.(View)
	if view.Provider != ProviderOpenRouter || view.ProviderLabel != "OpenRouter" {
		t.Errorf("nil-db view provider = %+v", view)
	}
	if len(view.Usages) == 0 {
		t.Error("nil-db view must still list the usage catalog")
	}
	if view.Stats != nil {
		t.Error("nil db must yield a nil stats block")
	}
}

// TestCovliBuildViewWarnings pins the view's warning surface for legacy or
// foreign rows: an invalid default_tier, a tier without a model, a tier with
// an invalid base_url, and a note-level base_url that overrides the provider
// default all surface as warnings instead of failing the view.
func TestCovliBuildViewWarnings(t *testing.T) {
	db := testDB(t)
	noteID := createNote(t, db, "Inferencer", PluginID, 0)
	saveCfg(t, db, noteID, `{
		"provider": "openrouter",
		"base_url": "https://custom.example/api",
		"tiers": {"big": {"model": "prov/big"}}
	}`)
	// Plant legacy/foreign values SaveConfig would never write.
	if _, err := db.Exec(`UPDATE ct_llm_inferencer_config SET default_tier = 'huge' WHERE note_id = ?`, noteID); err != nil {
		t.Fatalf("plant default_tier: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO ct_llm_inferencer_tiers (note_id, tier, model, base_url) VALUES
		(?, 'small', '', ''),
		(?, 'tiny', 'prov/tiny', 'ftp://bad.example')`, noteID, noteID); err != nil {
		t.Fatalf("plant tiers: %v", err)
	}

	viewAny, err := (&Plugin{}).BuildView(context.Background(), db, 0, noteID)
	if err != nil {
		t.Fatalf("BuildView: %v", err)
	}
	view := viewAny.(View)

	wantWarnings := []string{
		`default_tier "huge"`,            // invalid default tier
		`tier "small" has no model`,      // model-less tier
		"must be a valid http(s) URL",    // invalid tier base_url
		"overrides the provider default", // note-level endpoint override
	}
	for _, want := range wantWarnings {
		found := false
		for _, w := range view.Warnings {
			if strings.Contains(w, want) {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("missing warning containing %q, got %v", want, view.Warnings)
		}
	}

	// The model-less tier still appears in the tier list (with its empty
	// model) so the UI can render the gap.
	var smallSeen bool
	for _, tv := range view.Tiers {
		if tv.Tier == "small" {
			smallSeen = true
			if tv.Model != "" {
				t.Errorf("small tier model = %q, want empty", tv.Model)
			}
		}
	}
	if !smallSeen {
		t.Error("the model-less tier must still be listed")
	}
}

// TestCovliBuildViewStatsUnavailable pins the stats-error degradation: a
// broken ledger table warns and attaches an EMPTY (non-nil) stats block
// rather than failing the whole note view.
func TestCovliBuildViewStatsUnavailable(t *testing.T) {
	db := testDB(t)
	noteID := createNote(t, db, "Inferencer", PluginID, 0)
	saveCfg(t, db, noteID, `{"provider":"openrouter"}`)
	if _, err := db.Exec(`DROP TABLE ct_llm_inferencer_stats`); err != nil {
		t.Fatalf("drop: %v", err)
	}

	viewAny, err := (&Plugin{}).BuildView(context.Background(), db, 0, noteID)
	if err != nil {
		t.Fatalf("BuildView must not fail on stats errors: %v", err)
	}
	view := viewAny.(View)
	if view.Stats == nil {
		t.Fatal("stats block must be present (empty) on error")
	}
	if len(view.Stats.Rows) != 0 || view.Stats.RetentionDays != statsRetentionDays {
		t.Errorf("stats block = %+v, want the empty default", view.Stats)
	}
	found := false
	for _, w := range view.Warnings {
		if strings.Contains(w, "statistics unavailable") {
			found = true
		}
	}
	if !found {
		t.Errorf("missing statistics warning, got %v", view.Warnings)
	}
}

// TestCovliBuildViewViaDefault pins the per-usage view flags around default
// tiers. NOTE (finding): the ViaDefault branch in usageViews is currently
// UNREACHABLE — usageViews builds its checks row without the note's
// DefaultTier (view.go: `checks = &inferencerRow{Usages: usages, Tiers:
// tiers}`), so bindsUsage never sees a default tier for unmapped usages and
// the frontend never receives via_default bindings. The intended contract
// (per the UsageView.ViaDefault doc comment) is that a usage served by the
// note's default_tier shows its effective binding flagged via_default. This
// test pins the reachable half (explicit pins stay local, not via-default);
// the via-default assertion belongs here once the source passes
// row.DefaultTier into usageViews.
func TestCovliBuildViewViaDefault(t *testing.T) {
	db := testDB(t)
	noteID := createNote(t, db, "Inferencer", PluginID, 0)
	saveCfg(t, db, noteID, `{
		"provider": "openrouter",
		"default_tier": "tiny",
		"tiers": {"tiny": {"model": "prov/tiny"}},
		"usages": {"chat": {"local": true}}
	}`)

	viewAny, err := (&Plugin{}).BuildView(context.Background(), db, 0, noteID)
	if err != nil {
		t.Fatalf("BuildView: %v", err)
	}
	view := viewAny.(View)
	byID := map[string]UsageView{}
	for _, u := range view.Usages {
		byID[u.ID] = u
	}

	// The explicitly pinned usage stays local: no remote binding, not
	// flagged via-default, and its system default describes the local
	// target.
	chat := byID["chat"]
	if !chat.Local || chat.ViaDefault || chat.Binding != nil {
		t.Errorf("pinned usage = %+v", chat)
	}
	if chat.SystemDefault.Model == "" {
		t.Error("pinned usage must carry its config.toml system default")
	}
	// The view reports the note's default tier itself (the frontend renders
	// the inheritance from it).
	if view.DefaultTier != "tiny" {
		t.Errorf("view default_tier = %q, want tiny", view.DefaultTier)
	}
}
