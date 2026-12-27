package gridfinity

import (
	"context"
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/pkg/notetype/plugintest"
	"github.com/i5heu/MentisEterna/pkg/notetype/want"
)

// TestCovgfBuildViewNilDB pins the nil-database guard: the harness dry-run
// path must get a graceful error, never a panic.
func TestCovgfBuildViewNilDB(t *testing.T) {
	t.Parallel()
	if _, err := (&GridfinityPlugin{}).BuildView(context.Background(), nil, 0, 1); err == nil {
		t.Fatal("BuildView with a nil db must error")
	}
}

// TestCovgfBuildViewTableErrors pins that a missing want schema surfaces as
// an error on the matching query — a dashboard that silently rendered an
// empty grid because the want tables were absent would lie to the user.
func TestCovgfBuildViewTableErrors(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("want config table dropped", func(t *testing.T) {
		t.Parallel()
		d := plugintest.DB(t, &GridfinityPlugin{})
		if err := (&want.WantPlugin{}).InitSchema(d.DB); err != nil {
			t.Fatalf("want InitSchema: %v", err)
		}
		dashID := plugintest.CreateNote(t, d, "Grid", &GridfinityPlugin{})
		if _, err := d.Exec(`DROP TABLE ct_want_config`); err != nil {
			t.Fatalf("drop: %v", err)
		}
		_, err := (&GridfinityPlugin{}).BuildView(ctx, d.DB, 0, dashID)
		if err == nil || !strings.Contains(err.Error(), "load wants") {
			t.Fatalf("error = %v, want a 'load wants' failure", err)
		}
	})

	t.Run("want log table dropped", func(t *testing.T) {
		t.Parallel()
		d := plugintest.DB(t, &GridfinityPlugin{})
		if err := (&want.WantPlugin{}).InitSchema(d.DB); err != nil {
			t.Fatalf("want InitSchema: %v", err)
		}
		dashID := plugintest.CreateNote(t, d, "Grid", &GridfinityPlugin{})
		if _, err := d.Exec(`DROP TABLE ct_want_log`); err != nil {
			t.Fatalf("drop: %v", err)
		}
		_, err := (&GridfinityPlugin{}).BuildView(ctx, d.DB, 0, dashID)
		if err == nil || !strings.Contains(err.Error(), "load want log") {
			t.Fatalf("error = %v, want a 'load want log' failure", err)
		}
	})
}

// TestCovgfHighPrivateFlagAndUnknownTotals pins two read-path edges: the
// high_private flag travels with each item (the frontend badges it), and
// totals stay nil when no want knows a value — unknown must never sum up
// as zero.
func TestCovgfHighPrivateFlagAndUnknownTotals(t *testing.T) {
	t.Parallel()
	d := plugintest.DB(t, &GridfinityPlugin{})
	if err := (&want.WantPlugin{}).InitSchema(d.DB); err != nil {
		t.Fatalf("want InitSchema: %v", err)
	}
	wp := &want.WantPlugin{}
	ctx := context.Background()

	// A private want with NO cost fields and NO log entries: every
	// aggregate input is unknown.
	secretID := plugintest.CreateNote(t, d, "Secret", wp)
	if _, err := d.Exec(`UPDATE notes SET high_private = 1 WHERE id = ?`, secretID); err != nil {
		t.Fatalf("mark private: %v", err)
	}
	// A public want that knows exactly one field (space) — the sums must
	// cover known values only.
	knownID := plugintest.CreateNote(t, d, "Known", wp)
	if err := saveWantConfig(t, d, wp, knownID, want.Payload{SpaceRequirementsM3: fp(0.5)}); err != nil {
		t.Fatalf("save config: %v", err)
	}

	dashID := plugintest.CreateNote(t, d, "Grid", &GridfinityPlugin{})
	res, err := (&GridfinityPlugin{}).BuildView(ctx, d.DB, 0, dashID)
	if err != nil {
		t.Fatalf("BuildView: %v", err)
	}
	view := res.(*View)
	if len(view.Items) != 2 {
		t.Fatalf("items = %d, want 2", len(view.Items))
	}

	byTitle := map[string]Item{}
	for _, it := range view.Items {
		byTitle[it.Title] = it
	}
	secret := byTitle["Secret"]
	if !secret.HighPrivate {
		t.Error("high_private must travel with the item")
	}
	if secret.AcquisitionCost != nil || secret.Metrics.TotalCost != nil {
		t.Errorf("unknown fields must stay nil, got %+v", secret)
	}
	if secret.Total != 0 {
		t.Errorf("never-wanted item must have zero log total, got %d", secret.Total)
	}

	// Totals: only the known space value sums; every other sum stays nil
	// (no want provided it) — nil, not 0.
	tot := view.Totals
	if tot.Wants != 2 || tot.NeverWanted != 2 || tot.WantedToday != 0 || tot.WantedLast30 != 0 {
		t.Errorf("count totals wrong: %+v", tot)
	}
	if tot.SumAcquisition != nil || tot.SumMonthlyNet != nil || tot.SumTotalCost != nil {
		t.Errorf("sums over entirely-unknown fields must be nil, got %+v", tot)
	}
	if tot.SumSpaceM3 == nil || *tot.SumSpaceM3 != 0.5 {
		t.Errorf("sum_space_m3 = %v, want 0.5 (known values only)", tot.SumSpaceM3)
	}
}

// TestCovgfPluginSurface pins the static surface: no own tables, no cron
// jobs, singleton view-only manifest.
func TestCovgfPluginSurface(t *testing.T) {
	t.Parallel()
	p := &GridfinityPlugin{}
	if err := p.InitSchema(nil); err != nil {
		t.Errorf("InitSchema must be a no-op, got %v", err)
	}
	if len(p.CronJobs()) != 0 {
		t.Error("gridfinity declares no cron jobs")
	}
	m := p.Manifest()
	if !m.Singleton || m.HasConfig || !m.HasView || m.HasActions {
		t.Errorf("manifest flags wrong: %+v", m)
	}
}
