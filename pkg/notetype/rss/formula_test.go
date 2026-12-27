package rss

import (
	"math"
	"strconv"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// formulaTestVars exercises every variable with a distinct value so a
// swapped variable mapping cannot pass unnoticed.
var formulaTestVars = FormulaVars{
	Sig: 0.7, Neg: 0.5, Rel: 0.3, Hum: 0.077, Humans: 1, Penalty: 2, Conf: 0.8,
}

// TestCompileFormulaEval covers the grammar's happy paths: precedence,
// associativity, unary operators, literals, every variable, every function,
// the documented examples, and the nesting-cap boundary.
func TestCompileFormulaEval(t *testing.T) {
	cases := []struct {
		name string
		expr string
		want float64
	}{
		// Precedence: * binds tighter than + — a flat left-to-right parser
		// would compute 20 and mis-rank every article.
		{"precedence", "2+3*4", 14},
		// Parentheses override precedence.
		{"parens", "(2+3)*4", 20},
		// Left associativity of - (right-assoc would give 11).
		{"left-assoc-sub", "10-2-3", 5},
		// Left associativity of / (right-assoc would give 20).
		{"left-assoc-div", "100/10/2", 5},
		// Unary minus binds tighter than *.
		{"unary-before-mul", "2*-3", -6},
		// Unary minus over a parenthesized group.
		{"unary-parens", "-(2+3)", -5},
		// Double negation.
		{"double-neg", "--3", 3},
		// Unary plus is a no-op.
		{"unary-plus", "+3", 3},
		// Decimal literals.
		{"decimal", "1.5*2", 3},
		// Leading-dot decimal.
		{"leading-dot", ".5*2", 1},
		// Exponent literals.
		{"exponent", "1e3", 1000},
		{"negative-exponent", "2.5e-1", 0.25},
		// Every variable maps to its own field (distinct values above).
		{"var-sig", "sig", 0.7},
		{"var-neg", "neg", 0.5},
		{"var-rel", "rel", 0.3},
		{"var-hum", "hum", 0.077},
		{"var-humans", "humans", 1},
		{"var-penalty", "penalty", 2},
		{"var-conf", "conf", 0.8},
		// Identifiers are case-insensitive: a user typing SIG must not
		// break scoring with an unknown-identifier warning.
		{"var-case", "SIG", 0.7},
		// Function names are case-insensitive too.
		{"func-case", "MIN(1, 2)", 1},
		{"func-case-mixed", "Clamp(5, 0, 1)", 1},
		// The three doc examples (docs/RSSReader.md §15.5) must evaluate
		// exactly as documented.
		{"doc-weighted", "10*(0.6*sig + 0.4*rel) - penalty", 3.4},
		{"doc-gated", "10*clamp(2*sig*rel, 0, 1) - penalty", 2.2},
		{"doc-max", "10*max(sig, rel) - penalty + 2*conf", 6.6},
		// Functions.
		{"min", "min(1, 2)", 1},
		{"max", "max(1, 2)", 2},
		{"clamp-inside", "clamp(5, 0, 10)", 5},
		{"clamp-low", "clamp(-1, 0, 10)", 0},
		{"clamp-high", "clamp(11, 0, 10)", 10},
		{"abs-neg", "abs(-3)", 3},
		{"abs-pos", "abs(3)", 3},
		{"sqrt", "sqrt(9)", 3},
		{"log10", "log10(100)", 2},
		{"log10-one", "log10(1)", 0},
		// Nested calls compose.
		{"nested-calls", "max(min(sig, rel), 0.5)", 0.5},
		// Whitespace is tolerated anywhere between tokens.
		{"whitespace", "  1 +\t2 ", 3},
		// Exactly at the nesting cap still compiles (65 levels fail below).
		{"depth-boundary-ok", strings.Repeat("(", formulaMaxDepth) + "1" + strings.Repeat(")", formulaMaxDepth), 1},
		// The cap binds nested calls the same way (65 fail below).
		{"depth-calls-ok", strings.Repeat("min(1,", formulaMaxDepth) + "1" + strings.Repeat(")", formulaMaxDepth), 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, err := CompileFormula(tc.expr)
			if err != nil {
				t.Fatalf("CompileFormula(%q): %v", tc.expr, err)
			}
			got, warn := f.Eval(formulaTestVars)
			if warn != "" {
				t.Fatalf("Eval(%q) unexpected warning: %s", tc.expr, warn)
			}
			if math.Abs(got-tc.want) > 1e-9 {
				t.Errorf("Eval(%q) = %v, want %v", tc.expr, got, tc.want)
			}
		})
	}
}

// TestCompileFormulaErrors pins every rejection path: empty input, unknown
// identifiers/functions, arity mismatches, syntax errors, the length and
// depth caps, and invalid UTF-8. A typo'd variable must fail loudly —
// silently scoring every article 0 would be worse than a warning.
func TestCompileFormulaErrors(t *testing.T) {
	cases := []struct {
		name string
		expr string
	}{
		{"empty", ""},
		{"whitespace-only", "   "},
		{"unknown-ident", "foo"},
		{"typo-ident", "sigg"},
		// A bare function name is not a variable.
		{"bare-function", "min"},
		// A variable is not callable.
		{"variable-as-function", "sig(1)"},
		{"unknown-function", "foo(1)"},
		// Arity is checked at compile time.
		{"arity-min-few", "min(1)"},
		{"arity-min-many", "min(1,2,3)"},
		{"arity-clamp", "clamp(1,2)"},
		{"arity-abs-zero", "abs()"},
		{"arity-log10-many", "log10(1,2)"},
		// Syntax errors.
		{"missing-close", "(1+2"},
		{"dangling-op", "1+"},
		{"trailing-input", "1 2"},
		{"lone-close", ")"},
		{"lone-comma", ","},
		{"bad-number", "1..2"},
		{"lone-dot", "."},
		{"bad-exponent", "1e"},
		{"trailing-comma", "min(1,)"},
		{"number-then-parens", "2(3)"},
		// Length cap: 501 runes must fail (the 500-rune mirror compiles,
		// checked below).
		{"too-long", strings.Repeat("1", formulaMaxRunes+1)},
		// Depth cap: 65 nested groups must fail (64 pass above).
		{"too-deep", strings.Repeat("(", formulaMaxDepth+1) + "1" + strings.Repeat(")", formulaMaxDepth+1)},
		// ...and so must 65 nested calls.
		{"too-deep-calls", strings.Repeat("min(1,", formulaMaxDepth+1) + "1" + strings.Repeat(")", formulaMaxDepth+1)},
		// Invalid UTF-8 must produce a clean error, never a panic (hostile
		// paste into the note body).
		{"invalid-utf8", string([]byte{0xff, 0xfe, '('})},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if f, err := CompileFormula(tc.expr); err == nil {
				t.Fatalf("CompileFormula(%q) succeeded, want error (formula %v)", tc.expr, f)
			}
		})
	}
	// Mirror boundary: exactly formulaMaxRunes runes still compiles. The
	// 500-digit literal overflows float64 (ErrRange), which is accepted at
	// compile time and flagged by Eval — a huge literal must not fail the
	// whole formula.
	if _, err := CompileFormula(strings.Repeat("1", formulaMaxRunes)); err != nil {
		t.Errorf("500-rune literal must compile, got: %v", err)
	}
}

// TestFormulaEvalNonFinite pins the IEEE-754 behavior: division by zero,
// invalid sqrt/log10 and overflowing literals yield NaN/±Inf with a warning
// — never a panic and never a silently wrong finite score. The caller
// (score.go) owns the clamp; the interpreter only reports.
func TestFormulaEvalNonFinite(t *testing.T) {
	cases := []struct {
		name  string
		expr  string
		check func(float64) bool
	}{
		{"div-zero-pos", "1/0", func(x float64) bool { return math.IsInf(x, 1) }},
		{"div-zero-neg", "-1/0", func(x float64) bool { return math.IsInf(x, -1) }},
		{"zero-over-zero", "0/0", math.IsNaN},
		{"sqrt-negative", "sqrt(-1)", math.IsNaN},
		{"log10-zero", "log10(0)", func(x float64) bool { return math.IsInf(x, -1) }},
		{"log10-negative", "log10(-1)", math.IsNaN},
		// Overflowing literals compile (ErrRange accepted) and surface as
		// +Inf at eval time rather than failing the whole formula.
		{"literal-overflow", "1e999", func(x float64) bool { return math.IsInf(x, 1) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, err := CompileFormula(tc.expr)
			if err != nil {
				t.Fatalf("CompileFormula(%q): %v", tc.expr, err)
			}
			got, warn := f.Eval(formulaTestVars)
			if warn == "" {
				t.Errorf("Eval(%q) = %v with no warning, want a non-finite warning", tc.expr, got)
			}
			if !tc.check(got) {
				t.Errorf("Eval(%q) = %v, check failed (warning %q)", tc.expr, got, warn)
			}
		})
	}
	// Finite control: a healthy result carries no warning.
	f, err := CompileFormula("4/2")
	if err != nil {
		t.Fatalf("CompileFormula: %v", err)
	}
	if got, warn := f.Eval(formulaTestVars); got != 2 || warn != "" {
		t.Errorf("Eval(4/2) = %v, %q — want 2, no warning", got, warn)
	}
}

// TestFormulaString pins the display contract: the view shows the effective
// formula, so String must return the trimmed source that was compiled.
func TestFormulaString(t *testing.T) {
	f, err := CompileFormula("  10*sig - penalty  ")
	if err != nil {
		t.Fatalf("CompileFormula: %v", err)
	}
	if f.String() != "10*sig - penalty" {
		t.Errorf("String() = %q, want %q", f.String(), "10*sig - penalty")
	}
}

// TestCompileFormulaNeverPanics fuzzes the parser with arbitrary strings:
// user-typed formula input must never panic the refresh job, no matter how
// hostile — a panic here would take down the whole RSS drain. It also
// asserts the length-cap invariant property-wise: padding any input past
// formulaMaxRunes must always yield a compile error.
func TestCompileFormulaNeverPanics(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		s := rapid.String().Draw(t, "input")
		f, err := CompileFormula(s)
		if err != nil {
			// A clean compile error is the expected outcome for most input.
		} else {
			// Compiled formulas must also evaluate without panicking on any
			// variable assignment, including extreme values.
			f.Eval(FormulaVars{})
			f.Eval(FormulaVars{Sig: math.Inf(1), Neg: math.NaN(), Humans: 1e6, Penalty: -1e6, Conf: 0})
		}
		if _, err := CompileFormula(s + strings.Repeat("x", formulaMaxRunes+1)); err == nil {
			t.Fatalf("over-long input compiled: %q", s)
		}
	})
}

// TestFormulaEvalDifferential generates random fully-parenthesized
// arithmetic expressions and checks the interpreter against Go's own
// float64 arithmetic evaluated alongside — bit-for-bit, because the
// parenthesization fixes the evaluation order. Guards precedence,
// associativity and operator semantics against silent drift.
func TestFormulaEvalDifferential(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var build func(depth int) (string, float64)
		build = func(depth int) (string, float64) {
			if depth <= 0 || rapid.Bool().Draw(t, "leaf") {
				x := rapid.Float64Range(-100, 100).Draw(t, "num")
				return strconv.FormatFloat(x, 'g', -1, 64), x
			}
			op := rapid.SampledFrom([]string{"+", "-", "*", "/"}).Draw(t, "op")
			ls, lv := build(depth - 1)
			rs, rv := build(depth - 1)
			var want float64
			switch op {
			case "+":
				want = lv + rv
			case "-":
				want = lv - rv
			case "*":
				want = lv * rv
			case "/":
				want = lv / rv // IEEE: matches the interpreter exactly
			}
			return "(" + ls + op + rs + ")", want
		}
		expr, want := build(3)
		if len(expr) > formulaMaxRunes {
			return // keep generated expressions under the length cap
		}
		f, err := CompileFormula(expr)
		if err != nil {
			t.Fatalf("CompileFormula(%q): %v", expr, err)
		}
		got, _ := f.Eval(FormulaVars{})
		if math.IsNaN(want) {
			if !math.IsNaN(got) {
				t.Fatalf("Eval(%q) = %v, want NaN", expr, got)
			}
			return
		}
		if got != want {
			t.Fatalf("Eval(%q) = %v, want %v", expr, got, want)
		}
	})
}

// clampRef mirrors the whitelist clamp implementation exactly (argument
// order and NaN propagation included) for the differential test.
func clampRef(x, lo, hi float64) float64 {
	if x < lo {
		return lo
	}
	if x > hi {
		return hi
	}
	return x
}

// TestFormulaFunctionsDifferential checks every whitelisted function against
// its math/reference implementation bit-for-bit on random inputs — the spot
// values in TestCompileFormulaEval cannot catch a swapped argument or a
// subtly wrong curve across the whole input domain.
func TestFormulaFunctionsDifferential(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		a := rapid.Float64Range(-100, 100).Draw(t, "a")
		b := rapid.Float64Range(-100, 100).Draw(t, "b")
		fa := strconv.FormatFloat(a, 'g', -1, 64)
		fb := strconv.FormatFloat(b, 'g', -1, 64)
		for _, tc := range []struct {
			expr string
			want float64
		}{
			{"min(" + fa + "," + fb + ")", math.Min(a, b)},
			{"max(" + fa + "," + fb + ")", math.Max(a, b)},
			{"abs(" + fa + ")", math.Abs(a)},
			{"sqrt(" + fa + ")", math.Sqrt(a)},
			{"log10(" + fa + ")", math.Log10(a)},
			{"clamp(" + fa + "," + fb + ",1)", clampRef(a, b, 1)},
			{"clamp(" + fa + ",-1," + fb + ")", clampRef(a, -1, b)},
		} {
			f, err := CompileFormula(tc.expr)
			if err != nil {
				t.Fatalf("CompileFormula(%q): %v", tc.expr, err)
			}
			got, _ := f.Eval(FormulaVars{})
			if math.IsNaN(tc.want) {
				if !math.IsNaN(got) {
					t.Fatalf("Eval(%q) = %v, want NaN", tc.expr, got)
				}
				continue
			}
			if got != tc.want {
				t.Fatalf("Eval(%q) = %v, want %v", tc.expr, got, tc.want)
			}
		}
	})
}
