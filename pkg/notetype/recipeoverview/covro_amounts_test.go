package recipeoverview

import (
	"strings"
	"testing"
)

// TestCovro_MergeAmounts covers the amount-merging branches. Failure mode
// prevented: grocery lists showing "2 + 3" instead of "5", or numeric amounts
// with mismatched units being summed incorrectly.
func TestCovro_MergeAmounts(t *testing.T) {
	cases := map[string]struct {
		a, b string
		want string
	}{
		// Numeric amounts with equal (empty) units sum.
		"numeric sum":         {a: "2", b: "3", want: "5"},
		"numeric decimal sum": {a: "0.5", b: "0.25", want: "0.75"},
		// Numeric amounts with equal embedded units sum and keep the unit.
		"same embedded unit": {a: "2 cups", b: "3 cups", want: "5 cups"},
		// Different embedded units cannot be summed → concatenation fallback.
		"different units": {a: "2 cups", b: "3 tbsp", want: "2 cups + 3 tbsp"},
		// Non-numeric amounts concatenate.
		"non numeric":        {a: "to taste", b: "a pinch", want: "to taste + a pinch"},
		"numeric nonnumeric": {a: "2", b: "to taste", want: "2 + to taste"},
		// Empty sides collapse to the other side.
		"empty a":       {a: "", b: "3", want: "3"},
		"empty b":       {a: "2", b: "", want: "2"},
		"both empty":    {a: "", b: "", want: ""},
		"comma decimal": {a: "1,5", b: "1", want: "2.5"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := mergeAmounts(tc.a, tc.b); got != tc.want {
				t.Fatalf("mergeAmounts(%q, %q) = %q, want %q", tc.a, tc.b, got, tc.want)
			}
		})
	}
}

// TestCovro_SplitAmount covers the numeric-prefix parsing branches. Failure
// mode prevented: amounts with comma decimals or embedded units being
// misparsed during aggregation.
func TestCovro_SplitAmount(t *testing.T) {
	cases := map[string]struct {
		in       string
		wantNum  float64
		wantUnit string
	}{
		"empty":             {in: "", wantNum: -1, wantUnit: ""},
		"blank":             {in: "   ", wantNum: -1, wantUnit: ""},
		"non numeric":       {in: "abc", wantNum: -1, wantUnit: ""},
		"integer":           {in: "2", wantNum: 2, wantUnit: ""},
		"decimal":           {in: "2.5", wantNum: 2.5, wantUnit: ""},
		"comma decimal":     {in: "2,5", wantNum: 2.5, wantUnit: ""},
		"leading dot":       {in: ".5", wantNum: 0.5, wantUnit: ""},
		"embedded unit":     {in: "3 cups", wantNum: 3, wantUnit: "cups"},
		"surrounding space": {in: "  4 g ", wantNum: 4, wantUnit: "g"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			num, unit := splitAmount(tc.in)
			if num != tc.wantNum || unit != tc.wantUnit {
				t.Fatalf("splitAmount(%q) = (%v, %q), want (%v, %q)", tc.in, num, unit, tc.wantNum, tc.wantUnit)
			}
		})
	}
}

// TestCovro_FormatAmounts covers the two amount formatters. Failure mode
// prevented: trailing-zero noise ("2.50") or precision loss on receipts.
func TestCovro_FormatAmounts(t *testing.T) {
	fullCases := map[string]struct {
		num  float64
		unit string
		want string
	}{
		"integer":        {num: 2, unit: "", want: "2"},
		"decimal":        {num: 2.5, unit: "", want: "2.5"},
		"with unit":      {num: 3, unit: "cups", want: "3 cups"},
		"full precision": {num: 1.0 / 3.0, unit: "", want: "0.3333333333333333"},
	}
	for name, tc := range fullCases {
		t.Run("full "+name, func(t *testing.T) {
			if got := formatAmount(tc.num, tc.unit); got != tc.want {
				t.Fatalf("formatAmount(%v, %q) = %q, want %q", tc.num, tc.unit, got, tc.want)
			}
		})
	}

	finalCases := map[string]struct {
		num  float64
		unit string
		want string
	}{
		"integer":        {num: 2, unit: "", want: "2"},
		"decimal":        {num: 2.5, unit: "", want: "2.5"},
		"rounds to two":  {num: 2.567, unit: "kg", want: "2.57 kg"},
		"trailing zeros": {num: 2.5, unit: "g", want: "2.5 g"},
		"float artifact": {num: 0.1 + 0.2, unit: "", want: "0.3"},
		"small rounds":   {num: 0.004, unit: "", want: "0"},
	}
	for name, tc := range finalCases {
		t.Run("final "+name, func(t *testing.T) {
			if got := formatAmountFinal(tc.num, tc.unit); got != tc.want {
				t.Fatalf("formatAmountFinal(%v, %q) = %q, want %q", tc.num, tc.unit, got, tc.want)
			}
		})
	}
}

// TestCovro_CanonicalMetricAmount covers the base-unit conversion branches.
// Failure mode prevented: 500 mg and 0.5 g appearing as separate grocery
// items instead of merging.
func TestCovro_CanonicalMetricAmount(t *testing.T) {
	cases := map[string]struct {
		amount, unit string
		wantAmount   string
		wantUnit     string
	}{
		"mg stays":        {amount: "500", unit: "mg", wantAmount: "500", wantUnit: "mg"},
		"g to mg":         {amount: "0.5", unit: "g", wantAmount: "500", wantUnit: "mg"},
		"kg to mg":        {amount: "1.5", unit: "kg", wantAmount: "1500000", wantUnit: "mg"},
		"ml stays":        {amount: "300", unit: "ml", wantAmount: "300", wantUnit: "ml"},
		"l to ml":         {amount: "2", unit: "l", wantAmount: "2000", wantUnit: "ml"},
		"other unit kept": {amount: "3", unit: "pcs", wantAmount: "3", wantUnit: "pcs"},
		// Non-numeric amounts and amounts with embedded units pass through.
		"non numeric":   {amount: "to taste", unit: "g", wantAmount: "to taste", wantUnit: "g"},
		"embedded unit": {amount: "2 cups", unit: "g", wantAmount: "2 cups", wantUnit: "g"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			amount, unit := canonicalMetricAmount(tc.amount, tc.unit)
			if amount != tc.wantAmount || unit != tc.wantUnit {
				t.Fatalf("canonicalMetricAmount(%q, %q) = (%q, %q), want (%q, %q)",
					tc.amount, tc.unit, amount, unit, tc.wantAmount, tc.wantUnit)
			}
		})
	}
}

// TestCovro_NormalizeMetricAmount covers every conversion branch. Failure
// mode prevented: grocery lists showing "1500000 mg" instead of "1.5 kg".
func TestCovro_NormalizeMetricAmount(t *testing.T) {
	cases := map[string]struct {
		amount, unit string
		wantAmount   string
		wantUnit     string
	}{
		"mg to kg":         {amount: "1500000", unit: "mg", wantAmount: "1.5", wantUnit: "kg"},
		"mg to g":          {amount: "1500", unit: "mg", wantAmount: "1.5", wantUnit: "g"},
		"mg stays":         {amount: "500", unit: "mg", wantAmount: "500", wantUnit: "mg"},
		"g to kg":          {amount: "2000", unit: "g", wantAmount: "2", wantUnit: "kg"},
		"g fraction to mg": {amount: "0.5", unit: "g", wantAmount: "500", wantUnit: "mg"},
		"g stays":          {amount: "100", unit: "g", wantAmount: "100", wantUnit: "g"},
		"kg fraction to g": {amount: "0.5", unit: "kg", wantAmount: "500", wantUnit: "g"},
		"kg stays":         {amount: "2", unit: "kg", wantAmount: "2", wantUnit: "kg"},
		"ml to l":          {amount: "2000", unit: "ml", wantAmount: "2", wantUnit: "l"},
		"ml stays":         {amount: "500", unit: "ml", wantAmount: "500", wantUnit: "ml"},
		"l fraction to ml": {amount: "0.5", unit: "l", wantAmount: "500", wantUnit: "ml"},
		"l stays":          {amount: "2", unit: "l", wantAmount: "2", wantUnit: "l"},
		// No conversion: still rounded to two decimals.
		"rounding":     {amount: "1.23456", unit: "g", wantAmount: "1.23", wantUnit: "g"},
		"pcs rounding": {amount: "2.5", unit: "pcs", wantAmount: "2.5", wantUnit: "pcs"},
		// Non-numeric and embedded-unit amounts pass through untouched.
		"non numeric":   {amount: "to taste", unit: "g", wantAmount: "to taste", wantUnit: "g"},
		"embedded unit": {amount: "2 cups", unit: "", wantAmount: "2 cups", wantUnit: ""},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			amount, unit := normalizeMetricAmount(tc.amount, tc.unit)
			if amount != tc.wantAmount || unit != tc.wantUnit {
				t.Fatalf("normalizeMetricAmount(%q, %q) = (%q, %q), want (%q, %q)",
					tc.amount, tc.unit, amount, unit, tc.wantAmount, tc.wantUnit)
			}
		})
	}
}

// TestCovro_ScaleAmountFloat covers the scaling helper's passthrough branch.
func TestCovro_ScaleAmountFloat(t *testing.T) {
	if got := scaleAmountFloat("to taste", 2); got != "to taste" {
		t.Fatalf("non-numeric = %q, want passthrough", got)
	}
	if got := scaleAmountFloat("2 cups", 2); got != "4 cups" {
		t.Fatalf("embedded unit = %q, want %q", got, "4 cups")
	}
	if got := scaleAmountFloat("100", 0.5); got != "50" {
		t.Fatalf("scaled = %q, want 50", got)
	}
}

// TestCovro_EffectiveGroceryListAmountUnit covers the metric-vs-non-metric
// selection branches. Failure mode prevented: unvalidated metric guesses
// overriding the user's non-metric amounts (or vice versa) on grocery lists.
func TestCovro_EffectiveGroceryListAmountUnit(t *testing.T) {
	cases := map[string]struct {
		metricAmount, metricUnit       string
		nonMetricAmount, nonMetricUnit string
		validated                      bool
		factor                         float64
		wantAmount, wantUnit           string
	}{
		"metric only unvalidated still used": {
			metricAmount: "100", metricUnit: "g", factor: 2,
			wantAmount: "200000", wantUnit: "mg", // canonicalized to mg
		},
		"metric validated wins over non-metric": {
			metricAmount: "100", metricUnit: "g", nonMetricAmount: "1", nonMetricUnit: "cup",
			validated: true, factor: 1,
			wantAmount: "100000", wantUnit: "mg",
		},
		"unvalidated prefers non-metric": {
			metricAmount: "100", metricUnit: "g", nonMetricAmount: "1", nonMetricUnit: "cup",
			validated: false, factor: 2,
			wantAmount: "2", wantUnit: "cup",
		},
		"non-metric only": {
			nonMetricAmount: "2", nonMetricUnit: "tablespoon", factor: 0.5,
			wantAmount: "1", wantUnit: "tablespoon",
		},
		"non-metric rounding": {
			nonMetricAmount: "1", nonMetricUnit: "cup", factor: 3,
			wantAmount: "3", wantUnit: "cup",
		},
		"neither passes metric through": {
			metricAmount: "to taste", metricUnit: "", factor: 2,
			wantAmount: "to taste", wantUnit: "",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			amount, unit := effectiveGroceryListAmountUnit(tc.metricAmount, tc.metricUnit, tc.nonMetricAmount, tc.nonMetricUnit, tc.validated, tc.factor)
			if amount != tc.wantAmount || unit != tc.wantUnit {
				t.Fatalf("effectiveGroceryListAmountUnit() = (%q, %q), want (%q, %q)", amount, unit, tc.wantAmount, tc.wantUnit)
			}
		})
	}
}

// TestCovro_SortGroceryItems covers the comparator's tie-break branches.
// Failure mode prevented: unstable grocery-list ordering across generates.
func TestCovro_SortGroceryItems(t *testing.T) {
	items := []GroceryItem{
		{Category: "other", Name: "Zinc", Amount: "1", Unit: "pcs"},
		{Category: "dairy", Name: "Milk", Amount: "1", Unit: "l"},
		{Category: "vegetables", Name: "Zucchini", Amount: "1", Unit: "pcs"},
		{Category: "vegetables", Name: "Carrot", Amount: "2", Unit: "pcs"},
		{Category: "vegetables", Name: "Carrot", Amount: "1", Unit: "pcs"},
		{Category: "vegetables", Name: "Carrot", Amount: "1", Unit: "g"},
		{Category: "not-a-category", Name: "Mystery", Amount: "1", Unit: "pcs"},
	}
	sortGroceryItems(items)

	// Category order: vegetables < dairy < other (unknown normalizes to other
	// for comparison; sortGroceryItems does not rewrite the stored category).
	wantOrder := []struct{ name, amount, unit string }{
		{"Carrot", "1", "g"},   // unit tie-break: g < pcs
		{"Carrot", "1", "pcs"}, // amount tie-break: 1 < 2
		{"Carrot", "2", "pcs"},
		{"Zucchini", "1", "pcs"},
		{"Milk", "1", "l"},
		{"Mystery", "1", "pcs"}, // unknown category sorts with "other", by name
		{"Zinc", "1", "pcs"},
	}
	if len(items) != len(wantOrder) {
		t.Fatalf("got %d items, want %d", len(items), len(wantOrder))
	}
	for i, want := range wantOrder {
		got := items[i]
		if got.Name != want.name || got.Amount != want.amount || got.Unit != want.unit {
			t.Fatalf("item %d = %+v, want name=%q amount=%q unit=%q (full list: %+v)", i, got, want.name, want.amount, want.unit, items)
		}
	}
}

// TestCovro_GroupGroceryItems covers grouping and normalization. Failure mode
// prevented: receipt categories fragmenting due to case/whitespace variants.
func TestCovro_GroupGroceryItems(t *testing.T) {
	items := []GroceryItem{
		{Category: " DAIRY ", Name: " Milk ", Amount: " 1 ", Unit: " l "},
		{Category: "vegetables", Name: "Carrot", Amount: "2", Unit: "pcs"},
		{Category: "dairy", Name: "Cheese", Amount: "100", Unit: "g"},
		{Category: "unknown-cat", Name: "Mystery", Amount: "1", Unit: "pcs"},
	}
	groups := groupGroceryItems(items)

	// prepareLoadedGroceryItems sorts first: vegetables, dairy (Cheese, Milk),
	// other (Mystery).
	if len(groups) != 3 {
		t.Fatalf("expected 3 groups, got %d: %+v", len(groups), groups)
	}
	if groups[0].Category != "vegetables" || len(groups[0].Items) != 1 {
		t.Fatalf("group 0 = %+v", groups[0])
	}
	if groups[1].Category != "dairy" || len(groups[1].Items) != 2 {
		t.Fatalf("group 1 = %+v", groups[1])
	}
	if groups[1].Items[0].Name != "Cheese" || groups[1].Items[1].Name != "Milk" {
		t.Fatalf("dairy items not sorted/trimmed: %+v", groups[1].Items)
	}
	if groups[1].Items[1].Amount != "1" || groups[1].Items[1].Unit != "l" {
		t.Fatalf("dairy items not trimmed: %+v", groups[1].Items[1])
	}
	if groups[2].Category != "other" || groups[2].Items[0].Category != "other" {
		t.Fatalf("unknown category should normalize to other: %+v", groups[2])
	}

	// Empty input yields no groups.
	if got := groupGroceryItems(nil); len(got) != 0 {
		t.Fatalf("empty input = %+v, want no groups", got)
	}
}

// TestCovro_NormalizeGroceryItems covers validation and normalization of
// manually edited items. Failure mode prevented: nameless items with amounts
// persisting silently, or empty rows cluttering lists.
func TestCovro_NormalizeGroceryItems(t *testing.T) {
	t.Run("skips fully empty items and trims", func(t *testing.T) {
		items, err := normalizeGroceryItems([]GroceryItem{
			{Name: "", Amount: "", Unit: ""},
			{Name: "  Milk ", Amount: " 1 ", Unit: " l ", Category: " DAIRY "},
		})
		if err != nil {
			t.Fatalf("normalizeGroceryItems: %v", err)
		}
		if len(items) != 1 {
			t.Fatalf("expected 1 item, got %+v", items)
		}
		if items[0].Name != "Milk" || items[0].Amount != "1" || items[0].Unit != "l" || items[0].Category != "dairy" {
			t.Fatalf("item not normalized: %+v", items[0])
		}
	})

	t.Run("nameless item with amount is rejected", func(t *testing.T) {
		_, err := normalizeGroceryItems([]GroceryItem{{Name: "", Amount: "2", Unit: ""}})
		if err == nil || !strings.Contains(err.Error(), "name is required") {
			t.Fatalf("expected name-required error, got: %v", err)
		}
	})

	t.Run("nameless item with unit is rejected", func(t *testing.T) {
		_, err := normalizeGroceryItems([]GroceryItem{{Name: "  ", Amount: "", Unit: "g"}})
		if err == nil || !strings.Contains(err.Error(), "name is required") {
			t.Fatalf("expected name-required error, got: %v", err)
		}
	})

	t.Run("output is sorted", func(t *testing.T) {
		items, err := normalizeGroceryItems([]GroceryItem{
			{Name: "Zucchini", Category: "vegetables"},
			{Name: "Carrot", Category: "vegetables"},
		})
		if err != nil {
			t.Fatalf("normalizeGroceryItems: %v", err)
		}
		if items[0].Name != "Carrot" || items[1].Name != "Zucchini" {
			t.Fatalf("items not sorted: %+v", items)
		}
	})
}
