package rss

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// --- Scoring formula expressions ---
//
// A reader note's body may define a custom points formula with a
// `formula: <expression>` rule (parsed in rules.go; design: docs/RSSReader.md
// §15). The expression is user-typed input, but it is never executed as
// code: CompileFormula parses it into a small AST with a recursive-descent
// parser and Eval walks that AST over float64 inputs. There is no eval, no
// I/O, no reflection and no loops — only arithmetic over the whitelisted
// variables and functions below — so a formula can never touch the system,
// and parser recursion is bounded by formulaMaxDepth / formulaMaxRunes.
//
// Grammar:
//
//	expr    := term (('+' | '-') term)*
//	term    := factor (('*' | '/') factor)*
//	factor  := ('+' | '-') factor | primary
//	primary := number | ident | ident '(' args ')' | '(' expr ')'
//	args    := expr (',' expr)* | ε
//
// Identifiers are matched case-insensitively. Unknown identifiers, unknown
// functions and wrong arities are compile errors; the caller (rules.go)
// surfaces them as rules_warning and falls back to the default formula.

const (
	// formulaMaxRunes caps the expression length (a body rule line is user
	// input; the cap bounds parser work per refresh).
	formulaMaxRunes = 500
	// formulaMaxDepth caps nesting (parenthesized groups and call argument
	// lists) so pathological input cannot exhaust the stack.
	formulaMaxDepth = 64
)

// FormulaVars carries the inputs a formula can reference. All values come
// from the item's STORED columns (see score.go), so reapply_rules can
// recompute points without any LLM call.
type FormulaVars struct {
	Sig     float64 // significance 0..1
	Neg     float64 // negativity 0..1
	Rel     float64 // personal relevance 0..1
	Hum     float64 // humansTerm, log-compressed 0..1
	Humans  float64 // total affected humans in millions (clamped 0..1e6)
	Penalty float64 // rule penalty score (negative = bonus)
	Conf    float64 // judge confidence 0..1 (1.0 when unavailable)
}

// formulaVariables maps a formula identifier (lowercased) to its input.
var formulaVariables = map[string]func(FormulaVars) float64{
	"sig":     func(v FormulaVars) float64 { return v.Sig },
	"neg":     func(v FormulaVars) float64 { return v.Neg },
	"rel":     func(v FormulaVars) float64 { return v.Rel },
	"hum":     func(v FormulaVars) float64 { return v.Hum },
	"humans":  func(v FormulaVars) float64 { return v.Humans },
	"penalty": func(v FormulaVars) float64 { return v.Penalty },
	"conf":    func(v FormulaVars) float64 { return v.Conf },
}

// formulaFunc is one whitelisted function: arity + implementation.
type formulaFunc struct {
	arity int
	fn    func(args []float64) float64
}

// formulaFuncs maps a function name (lowercased) to its definition. The set
// is deliberately small: enough to express weighting, gating and curves,
// never enough to do anything but arithmetic.
var formulaFuncs = map[string]formulaFunc{
	"min": {2, func(a []float64) float64 { return math.Min(a[0], a[1]) }},
	"max": {2, func(a []float64) float64 { return math.Max(a[0], a[1]) }},
	"clamp": {3, func(a []float64) float64 {
		x, lo, hi := a[0], a[1], a[2]
		if x < lo {
			return lo
		}
		if x > hi {
			return hi
		}
		return x // NaN comparisons are false → NaN propagates to Eval's warning
	}},
	"abs":   {1, func(a []float64) float64 { return math.Abs(a[0]) }},
	"sqrt":  {1, func(a []float64) float64 { return math.Sqrt(a[0]) }},
	"log10": {1, func(a []float64) float64 { return math.Log10(a[0]) }},
}

// Formula is a compiled scoring expression.
type Formula struct {
	src  string // trimmed source, for display in the view
	root node
}

// String returns the (trimmed) source expression.
func (f *Formula) String() string { return f.src }

// CompileFormula parses expr into a Formula. The expression is trimmed;
// empty input, over-long input, excessive nesting, syntax errors, unknown
// identifiers/functions and wrong arities all return an error.
func CompileFormula(expr string) (*Formula, error) {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return nil, errors.New("formula: empty expression")
	}
	if n := utf8.RuneCountInString(expr); n > formulaMaxRunes {
		return nil, fmt.Errorf("formula: expression too long (%d runes, max %d)", n, formulaMaxRunes)
	}
	p := &formulaParser{src: expr}
	root, err := p.parseExpr(0)
	if err != nil {
		return nil, err
	}
	p.skipWS()
	if p.pos < len(p.src) {
		return nil, fmt.Errorf("formula: unexpected trailing input %q", p.src[p.pos:])
	}
	return &Formula{src: expr, root: root}, nil
}

// Eval evaluates the formula against v. The result is the raw float64; the
// second return value is a non-empty warning when the result is not finite
// (NaN or ±Inf — division by zero, sqrt of a negative, log10 of a
// non-positive, overflowing literals). The caller owns the clamp policy
// (score.go clamps points to [0, maxPoints] and records the warning).
func (f *Formula) Eval(v FormulaVars) (float64, string) {
	x := f.root.eval(v)
	switch {
	case math.IsNaN(x):
		return x, "formula result is NaN"
	case math.IsInf(x, 1):
		return x, "formula result is +Inf"
	case math.IsInf(x, -1):
		return x, "formula result is -Inf"
	}
	return x, ""
}

// --- AST ---

type node interface {
	eval(v FormulaVars) float64
}

type numNode float64

func (n numNode) eval(FormulaVars) float64 { return float64(n) }

type varNode struct {
	get func(FormulaVars) float64
}

func (n varNode) eval(v FormulaVars) float64 { return n.get(v) }

type negNode struct {
	child node
}

func (n negNode) eval(v FormulaVars) float64 { return -n.child.eval(v) }

type binaryNode struct {
	op          byte
	left, right node
}

func (n binaryNode) eval(v FormulaVars) float64 {
	l, r := n.left.eval(v), n.right.eval(v)
	switch n.op {
	case '+':
		return l + r
	case '-':
		return l - r
	case '*':
		return l * r
	case '/':
		// IEEE 754: x/0 = ±Inf, 0/0 = NaN — no panic; Eval flags it.
		return l / r
	}
	return math.NaN() // unreachable: the parser only builds the ops above
}

type callNode struct {
	fn   formulaFunc
	args []node
}

func (n callNode) eval(v FormulaVars) float64 {
	args := make([]float64, len(n.args))
	for i, a := range n.args {
		args[i] = a.eval(v)
	}
	return n.fn.fn(args)
}

// --- parser ---

type formulaParser struct {
	src string
	pos int
}

func (p *formulaParser) skipWS() {
	for p.pos < len(p.src) && (p.src[p.pos] == ' ' || p.src[p.pos] == '\t') {
		p.pos++
	}
}

func (p *formulaParser) parseExpr(depth int) (node, error) {
	if depth > formulaMaxDepth {
		return nil, fmt.Errorf("formula: expression nested too deeply (max %d levels)", formulaMaxDepth)
	}
	left, err := p.parseTerm(depth)
	if err != nil {
		return nil, err
	}
	for {
		p.skipWS()
		if p.pos >= len(p.src) || (p.src[p.pos] != '+' && p.src[p.pos] != '-') {
			return left, nil
		}
		op := p.src[p.pos]
		p.pos++
		right, err := p.parseTerm(depth)
		if err != nil {
			return nil, err
		}
		left = binaryNode{op: op, left: left, right: right}
	}
}

func (p *formulaParser) parseTerm(depth int) (node, error) {
	left, err := p.parseFactor(depth)
	if err != nil {
		return nil, err
	}
	for {
		p.skipWS()
		if p.pos >= len(p.src) || (p.src[p.pos] != '*' && p.src[p.pos] != '/') {
			return left, nil
		}
		op := p.src[p.pos]
		p.pos++
		right, err := p.parseFactor(depth)
		if err != nil {
			return nil, err
		}
		left = binaryNode{op: op, left: left, right: right}
	}
}

// parseFactor handles unary +/-. Its recursion is bounded by the input
// length (formulaMaxRunes), not by depth — a unary chain cannot nest
// expressions.
func (p *formulaParser) parseFactor(depth int) (node, error) {
	p.skipWS()
	if p.pos < len(p.src) && (p.src[p.pos] == '-' || p.src[p.pos] == '+') {
		op := p.src[p.pos]
		p.pos++
		child, err := p.parseFactor(depth)
		if err != nil {
			return nil, err
		}
		if op == '-' {
			return negNode{child: child}, nil
		}
		return child, nil
	}
	return p.parsePrimary(depth)
}

func (p *formulaParser) parsePrimary(depth int) (node, error) {
	p.skipWS()
	if p.pos >= len(p.src) {
		return nil, errors.New("formula: unexpected end of expression")
	}
	c := p.src[p.pos]
	switch {
	case c == '(':
		p.pos++
		e, err := p.parseExpr(depth + 1)
		if err != nil {
			return nil, err
		}
		p.skipWS()
		if p.pos >= len(p.src) || p.src[p.pos] != ')' {
			return nil, errors.New("formula: missing closing parenthesis")
		}
		p.pos++
		return e, nil
	case (c >= '0' && c <= '9') || c == '.':
		return p.parseNumber()
	case isIdentStart(c):
		ident := p.parseIdent()
		p.skipWS()
		if p.pos < len(p.src) && p.src[p.pos] == '(' {
			p.pos++
			args, err := p.parseArgs(depth + 1)
			if err != nil {
				return nil, err
			}
			fn, ok := formulaFuncs[strings.ToLower(ident)]
			if !ok {
				return nil, fmt.Errorf("formula: unknown function %q (want one of: %s)",
					ident, strings.Join(sortedKeys(formulaFuncs), ", "))
			}
			if len(args) != fn.arity {
				return nil, fmt.Errorf("formula: function %q takes %d argument(s), got %d",
					ident, fn.arity, len(args))
			}
			return callNode{fn: fn, args: args}, nil
		}
		get, ok := formulaVariables[strings.ToLower(ident)]
		if !ok {
			return nil, fmt.Errorf("formula: unknown identifier %q (want one of: %s)",
				ident, strings.Join(sortedKeys(formulaVariables), ", "))
		}
		return varNode{get: get}, nil
	}
	return nil, fmt.Errorf("formula: unexpected character %q", string(c))
}

func (p *formulaParser) parseArgs(depth int) ([]node, error) {
	var args []node
	p.skipWS()
	if p.pos < len(p.src) && p.src[p.pos] == ')' {
		p.pos++
		return args, nil // zero args — the arity check rejects them
	}
	for {
		a, err := p.parseExpr(depth)
		if err != nil {
			return nil, err
		}
		args = append(args, a)
		p.skipWS()
		if p.pos < len(p.src) && p.src[p.pos] == ',' {
			p.pos++
			continue
		}
		if p.pos < len(p.src) && p.src[p.pos] == ')' {
			p.pos++
			return args, nil
		}
		return nil, errors.New("formula: expected ',' or ')' in argument list")
	}
}

func (p *formulaParser) parseNumber() (node, error) {
	start := p.pos
	seenDot := false
	for p.pos < len(p.src) {
		c := p.src[p.pos]
		if c >= '0' && c <= '9' {
			p.pos++
			continue
		}
		if c == '.' && !seenDot {
			seenDot = true
			p.pos++
			continue
		}
		break
	}
	// Optional exponent: e[+-]?digits — only consumed when well-formed, so
	// "1e" leaves the 'e' as trailing input (a syntax error) instead of
	// silently mis-parsing.
	if p.pos < len(p.src) && (p.src[p.pos] == 'e' || p.src[p.pos] == 'E') {
		q := p.pos + 1
		if q < len(p.src) && (p.src[q] == '+' || p.src[q] == '-') {
			q++
		}
		if q < len(p.src) && p.src[q] >= '0' && p.src[q] <= '9' {
			p.pos = q
			for p.pos < len(p.src) && p.src[p.pos] >= '0' && p.src[p.pos] <= '9' {
				p.pos++
			}
		}
	}
	text := p.src[start:p.pos]
	v, err := strconv.ParseFloat(text, 64)
	if err != nil && !errors.Is(err, strconv.ErrRange) {
		return nil, fmt.Errorf("formula: invalid number %q", text)
	}
	// ErrRange (overflow) yields ±Inf, which Eval flags as a warning — a
	// huge literal must not fail the whole formula at compile time.
	return numNode(v), nil
}

func (p *formulaParser) parseIdent() string {
	start := p.pos
	for p.pos < len(p.src) && isIdentPart(p.src[p.pos]) {
		p.pos++
	}
	return p.src[start:p.pos]
}

func isIdentStart(c byte) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isIdentPart(c byte) bool {
	return isIdentStart(c) || (c >= '0' && c <= '9')
}

// sortedKeys returns the sorted keys of a string-keyed map (used in error
// messages listing the whitelist).
func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
