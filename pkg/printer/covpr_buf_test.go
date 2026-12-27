package printer

import (
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"pgregory.net/rapid"

	"github.com/i5heu/MentisEterna/internal/config"
)

// TestCovprBufUnderline pins the ESC - command for all three underline modes.
func TestCovprBufUnderline(t *testing.T) {
	tests := map[string]struct {
		n    byte
		want []byte
	}{
		"off":     {n: 0, want: []byte{ESC, '-', 0}},
		"one dot": {n: 1, want: []byte{ESC, '-', 1}},
		"two dot": {n: 2, want: []byte{ESC, '-', 2}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			b := new(Buf)
			b.Underline(tt.n)
			if got := b.Bytes(); !cmp.Equal(got, tt.want) {
				t.Errorf("Underline(%d) = %v, want %v", tt.n, got, tt.want)
			}
		})
	}
}

// TestCovprBufNormalSize verifies NormalSize resets both the emitted style
// byte and the internal style state, so a later Bold(true) starts from zero.
func TestCovprBufNormalSize(t *testing.T) {
	b := new(Buf)
	b.DoubleSize()
	b.NormalSize()
	want := []byte{
		ESC, '!', 0x38, ESC, 'E', 1, ESC, 'G', 1, // DoubleSize
		ESC, '!', 0x00, ESC, 'E', 0, ESC, 'G', 0, // NormalSize
	}
	if got := b.Bytes(); !cmp.Equal(got, want) {
		t.Fatalf("DoubleSize+NormalSize = %v, want %v", got, want)
	}
	// Internal style must be back to 0: Bold(true) sets exactly 0x08.
	b.Reset()
	b.NormalSize()
	b.Bold(true)
	want = []byte{
		ESC, '!', 0x00, ESC, 'E', 0, ESC, 'G', 0,
		ESC, '!', 0x08, ESC, 'E', 1, ESC, 'G', 1,
	}
	if got := b.Bytes(); !cmp.Equal(got, want) {
		t.Errorf("NormalSize then Bold(true) = %v, want %v", got, want)
	}
}

// TestCovprBufResetClearsStyleState guards the internal style byte: after a
// Reset, Bold(false) must emit a full reset (style 0x00), not a stale mask.
func TestCovprBufResetClearsStyleState(t *testing.T) {
	b := new(Buf)
	b.DoubleSize()
	b.Reset()
	b.Bold(false)
	want := []byte{ESC, '!', 0x00, ESC, 'E', 0, ESC, 'G', 0}
	if got := b.Bytes(); !cmp.Equal(got, want) {
		t.Errorf("Bold(false) after Reset = %v, want %v", got, want)
	}
}

// TestCovprBufStyleWithoutBold pins the non-bold branch of Style: height/width
// bits without 0x08 must explicitly switch emphasis and double-strike OFF
// (Toshiba emulation firmware quirk documented on Style).
func TestCovprBufStyleWithoutBold(t *testing.T) {
	b := new(Buf)
	b.Style(0x10) // double height only, no bold bit
	want := []byte{ESC, '!', 0x10, ESC, 'E', 0, ESC, 'G', 0}
	if got := b.Bytes(); !cmp.Equal(got, want) {
		t.Errorf("Style(0x10) = %v, want %v", got, want)
	}
}

// TestCovprBufBoldIdempotent verifies that enabling bold twice does not
// accumulate style bits beyond 0x08.
func TestCovprBufBoldIdempotent(t *testing.T) {
	b := new(Buf)
	b.Bold(true)
	b.Bold(true)
	want := []byte{
		ESC, '!', 0x08, ESC, 'E', 1, ESC, 'G', 1,
		ESC, '!', 0x08, ESC, 'E', 1, ESC, 'G', 1,
	}
	if got := b.Bytes(); !cmp.Equal(got, want) {
		t.Errorf("Bold(true) twice = %v, want %v", got, want)
	}
}

// TestCovprBufSpacerLine pins the tight divider: reduced line spacing, dashes,
// newline, then the spacing reset — in exactly that order.
func TestCovprBufSpacerLine(t *testing.T) {
	b := new(Buf)
	b.SpacerLine(4)
	want := []byte{
		ESC, '3', 10, // LineSpacing(10)
		'-', '-', '-', '-', '\n',
		ESC, '2', // ResetLineSpacing
	}
	if got := b.Bytes(); !cmp.Equal(got, want) {
		t.Errorf("SpacerLine(4) = %v, want %v", got, want)
	}
}

// TestCovprBufDoubleHLine pins the double-width divider character.
func TestCovprBufDoubleHLine(t *testing.T) {
	b := new(Buf)
	b.DoubleHLine(3)
	want := []byte{'=', '=', '=', '\n'}
	if got := b.Bytes(); !cmp.Equal(got, want) {
		t.Errorf("DoubleHLine(3) = %v, want %v", got, want)
	}
}

// TestCovprBufLineWidthEdges covers the zero width edge of the line helpers:
// they must emit just the newline, not loop. (Negative widths currently panic
// in make([]byte, width) — see report; not pinned here as it is a source bug.)
func TestCovprBufLineWidthEdges(t *testing.T) {
	tests := map[string]struct {
		build func(b *Buf)
		want  []byte
	}{
		"HLine(0)":       {build: func(b *Buf) { b.HLine(0) }, want: []byte{'\n'}},
		"DoubleHLine(0)": {build: func(b *Buf) { b.DoubleHLine(0) }, want: []byte{'\n'}},
		"SpacerLine(0)": {
			build: func(b *Buf) { b.SpacerLine(0) },
			want:  []byte{ESC, '3', 10, '\n', ESC, '2'},
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			b := new(Buf)
			tt.build(b)
			if got := b.Bytes(); !cmp.Equal(got, tt.want) {
				t.Errorf("%s = %v, want %v", name, got, tt.want)
			}
		})
	}
}

// TestCovprBufAlignRaw passthrough check: Align writes the raw value byte.
func TestCovprBufAlignRaw(t *testing.T) {
	b := new(Buf)
	b.Align(7)
	want := []byte{ESC, 'a', 7}
	if got := b.Bytes(); !cmp.Equal(got, want) {
		t.Errorf("Align(7) = %v, want %v", got, want)
	}
}

// TestCovprBufLineSpacingRaw pins the raw line-spacing command bytes.
func TestCovprBufLineSpacingRaw(t *testing.T) {
	b := new(Buf)
	b.LineSpacing(30)
	b.ResetLineSpacing()
	want := []byte{ESC, '3', 30, ESC, '2'}
	if got := b.Bytes(); !cmp.Equal(got, want) {
		t.Errorf("LineSpacing+ResetLineSpacing = %v, want %v", got, want)
	}
}

// TestCovprBufTextWithoutInit verifies the documented fallback: Text on a zero
// Buf still encodes with the configured codepage even when Init was skipped,
// and emits no codepage-select command of its own.
func TestCovprBufTextWithoutInit(t *testing.T) {
	covprSetCodePage(t, "wpc1252", "")
	b := new(Buf)
	b.Text("€")
	want := []byte{0x80}
	if got := b.Bytes(); !cmp.Equal(got, want) {
		t.Errorf("Text without Init = %v, want %v (encoded text only, no ESC t)", got, want)
	}
}

// TestCovprBufTextAfterResetReconfigures verifies that Reset clears the cached
// codepage, so a subsequent Text re-reads the (possibly changed) config.
func TestCovprBufTextAfterResetReconfigures(t *testing.T) {
	covprSetCodePage(t, "pc437", "")
	b := new(Buf)
	b.Text("€") // pc437: unmappable
	if got := b.Bytes(); !cmp.Equal(got, []byte{'?'}) {
		t.Fatalf("pc437 Text(€) = %v, want ['?']", got)
	}
	b.Reset()
	config.Get().Printer.CodePage = "wpc1252"
	b.Text("€") // now wpc1252: 0x80
	if got := b.Bytes(); !cmp.Equal(got, []byte{0x80}) {
		t.Errorf("Text after Reset with changed config = %v, want [0x80]", got)
	}
}

// TestCovprBufInitResetsStyle verifies Init returns the style state to zero so
// a reused Buf cannot leak bold into a new receipt.
func TestCovprBufInitResetsStyle(t *testing.T) {
	covprSetCodePage(t, "pc437", "")
	b := new(Buf)
	b.Bold(true)
	b.Reset()
	b.Init()
	b.Bold(false)
	want := []byte{
		ESC, '@', ESC, 't', escposCodeTablePC437, // Init
		ESC, '!', 0x00, ESC, 'E', 0, ESC, 'G', 0, // Bold(false) from style 0
	}
	if got := b.Bytes(); !cmp.Equal(got, want) {
		t.Errorf("Init after Reset then Bold(false) = %v, want %v", got, want)
	}
}

// TestCovprTruncateWidthEdges pins the boundary contract of TruncateWidth.
func TestCovprTruncateWidthEdges(t *testing.T) {
	tests := map[string]struct {
		s     string
		width int
		want  string
	}{
		"zero width":          {s: "abc", width: 0, want: ""},
		"negative width":      {s: "abc", width: -2, want: ""},
		"empty string":        {s: "", width: 5, want: ""},
		"exact fit":           {s: "abc", width: 3, want: "abc"},
		"shorter than width":  {s: "ab", width: 3, want: "ab"},
		"truncates ascii":     {s: "abcdef", width: 3, want: "abc"},
		"truncates by runes":  {s: "Käsekuchen", width: 5, want: "Käsek"},
		"width one":           {s: "abc", width: 1, want: "a"},
		"multibyte not split": {s: "日本語です", width: 2, want: "日本"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			if got := TruncateWidth(tt.s, tt.width); got != tt.want {
				t.Errorf("TruncateWidth(%q, %d) = %q, want %q", tt.s, tt.width, got, tt.want)
			}
		})
	}
}

// TestCovprTruncateWithEllipsisEdges pins the ellipsis contract, including the
// width==1 special case that must yield a bare ellipsis.
func TestCovprTruncateWithEllipsisEdges(t *testing.T) {
	tests := map[string]struct {
		s     string
		width int
		want  string
	}{
		"zero width":              {s: "abc", width: 0, want: ""},
		"negative width":          {s: "abc", width: -1, want: ""},
		"fits unchanged":          {s: "abc", width: 3, want: "abc"},
		"fits with room":          {s: "ab", width: 5, want: "ab"},
		"width one ellipsis":      {s: "abc", width: 1, want: "…"},
		"width one fits":          {s: "a", width: 1, want: "a"},
		"truncates with ellipsis": {s: "Käsekuchen", width: 5, want: "Käse…"},
		"width two":               {s: "abcdef", width: 2, want: "a…"},
		"empty string":            {s: "", width: 3, want: ""},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			if got := TruncateWithEllipsis(tt.s, tt.width); got != tt.want {
				t.Errorf("TruncateWithEllipsis(%q, %d) = %q, want %q", tt.s, tt.width, got, tt.want)
			}
		})
	}
}

// TestCovprPadRightEdges pins padding boundaries: exact fit, overflow, empty
// input, and non-positive widths.
func TestCovprPadRightEdges(t *testing.T) {
	tests := map[string]struct {
		s     string
		width int
		want  string
	}{
		"pads short string":              {s: "ab", width: 4, want: "ab  "},
		"exact fit unchanged":            {s: "ab", width: 2, want: "ab"},
		"overflow unchanged":             {s: "abc", width: 2, want: "abc"},
		"empty padded":                   {s: "", width: 3, want: "   "},
		"zero width":                     {s: "ab", width: 0, want: "ab"},
		"negative width":                 {s: "ab", width: -1, want: "ab"},
		"unicode width counted in runes": {s: "Ä", width: 3, want: "Ä  "},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			if got := PadRight(tt.s, tt.width); got != tt.want {
				t.Errorf("PadRight(%q, %d) = %q, want %q", tt.s, tt.width, got, tt.want)
			}
		})
	}
}

// TestCovprPadCenterEdges pins centering: odd padding puts the extra space on
// the right, overflow and non-positive widths return the input unchanged.
func TestCovprPadCenterEdges(t *testing.T) {
	tests := map[string]struct {
		s     string
		width int
		want  string
	}{
		"even pad":                 {s: "ab", width: 6, want: "  ab  "},
		"odd pad extra right":      {s: "ab", width: 5, want: " ab  "},
		"exact fit":                {s: "ab", width: 2, want: "ab"},
		"overflow":                 {s: "abc", width: 2, want: "abc"},
		"empty centered":           {s: "", width: 4, want: "    "},
		"zero width":               {s: "ab", width: 0, want: "ab"},
		"negative width":           {s: "ab", width: -3, want: "ab"},
		"unicode counted in runes": {s: "Ä", width: 4, want: " Ä  "},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			if got := PadCenter(tt.s, tt.width); got != tt.want {
				t.Errorf("PadCenter(%q, %d) = %q, want %q", tt.s, tt.width, got, tt.want)
			}
		})
	}
}

// TestCovprTextWidthEmpty pins the empty-input boundary of TextWidth.
func TestCovprTextWidthEmpty(t *testing.T) {
	if got := TextWidth(""); got != 0 {
		t.Errorf("TextWidth(\"\") = %d, want 0", got)
	}
}

// TestCovprPrintU16LE pins the little-endian encoding used by ESC/POS commands.
func TestCovprPrintU16LE(t *testing.T) {
	tests := map[string]struct {
		n    uint16
		want []byte
	}{
		"zero":           {n: 0x0000, want: []byte{0x00, 0x00}},
		"little endian":  {n: 0x1234, want: []byte{0x34, 0x12}},
		"max":            {n: 0xFFFF, want: []byte{0xFF, 0xFF}},
		"high byte zero": {n: 0x00FF, want: []byte{0xFF, 0x00}},
		"low byte zero":  {n: 0xFF00, want: []byte{0x00, 0xFF}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			if got := PrintU16LE(tt.n); !cmp.Equal(got, tt.want) {
				t.Errorf("PrintU16LE(0x%04X) = %v, want %v", tt.n, got, tt.want)
			}
		})
	}
}

// TestCovprBufFullReceiptSequence is an exact-bytes integration test of a
// realistic receipt: it pins the interplay of Init, alignment, sizing, text
// encoding, lines, feed and cut in one stream.
func TestCovprBufFullReceiptSequence(t *testing.T) {
	covprSetCodePage(t, "pc437", "")
	b := new(Buf)
	b.Init().
		AlignCenter().
		DoubleSize().
		Text("Total").
		Ln().
		NormalSize().
		AlignLeft().
		HLine(3).
		Feed(2).
		PartialCut()

	want := []byte{
		ESC, '@', ESC, 't', escposCodeTablePC437, // Init
		ESC, 'a', 1, // AlignCenter
		ESC, '!', 0x38, ESC, 'E', 1, ESC, 'G', 1, // DoubleSize
		'T', 'o', 't', 'a', 'l', '\n',
		ESC, '!', 0x00, ESC, 'E', 0, ESC, 'G', 0, // NormalSize
		ESC, 'a', 0, // AlignLeft
		'-', '-', '-', '\n', // HLine(3)
		ESC, 'd', 2, // Feed(2)
		'\n', GS, 'V', 1, // PartialCut
	}
	if got := b.Bytes(); !cmp.Equal(got, want) {
		t.Errorf("full receipt sequence = %v, want %v", got, want)
	}
}

// TestCovprTextHelpersInvariant is a property test for the pure width helpers:
// truncation never exceeds the requested width, padding always reaches exactly
// max(input, requested) width, and a shortened ellipsis result always ends in
// the ellipsis rune. These invariants protect receipt layout math.
func TestCovprTextHelpersInvariant(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		s := rapid.String().Draw(t, "s")
		w := rapid.IntRange(-2, 64).Draw(t, "width")
		sw := TextWidth(s)

		// TruncateWidth: never wider than the input; for positive widths never
		// wider than w; for non-positive widths always empty.
		tr := TruncateWidth(s, w)
		if tw := TextWidth(tr); tw > sw {
			t.Fatalf("TruncateWidth(%q, %d) = %q wider than input", s, w, tr)
		} else if w > 0 && tw > w {
			t.Fatalf("TruncateWidth(%q, %d) = %q exceeds width", s, w, tr)
		} else if w <= 0 && tw != 0 {
			t.Fatalf("TruncateWidth(%q, %d) = %q, want empty", s, w, tr)
		}

		// TruncateWithEllipsis: same width bound; a shortened result must end
		// in the ellipsis rune (a missing suffix would break column alignment).
		te := TruncateWithEllipsis(s, w)
		if tw := TextWidth(te); w > 0 && tw > w {
			t.Fatalf("TruncateWithEllipsis(%q, %d) = %q exceeds width", s, w, te)
		} else if w <= 0 && tw != 0 {
			t.Fatalf("TruncateWithEllipsis(%q, %d) = %q, want empty", s, w, te)
		}
		if w > 0 && te != s && !strings.HasSuffix(te, "…") {
			t.Fatalf("TruncateWithEllipsis(%q, %d) = %q lost its ellipsis suffix", s, w, te)
		}

		// PadRight/PadCenter: result width is exactly max(sw, w) for every w
		// (negative widths leave the string untouched, and max(sw, w) == sw).
		if got := TextWidth(PadRight(s, w)); got != max(sw, w) {
			t.Fatalf("PadRight(%q, %d) width = %d, want %d", s, w, got, max(sw, w))
		}
		if got := TextWidth(PadCenter(s, w)); got != max(sw, w) {
			t.Fatalf("PadCenter(%q, %d) width = %d, want %d", s, w, got, max(sw, w))
		}
	})
}
