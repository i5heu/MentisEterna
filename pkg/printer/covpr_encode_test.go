package printer

import (
	"testing"
	"unicode/utf8"

	"github.com/google/go-cmp/cmp"
	"pgregory.net/rapid"

	"github.com/i5heu/MentisEterna/internal/config"
)

// covprSetCodePage points the global config at the given codepage/usb_id and
// restores defaults afterwards. The printer package reads config through the
// package-global config.Get(), so tests that touch it must not run in parallel.
func covprSetCodePage(t *testing.T, codePage, usbID string) {
	t.Helper()
	config.Reset()
	t.Cleanup(config.Reset)
	config.Get().Printer.CodePage = codePage
	config.Get().Printer.USBID = usbID
}

// TestCovprConfiguredCodePage pins the full codepage-selection contract:
// every accepted alias, case/whitespace insensitivity, the auto mode, and the
// unknown-value fallback. A regression here would silently print mojibake on
// real hardware.
func TestCovprConfiguredCodePage(t *testing.T) {
	tests := map[string]struct {
		codePage  string
		usbID     string
		wantName  string
		wantTable byte
	}{
		"empty defaults to pc437":         {codePage: "", wantName: "pc437", wantTable: escposCodeTablePC437},
		"auto with tm-t88iii usb id":      {codePage: "auto", usbID: "08a6:003d", wantName: "pc437", wantTable: escposCodeTablePC437},
		"auto with other usb id":          {codePage: "auto", usbID: "04b8:0202", wantName: "pc437", wantTable: escposCodeTablePC437},
		"auto with empty usb id":          {codePage: "auto", wantName: "pc437", wantTable: escposCodeTablePC437},
		"numeric 0 alias":                 {codePage: "0", wantName: "pc437", wantTable: escposCodeTablePC437},
		"pc437 alias":                     {codePage: "pc437", wantName: "pc437", wantTable: escposCodeTablePC437},
		"cp437 alias":                     {codePage: "cp437", wantName: "pc437", wantTable: escposCodeTablePC437},
		"tm-t88iii alias":                 {codePage: "tm-t88iii", wantName: "pc437", wantTable: escposCodeTablePC437},
		"numeric 16 alias":                {codePage: "16", wantName: "wpc1252", wantTable: escposCodeTableWPC1252},
		"wpc1252 alias":                   {codePage: "wpc1252", wantName: "wpc1252", wantTable: escposCodeTableWPC1252},
		"cp1252 alias":                    {codePage: "cp1252", wantName: "wpc1252", wantTable: escposCodeTableWPC1252},
		"windows1252 alias":               {codePage: "windows1252", wantName: "wpc1252", wantTable: escposCodeTableWPC1252},
		"windows-1252 alias":              {codePage: "windows-1252", wantName: "wpc1252", wantTable: escposCodeTableWPC1252},
		"case and whitespace insensitive": {codePage: "  WPC1252 ", wantName: "wpc1252", wantTable: escposCodeTableWPC1252},
		"unknown falls back to pc437":     {codePage: "utf-8", wantName: "pc437", wantTable: escposCodeTablePC437},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			covprSetCodePage(t, tt.codePage, tt.usbID)
			cp := configuredCodePage()
			if cp.name != tt.wantName {
				t.Errorf("configuredCodePage().name = %q, want %q", cp.name, tt.wantName)
			}
			if cp.table != tt.wantTable {
				t.Errorf("configuredCodePage().table = %d, want %d", cp.table, tt.wantTable)
			}
			if cp.encode == nil {
				t.Fatal("configuredCodePage().encode must never be nil")
			}
			// The selected encoder must agree with the advertised table: the
			// Euro sign exists in wpc1252 (0x80) but not in pc437 ('?').
			got := cp.encode("€")
			if tt.wantName == "wpc1252" {
				if !cmp.Equal(got, []byte{0x80}) {
					t.Errorf("wpc1252 encoder emitted %v for €, want [0x80]", got)
				}
			} else if !cmp.Equal(got, []byte{'?'}) {
				t.Errorf("pc437 encoder emitted %v for €, want ['?']", got)
			}
		})
	}
}

// TestCovprConfiguredCodePageName covers the exported name accessor for both
// codepages and the fallback path.
func TestCovprConfiguredCodePageName(t *testing.T) {
	tests := map[string]struct {
		codePage string
		want     string
	}{
		"pc437":            {codePage: "pc437", want: "pc437"},
		"wpc1252":          {codePage: "wpc1252", want: "wpc1252"},
		"unknown fallback": {codePage: "bogus", want: "pc437"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			covprSetCodePage(t, tt.codePage, "")
			if got := ConfiguredCodePageName(); got != tt.want {
				t.Errorf("ConfiguredCodePageName() = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestCovprNormalizeCommonRune pins each special-cased rune: NUL is dropped,
// tab expands to four spaces, CR/LF pass through, NBSP and the Unicode minus
// are folded to ASCII, and everything else is left to the encoders.
func TestCovprNormalizeCommonRune(t *testing.T) {
	tests := map[string]struct {
		r         rune
		wantBytes []byte
		wantOK    bool
	}{
		"nul is dropped":               {r: 0, wantBytes: nil, wantOK: true},
		"tab expands to spaces":        {r: '\t', wantBytes: []byte{' ', ' ', ' ', ' '}, wantOK: true},
		"line feed passes":             {r: '\n', wantBytes: []byte{'\n'}, wantOK: true},
		"carriage return passes":       {r: '\r', wantBytes: []byte{'\r'}, wantOK: true},
		"nbsp becomes space":           {r: '\u00A0', wantBytes: []byte{' '}, wantOK: true},
		"unicode minus becomes hyphen": {r: '\u2212', wantBytes: []byte{'-'}, wantOK: true},
		"plain ascii not handled":      {r: 'A', wantBytes: nil, wantOK: false},
		"umlaut not handled":           {r: 'Ä', wantBytes: nil, wantOK: false},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			gotBytes, gotOK := normalizeCommonRune(tt.r)
			if gotOK != tt.wantOK {
				t.Fatalf("normalizeCommonRune(%U) ok = %v, want %v", tt.r, gotOK, tt.wantOK)
			}
			if !cmp.Equal(gotBytes, tt.wantBytes) {
				t.Errorf("normalizeCommonRune(%U) = %v, want %v", tt.r, gotBytes, tt.wantBytes)
			}
		})
	}
}

// TestCovprEncodePC437 pins the PC437 encoder branch by branch: printable
// ASCII passthrough, the typographic-dash/quote/bullet/ellipsis folding, the
// specials table, and the '?' replacement for unmappable runes.
func TestCovprEncodePC437(t *testing.T) {
	tests := map[string]struct {
		in   string
		want []byte
	}{
		"empty string":                      {in: "", want: []byte{}},
		"printable ascii":                   {in: "Hello, World! 123", want: []byte("Hello, World! 123")},
		"ascii boundaries":                  {in: " ~", want: []byte{' ', '~'}}, // 0x20 and 0x7E are both printable
		"del is unmappable":                 {in: "\x7f", want: []byte{'?'}},    // 0x7F is outside 0x20..0x7E and not in specials
		"control char":                      {in: "\x01", want: []byte{'?'}},
		"nul dropped":                       {in: "a\x00b", want: []byte{'a', 'b'}},
		"tab expands":                       {in: "a\tb", want: []byte{'a', ' ', ' ', ' ', ' ', 'b'}},
		"newline kept":                      {in: "a\nb", want: []byte{'a', '\n', 'b'}},
		"carriage return kept":              {in: "a\rb", want: []byte{'a', '\r', 'b'}},
		"nbsp folded":                       {in: "a\u00A0b", want: []byte{'a', ' ', 'b'}},
		"unicode minus folded":              {in: "5\u22123", want: []byte{'5', '-', '3'}},
		"dash variants fold":                {in: "\u2010\u2011\u2012\u2013\u2014\u2015", want: []byte("------")},
		"single quotes fold":                {in: "\u2018\u2019\u2032", want: []byte("'''")},
		"double quotes fold":                {in: "\u201C\u201D\u2033", want: []byte{'"', '"', '"'}},
		"bullet folds to star":              {in: "\u2022", want: []byte{'*'}},
		"ellipsis folds to dot":             {in: "\u2026", want: []byte{'.'}},
		"german umlauts from specials":      {in: "ÄäÖöÜüß", want: []byte{0x8E, 0x84, 0x99, 0x94, 0x9A, 0x81, 0xE1}},
		"box drawing from specials":         {in: "─│┌┐└┘", want: []byte{0xC4, 0xB3, 0xDA, 0xBF, 0xC0, 0xD9}},
		"currency from specials":            {in: "¢£¥", want: []byte{0x9B, 0x9C, 0x9D}},
		"greek from specials":               {in: "αßπ", want: []byte{0xE0, 0xE1, 0xE3}},
		"unmappable cjk becomes question":   {in: "中", want: []byte{'?'}},
		"unmappable emoji becomes question": {in: "🙂", want: []byte{'?'}},
		"mixed content":                     {in: "Total: 5€", want: []byte("Total: 5?")},
		// The Euro sign is two bytes in UTF-8 but one unmappable rune: it must
		// collapse to a single '?' — a byte-oriented encoder would emit two.
		"euro collapses to one question": {in: "€", want: []byte{'?'}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			got := encodePC437(tt.in)
			if !cmp.Equal(got, tt.want) {
				t.Errorf("encodePC437(%q) = %v, want %v", tt.in, got, tt.want)
			}
		})
	}
}

// TestCovprEncodeWindows1252 pins the WPC1252 encoder: printable ASCII and the
// 0xA0..0xFF Latin-1 range pass through, the Windows-1252 specials table maps
// typographic characters, and everything else becomes '?'.
func TestCovprEncodeWindows1252(t *testing.T) {
	tests := map[string]struct {
		in   string
		want []byte
	}{
		"empty string":                     {in: "", want: []byte{}},
		"printable ascii":                  {in: "Hello", want: []byte("Hello")},
		"latin-1 range passes through":     {in: "ÄäÖöÜüß", want: []byte{0xC4, 0xE4, 0xD6, 0xF6, 0xDC, 0xFC, 0xDF}},
		"latin-1 upper boundary":           {in: "\u00FF", want: []byte{0xFF}},
		"just below latin-1 range":         {in: "\u009F", want: []byte{'?'}}, // 0x9F < 0xA0 and not in specials
		"euro from specials":               {in: "€", want: []byte{0x80}},
		"typographic quotes from specials": {in: "\u2018\u2019\u201C\u201D", want: []byte{0x91, 0x92, 0x93, 0x94}},
		"dashes from specials":             {in: "\u2013\u2014", want: []byte{0x96, 0x97}},
		"ellipsis from specials":           {in: "\u2026", want: []byte{0x85}},
		"bullet from specials":             {in: "\u2022", want: []byte{0x95}},
		"trademark from specials":          {in: "™", want: []byte{0x99}},
		"unlike pc437 greek is unmappable": {in: "α", want: []byte{'?'}},
		"unmappable cjk":                   {in: "中", want: []byte{'?'}},
		"control char":                     {in: "\x01", want: []byte{'?'}},
		"del":                              {in: "\x7f", want: []byte{'?'}},
		"nul dropped":                      {in: "a\x00b", want: []byte{'a', 'b'}},
		"tab expands":                      {in: "\t", want: []byte{' ', ' ', ' ', ' '}},
		"nbsp normalized to ascii space":   {in: "\u00A0", want: []byte{' '}},
		// NBSP is inside 0xA0..0xFF but normalizeCommonRune wins first: it must
		// become an ASCII space (0x20), not 0xA0.
		"unicode minus folded": {in: "\u2212", want: []byte{'-'}},
		"newline kept":         {in: "\n", want: []byte{'\n'}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			got := encodeWindows1252(tt.in)
			if !cmp.Equal(got, tt.want) {
				t.Errorf("encodeWindows1252(%q) = %v, want %v", tt.in, got, tt.want)
			}
		})
	}
}

// TestCovprEncodePrintableASCIIInvariant is a property test: any string made
// solely of printable ASCII runes (0x20..0x7E) must encode to itself under
// both codepages. A regression that escapes or drops ASCII bytes would corrupt
// every receipt.
func TestCovprEncodePrintableASCIIInvariant(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		// Build strings exclusively from the printable ASCII range.
		runes := rapid.SliceOfN(rapid.RuneFrom([]rune(
			"abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789 !\"#$%&'()*+,-./:;<=>?@[\\]^_`{|}~"),
		), 0, 64).Draw(t, "printable")
		s := string(runes)
		if got := encodePC437(s); !cmp.Equal(got, []byte(s)) {
			t.Fatalf("encodePC437(%q) = %v, want identity", s, got)
		}
		if got := encodeWindows1252(s); !cmp.Equal(got, []byte(s)) {
			t.Fatalf("encodeWindows1252(%q) = %v, want identity", s, got)
		}
	})
}

// TestCovprEncodeOutputInvariant is a property test over arbitrary Unicode
// input: encoding must never emit raw control bytes other than CR/LF (those
// would put the printer into an unexpected command state), must never expand
// a rune beyond the four-byte tab expansion, and must be deterministic.
func TestCovprEncodeOutputInvariant(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		s := rapid.String().Draw(t, "input")
		for _, enc := range []struct {
			name string
			fn   func(string) []byte
		}{{"pc437", encodePC437}, {"wpc1252", encodeWindows1252}} {
			out := enc.fn(s)
			// No byte below 0x20 may survive except CR and LF: other control
			// bytes would be interpreted as ESC/POS commands by the printer.
			for _, b := range out {
				if b < 0x20 && b != '\n' && b != '\r' {
					t.Fatalf("%s encoder emitted control byte 0x%02x for input %q", enc.name, b, s)
				}
			}
			// Each input rune yields at most 4 output bytes (tab expansion);
			// a byte-oriented encoder would violate this for multi-byte runes.
			if max := 4 * utf8.RuneCountInString(s); len(out) > max {
				t.Fatalf("%s encoder expanded %q to %d bytes, max %d", enc.name, s, len(out), max)
			}
			// Determinism: encoding the same input twice must be identical.
			if again := enc.fn(s); !cmp.Equal(out, again) {
				t.Fatalf("%s encoder not deterministic for %q", enc.name, s)
			}
		}
	})
}
