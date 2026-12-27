package want

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/i5heu/MentisEterna/internal/db"
	"github.com/i5heu/MentisEterna/pkg/notetype"
	"github.com/i5heu/MentisEterna/pkg/notetype/plugintest"
)

// covwantSave runs SaveConfig inside a transaction and returns its error
// (the production write path, without the fatal-on-error wrapper).
func covwantSave(t *testing.T, d *db.DB, noteID int64, payload json.RawMessage) error {
	t.Helper()
	tx, err := d.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	err = (&WantPlugin{}).SaveConfig(context.Background(), tx, 0, noteID, payload)
	if err != nil {
		_ = tx.Rollback()
		return err
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}
	return nil
}

// TestCovwantSaveConfigEdges pins the save contract's uncovered branches:
// an empty payload is a no-op (no row written), malformed JSON fails before
// writing, and a database error surfaces instead of silently dropping the
// config.
func TestCovwantSaveConfigEdges(t *testing.T) {
	d := plugintest.DB(t, &WantPlugin{})
	noteID := plugintest.CreateNote(t, d, "Want", &WantPlugin{})

	// Empty payload: optional config, nothing persisted.
	if err := covwantSave(t, d, noteID, nil); err != nil {
		t.Fatalf("empty SaveConfig: %v", err)
	}
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM ct_want_config WHERE note_id = ?`, noteID).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 0 {
		t.Fatalf("empty payload must not write a config row, got %d", n)
	}

	// Malformed JSON must fail and leave any existing row untouched.
	if err := covwantSave(t, d, noteID, json.RawMessage(`{"acquisition_cost":1200}`)); err != nil {
		t.Fatalf("valid save: %v", err)
	}
	if err := covwantSave(t, d, noteID, json.RawMessage(`{"acquisition_cost":`)); err == nil {
		t.Fatal("malformed JSON must fail SaveConfig")
	}
	raw, err := (&WantPlugin{}).LoadConfig(context.Background(), d.DB, 0, noteID)
	if err != nil {
		t.Fatalf("LoadConfig after failed save: %v", err)
	}
	if !strings.Contains(string(raw), `"acquisition_cost":1200`) {
		t.Errorf("failed save must not clobber the stored row, got %s", raw)
	}

	// A dropped table surfaces the upsert error.
	if _, err := d.Exec(`DROP TABLE ct_want_config`); err != nil {
		t.Fatalf("drop: %v", err)
	}
	if err := covwantSave(t, d, noteID, json.RawMessage(`{"acquisition_cost":1}`)); err == nil {
		t.Fatal("SaveConfig against a dropped table must error")
	}
	// LoadConfig against the dropped table errors too (not the canonical
	// empty shape — that is only for "no row", not "no table").
	if _, err := (&WantPlugin{}).LoadConfig(context.Background(), d.DB, 0, noteID); err == nil {
		t.Fatal("LoadConfig against a dropped table must error")
	}
}

// TestCovwantLoadConfigPartialNulls pins the NULL-means-unknown contract on
// the read path: fields never saved come back as JSON null (not 0), so a
// blank field can never masquerade as a free purchase.
func TestCovwantLoadConfigPartialNulls(t *testing.T) {
	d := plugintest.DB(t, &WantPlugin{})
	noteID := plugintest.CreateNote(t, d, "Want", &WantPlugin{})

	if err := covwantSave(t, d, noteID, json.RawMessage(`{"acquisition_cost":99.5,"durability_years":0}`)); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}
	raw, err := (&WantPlugin{}).LoadConfig(context.Background(), d.DB, 0, noteID)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	var payload Payload
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if payload.AcquisitionCost == nil || *payload.AcquisitionCost != 99.5 {
		t.Errorf("acquisition_cost = %v, want 99.5", payload.AcquisitionCost)
	}
	// An explicit 0 is a REAL value (free durability claim), not NULL.
	if payload.DurabilityYears == nil || *payload.DurabilityYears != 0 {
		t.Errorf("durability_years = %v, want an explicit 0", payload.DurabilityYears)
	}
	for name, v := range map[string]*float64{
		"operating_expenses_per_month": payload.OperatingExpensesPerMonth,
		"disposal_costs":               payload.DisposalCosts,
		"potential_profit_per_month":   payload.PotentialProfitPerMonth,
		"space_requirements_m3":        payload.SpaceRequirementsM3,
	} {
		if v != nil {
			t.Errorf("%s = %v, want null (unknown)", name, *v)
		}
	}
}

// TestCovwantBuildViewErrorPaths pins that view assembly failures propagate:
// a broken config table or log table must error, not render a zeroed view
// that lies about the user's data.
func TestCovwantBuildViewErrorPaths(t *testing.T) {
	ctx := context.Background()

	t.Run("config table dropped", func(t *testing.T) {
		d := plugintest.DB(t, &WantPlugin{})
		noteID := plugintest.CreateNote(t, d, "Want", &WantPlugin{})
		if _, err := d.Exec(`DROP TABLE ct_want_config`); err != nil {
			t.Fatalf("drop: %v", err)
		}
		if _, err := (&WantPlugin{}).BuildView(ctx, d.DB, 0, noteID); err == nil {
			t.Fatal("BuildView with a dropped config table must error")
		}
	})

	t.Run("log table dropped", func(t *testing.T) {
		d := plugintest.DB(t, &WantPlugin{})
		noteID := plugintest.CreateNote(t, d, "Want", &WantPlugin{})
		if _, err := d.Exec(`DROP TABLE ct_want_log`); err != nil {
			t.Fatalf("drop: %v", err)
		}
		if _, err := (&WantPlugin{}).BuildView(ctx, d.DB, 0, noteID); err == nil {
			t.Fatal("BuildView with a dropped log table must error")
		}
		// Every action returns the fresh view — so they fail the same way.
		if _, err := (&WantPlugin{}).HandleAction(ctx, d.DB, 0, noteID, "clear_want_log", nil); err == nil {
			t.Fatal("clear_want_log with a dropped log table must error")
		}
	})
}

// TestCovwantActionDBErrors pins the remaining action error branches: the
// log insert, the entry delete, and the log clear must all surface database
// failures (a silent success would make the UI claim an entry was logged
// or removed when nothing happened).
func TestCovwantActionDBErrors(t *testing.T) {
	d := plugintest.DB(t, &WantPlugin{})
	p := &WantPlugin{}
	ctx := context.Background()
	noteID := plugintest.CreateNote(t, d, "Want", &WantPlugin{})

	// log_want against a dropped log table: insert error surfaces.
	if _, err := d.Exec(`DROP TABLE ct_want_log`); err != nil {
		t.Fatalf("drop: %v", err)
	}
	if _, err := p.HandleAction(ctx, d.DB, 0, noteID, "log_want", nil); err == nil {
		t.Fatal("log_want against a dropped table must error")
	}
	if _, err := p.HandleAction(ctx, d.DB, 0, noteID, "remove_want_log", json.RawMessage(`{"entry_id":1}`)); err == nil {
		t.Fatal("remove_want_log against a dropped table must error")
	}
}

// TestCovwantComputeMetricsZeroEdges pins the boundary arithmetic: a zero
// durability yields lifetime 0 and NO cost/month (division by zero guard),
// a zero profit yields NO payback, and an all-unknown payload yields no
// metrics at all. Failure mode prevented: +Inf/NaN metrics poisoning the
// UI or a division-by-zero panic.
func TestCovwantComputeMetricsZeroEdges(t *testing.T) {
	zero := 0.0
	ten := 10.0
	hundred := 100.0

	// All unknown: every metric stays nil (unknown never defaults to zero).
	m := ComputeMetrics(Payload{})
	if m.MonthlyNet != nil || m.LifetimeMonths != nil || m.TotalCost != nil || m.CostPerMonth != nil || m.PaybackMonths != nil {
		t.Errorf("all-unknown payload must yield no metrics, got %+v", m)
	}

	// Zero durability: lifetime is 0, total cost computes, but cost per
	// month must stay nil (no division by zero).
	m = ComputeMetrics(Payload{
		AcquisitionCost:           &hundred,
		DisposalCosts:             &zero,
		OperatingExpensesPerMonth: &zero,
		PotentialProfitPerMonth:   &zero,
		DurabilityYears:           &zero,
	})
	if m.LifetimeMonths == nil || *m.LifetimeMonths != 0 {
		t.Errorf("lifetime = %v, want 0", m.LifetimeMonths)
	}
	if m.TotalCost == nil || *m.TotalCost != 100 {
		t.Errorf("total cost = %v, want 100", m.TotalCost)
	}
	if m.CostPerMonth != nil {
		t.Errorf("cost/month must be nil for a zero lifetime, got %v", *m.CostPerMonth)
	}
	if m.PaybackMonths != nil {
		t.Errorf("payback must be nil for zero profit, got %v", *m.PaybackMonths)
	}

	// Negative monthly net (profit exceeds expenses): total cost may go
	// negative — that is a gain, not an error.
	m = ComputeMetrics(Payload{
		AcquisitionCost:           &hundred,
		DisposalCosts:             &zero,
		OperatingExpensesPerMonth: &zero,
		PotentialProfitPerMonth:   &ten,
		DurabilityYears:           &ten,
	})
	if m.MonthlyNet == nil || *m.MonthlyNet != -10 {
		t.Errorf("monthly net = %v, want -10", m.MonthlyNet)
	}
	if m.TotalCost == nil || *m.TotalCost != 100+(-10)*120 {
		t.Errorf("total cost = %v, want %v", m.TotalCost, 100+(-10)*120)
	}
	if m.PaybackMonths == nil || *m.PaybackMonths != 10 {
		t.Errorf("payback = %v, want 10", m.PaybackMonths)
	}
}

// TestCovwantValidateConfigFieldEdges pins per-field validation: every
// cost field rejects negatives (a negative price is a typo, not a discount)
// while explicit zeros are valid values.
func TestCovwantValidateConfigFieldEdges(t *testing.T) {
	p := &WantPlugin{}
	fields := []string{
		"acquisition_cost", "operating_expenses_per_month", "disposal_costs",
		"potential_profit_per_month", "durability_years", "space_requirements_m3",
	}
	for _, f := range fields {
		f := f
		t.Run("negative "+f, func(t *testing.T) {
			// A negative value in ANY field must fail with the field named.
			err := p.ValidateConfig(json.RawMessage(`{"` + f + `":-0.01}`))
			if err == nil || !strings.Contains(err.Error(), f) {
				t.Fatalf("negative %s: error = %v, want one naming the field", f, err)
			}
		})
		t.Run("zero "+f, func(t *testing.T) {
			// Zero is a real answer ("I know it costs nothing"), not unknown.
			if err := p.ValidateConfig(json.RawMessage(`{"` + f + `":0}`)); err != nil {
				t.Fatalf("zero %s must validate: %v", f, err)
			}
		})
	}
	// Non-numeric JSON types fail loudly.
	if err := p.ValidateConfig(json.RawMessage(`{"acquisition_cost":"free"}`)); err == nil {
		t.Fatal("a string cost must fail validation")
	}
}

// TestCovwantAggregateLogStatsUnparseable pins the garbage-timestamp
// contract: an unparseable created_at still counts toward the total (the
// entry exists) but touches no date-based metric, and never panics.
func TestCovwantAggregateLogStatsUnparseable(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	entries := []LogEntry{
		{ID: 1, CreatedAt: "garbage-not-a-time"},
		{ID: 2, CreatedAt: now.Format(time.RFC3339)},
		{ID: 3, CreatedAt: now.Add(-40 * 24 * time.Hour).Format(time.RFC3339)},
	}
	st := AggregateLogStats(entries, now)
	if st.Total != 3 {
		t.Errorf("total = %d, want 3 (unparseable entries still count)", st.Total)
	}
	if st.TodayCount != 1 || st.Last30Days != 1 || st.WantedDays != 2 {
		t.Errorf("date metrics = %+v, want today=1 last30=1 days=2", st)
	}
	if st.LastWantedAt != entries[1].CreatedAt {
		t.Errorf("last_wanted_at = %q, want the newest parseable entry", st.LastWantedAt)
	}
}

// TestCovwantInitSchemaError pins that schema failures propagate.
func TestCovwantInitSchemaError(t *testing.T) {
	d := plugintest.DB(t, &WantPlugin{})
	if err := d.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if err := (&WantPlugin{}).InitSchema(d.DB); err == nil {
		t.Fatal("InitSchema on a closed database must error")
	}
}

// TestCovwantUnknownActionErr pins the 404 mapping for undeclared actions
// on a healthy database (the lifecycle test covers it alongside others).
func TestCovwantUnknownActionErr(t *testing.T) {
	d := plugintest.DB(t, &WantPlugin{})
	noteID := plugintest.CreateNote(t, d, "Want", &WantPlugin{})
	_, err := (&WantPlugin{}).HandleAction(context.Background(), d.DB, 0, noteID, "buy_it", nil)
	if !errors.Is(err, notetype.ErrUnknownAction) {
		t.Fatalf("error = %v, want ErrUnknownAction", err)
	}
}
