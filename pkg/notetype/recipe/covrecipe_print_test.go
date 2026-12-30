package recipe

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/i5heu/MentisEterna/internal/config"
	"github.com/i5heu/MentisEterna/internal/db"
	"github.com/i5heu/MentisEterna/pkg/notetype/plugintest"
	"github.com/i5heu/MentisEterna/pkg/printer"
)

// TestCovrecipe_PrintAmountUnit covers the metric/non-metric selection
// branches. Failure mode prevented: unvalidated metric amounts being printed
// (or validated ones being ignored) on receipts.
func TestCovrecipe_PrintAmountUnit(t *testing.T) {
	cases := map[string]struct {
		ing        IngredientRow
		wantAmount string
		wantUnit   string
	}{
		"metric only":                {ing: IngredientRow{Amount: "2", Unit: "g"}, wantAmount: "2", wantUnit: "g"},
		"metric validated wins":      {ing: IngredientRow{Amount: "2", Unit: "g", NonMetricAmount: "1", NonMetricUnit: "cup", MetricValidated: true}, wantAmount: "2", wantUnit: "g"},
		"unvalidated uses nonmetric": {ing: IngredientRow{Amount: "2", Unit: "g", NonMetricAmount: "1", NonMetricUnit: "cup"}, wantAmount: "1", wantUnit: "cup"},
		"nonmetric only":             {ing: IngredientRow{NonMetricAmount: "1", NonMetricUnit: "cup"}, wantAmount: "1", wantUnit: "cup"},
		"neither":                    {ing: IngredientRow{}, wantAmount: "", wantUnit: ""},
		"metric amount only":         {ing: IngredientRow{Amount: "2"}, wantAmount: "2", wantUnit: ""},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			amount, unit := printAmountUnit(tc.ing)
			if amount != tc.wantAmount || unit != tc.wantUnit {
				t.Fatalf("printAmountUnit(%+v) = (%q, %q), want (%q, %q)", tc.ing, amount, unit, tc.wantAmount, tc.wantUnit)
			}
		})
	}
}

// TestCovrecipe_WrapLines covers WrapLines' guard and wrapping branches.
// Failure mode prevented: non-positive widths panicking or long paragraphs
// overflowing the receipt.
func TestCovrecipe_WrapLines(t *testing.T) {
	if got := WrapLines("text", 0); got != nil {
		t.Fatalf("maxWidth 0 = %v, want nil", got)
	}
	if got := WrapLines("text", -5); got != nil {
		t.Fatalf("negative maxWidth = %v, want nil", got)
	}
	got := WrapLines("hello world foo", 5)
	want := []string{"hello", "world", "foo"}
	if len(got) != len(want) {
		t.Fatalf("WrapLines = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("WrapLines = %v, want %v", got, want)
		}
	}
	// Empty paragraphs are skipped and paragraphs are trimmed.
	got = WrapLines("  a  \n\n   \nb", 40)
	if len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Fatalf("WrapLines paragraph handling = %v, want [a b]", got)
	}
	// A single word longer than the width is hard-cut, not dropped.
	got = WrapLines("aaaaaaaaaa", 4)
	if len(got) < 2 || strings.Join(got, "") != "aaaaaaaaaa" {
		t.Fatalf("long word wrapping = %v", got)
	}
}

// TestCovrecipe_WrapCutIndex covers the cut-point branches directly.
// Failure mode prevented: mid-word cuts when a space is available, or
// infinite loops on unbreakable words.
func TestCovrecipe_WrapCutIndex(t *testing.T) {
	cases := map[string]struct {
		text     string
		maxWidth int
		want     int
	}{
		"fits entirely":   {text: "abc", maxWidth: 10, want: 3},
		"cut at space":    {text: "aaaa bbbb", maxWidth: 5, want: 4},
		"cut mid word":    {text: "aaaaaaaaaa", maxWidth: 4, want: 4},
		"first rune wide": {text: "ab", maxWidth: 1, want: 1},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := wrapCutIndex(tc.text, tc.maxWidth); got != tc.want {
				t.Fatalf("wrapCutIndex(%q, %d) = %d, want %d", tc.text, tc.maxWidth, got, tc.want)
			}
		})
	}
}

// TestCovrecipe_WrapWithPrefixes covers the prefix-wrapping branches.
// Failure mode prevented: list continuation lines losing their indent or
// narrow widths producing empty output.
func TestCovrecipe_WrapWithPrefixes(t *testing.T) {
	// Empty text yields just the trimmed prefix.
	got := wrapWithPrefixes("• ", "  ", "", 40)
	if len(got) != 1 || got[0] != "•" {
		t.Fatalf("empty text = %v, want [•]", got)
	}
	// Width smaller than the prefix still emits the full text once.
	got = wrapWithPrefixes("• ", "  ", "abc", 1)
	if len(got) != 1 || got[0] != "• abc" {
		t.Fatalf("narrow width = %v, want [• abc]", got)
	}
	// Wrapping applies the continuation prefix to later lines.
	got = wrapWithPrefixes("• ", "  ", "aaaa bbbb cccc", 7)
	if len(got) < 2 {
		t.Fatalf("expected wrapping, got %v", got)
	}
	if !strings.HasPrefix(got[0], "• ") {
		t.Fatalf("first line missing prefix: %q", got[0])
	}
	for _, line := range got[1:] {
		if !strings.HasPrefix(line, "  ") {
			t.Fatalf("continuation line missing indent: %q", line)
		}
	}
}

// TestCovrecipe_WrapMarkdownLine covers the per-prefix wrapping dispatch.
// Failure mode prevented: task/quote/ordered markers misaligning on wrap.
func TestCovrecipe_WrapMarkdownLine(t *testing.T) {
	cases := map[string]struct {
		line         string
		wantPrefix   string
		wantContinue string
	}{
		"bullet":    {line: "• aaaa bbbb cccc", wantPrefix: "• ", wantContinue: "  "},
		"task":      {line: "☐ aaaa bbbb cccc", wantPrefix: "☐ ", wantContinue: "  "},
		"task done": {line: "☑ aaaa bbbb cccc", wantPrefix: "☑ ", wantContinue: "  "},
		"quote":     {line: "| aaaa bbbb cccc", wantPrefix: "| ", wantContinue: "  "},
		"ordered":   {line: "3. aaaa bbbb cccc", wantPrefix: "3. ", wantContinue: "   "},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := wrapMarkdownLine(tc.line, 8)
			if len(got) < 2 {
				t.Fatalf("expected wrapping for %q, got %v", tc.line, got)
			}
			if !strings.HasPrefix(got[0], tc.wantPrefix) {
				t.Fatalf("first line %q missing prefix %q", got[0], tc.wantPrefix)
			}
			if !strings.HasPrefix(got[1], tc.wantContinue) {
				t.Fatalf("continuation %q missing prefix %q", got[1], tc.wantContinue)
			}
		})
	}
	// Blank input stays a single blank line; plain text wraps unprefixed.
	if got := wrapMarkdownLine("   ", 40); len(got) != 1 || got[0] != "" {
		t.Fatalf("blank line = %v", got)
	}
	got := wrapMarkdownLine("aaaa bbbb cccc", 6)
	if len(got) < 2 || strings.HasPrefix(got[1], " ") {
		t.Fatalf("plain wrap = %v", got)
	}
}

// TestCovrecipe_FormatMarkdownForPrint_BlockTypes covers markdownLineToPrint's
// structural branches through the exported formatter. Failure mode prevented:
// code fences, tasks, quotes or rules rendering as raw markdown on receipts.
func TestCovrecipe_FormatMarkdownForPrint_BlockTypes(t *testing.T) {
	cases := map[string]struct {
		markdown string
		want     []string // exact expected lines
	}{
		"code fence":      {markdown: "```\nraw **code**\n```", want: []string{"raw **code**"}},
		"tilde fence":     {markdown: "~~~\nraw code\n~~~", want: []string{"raw code"}},
		"rule":            {markdown: "---", want: []string{strings.Repeat("-", 40)}},
		"heading":         {markdown: "## Title", want: []string{"Title"}},
		"task open":       {markdown: "- [ ] todo", want: []string{"☐ todo"}},
		"task done":       {markdown: "- [x] done", want: []string{"☑ done"}},
		"task done upper": {markdown: "- [X] done", want: []string{"☑ done"}},
		"bullet dash":     {markdown: "- item", want: []string{"• item"}},
		"bullet star":     {markdown: "* item", want: []string{"• item"}},
		"bullet plus":     {markdown: "+ item", want: []string{"• item"}},
		"ordered dot":     {markdown: "1. first", want: []string{"1. first"}},
		"ordered paren":   {markdown: "2) second", want: []string{"2. second"}},
		"quote":           {markdown: "> hello", want: []string{"| hello"}},
		// An empty quote collapses to a blank block that the leading/trailing
		// trim removes entirely.
		"empty quote":       {markdown: ">", want: []string{}},
		"inline formats":    {markdown: "**bold** `code` ~~strike~~", want: []string{"bold code strike"}},
		"link text":         {markdown: "[text](https://example.com)", want: []string{"text"}},
		"image placeholder": {markdown: "before ![Alt](/file/1/2) after", want: []string{"before [Image: Alt] after"}},
		// A heading whose text is only formatting marks cleans to empty and
		// is dropped entirely.
		"heading formatting only": {markdown: "# ** **", want: []string{}},
		// Blank lines inside a code fence are preserved as blank lines.
		"code fence with blank": {markdown: "```\na\n\nb\n```", want: []string{"a", "", "b"}},
		// A plain line that cleans to empty (only formatting marks) is dropped.
		// Backticks are used because "** **" matches the horizontal-rule pattern.
		"plain formatting only": {markdown: "``", want: []string{}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := FormatMarkdownForPrint(tc.markdown, 40)
			if len(got) != len(tc.want) {
				t.Fatalf("FormatMarkdownForPrint(%q) = %v, want %v", tc.markdown, got, tc.want)
			}
			for i := range tc.want {
				if got[i] != tc.want[i] {
					t.Fatalf("FormatMarkdownForPrint(%q) = %v, want %v", tc.markdown, got, tc.want)
				}
			}
		})
	}
}

// TestCovrecipe_CleanMarkdownInline covers the inline-cleaning fallback
// branches directly. Failure mode prevented: empty-alt images or empty-text
// links vanishing from printed output.
func TestCovrecipe_CleanMarkdownInline(t *testing.T) {
	cases := map[string]struct {
		in   string
		want string
	}{
		"image empty alt": {in: "![](/file/1/2)", want: "[Image]"},
		"image with alt":  {in: "![A](/file/1/2)", want: "[Image: A]"},
		// The link pattern requires at least one char of text; a
		// whitespace-only text trims to empty and falls back to the URL.
		"link whitespace text": {in: "[ ](https://example.com)", want: "https://example.com"},
		// Truly empty brackets do not match the pattern at all and pass through.
		"link empty brackets": {in: "[](https://example.com)", want: "[](https://example.com)"},
		"link with text":      {in: "[T](https://example.com)", want: "T"},
		"format marks":        {in: "**a** __b__ ~~c~~ `d` *e* _f_", want: "a b c d e f"},
		"collapses spaces":    {in: "a   b", want: "a b"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := cleanMarkdownInline(tc.in); got != tc.want {
				t.Fatalf("cleanMarkdownInline(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

// TestCovrecipe_MarkdownPrintBlocks covers block extraction edge cases.
// Failure mode prevented: CRLF bodies, image-only lines or blank runs
// producing broken receipt output.
func TestCovrecipe_MarkdownPrintBlocks(t *testing.T) {
	if got := MarkdownPrintBlocks("text", 0); got != nil {
		t.Fatalf("maxWidth 0 = %v, want nil", got)
	}
	if got := MarkdownPrintBlocks("text", -1); got != nil {
		t.Fatalf("negative maxWidth = %v, want nil", got)
	}

	t.Run("CRLF and CR normalized", func(t *testing.T) {
		for _, md := range []string{"a\r\nb", "a\rb"} {
			blocks := MarkdownPrintBlocks(md, 40)
			if len(blocks) != 2 || blocks[0].Text != "a" || blocks[1].Text != "b" {
				t.Fatalf("MarkdownPrintBlocks(%q) = %+v", md, blocks)
			}
		}
	})

	t.Run("leading and trailing blanks trimmed", func(t *testing.T) {
		blocks := MarkdownPrintBlocks("\n\nhello\n\n", 40)
		if len(blocks) != 1 || blocks[0].Kind != MarkdownPrintBlockText || blocks[0].Text != "hello" {
			t.Fatalf("blocks = %+v", blocks)
		}
	})

	t.Run("consecutive blanks collapse", func(t *testing.T) {
		blocks := MarkdownPrintBlocks("a\n\n\n\nb", 40)
		kinds := []MarkdownPrintBlockKind{}
		for _, b := range blocks {
			kinds = append(kinds, b.Kind)
		}
		want := []MarkdownPrintBlockKind{MarkdownPrintBlockText, MarkdownPrintBlockBlank, MarkdownPrintBlockText}
		if len(kinds) != len(want) {
			t.Fatalf("kinds = %v, want %v", kinds, want)
		}
		for i := range want {
			if kinds[i] != want[i] {
				t.Fatalf("kinds = %v, want %v", kinds, want)
			}
		}
	})

	t.Run("image only line becomes image block", func(t *testing.T) {
		blocks := MarkdownPrintBlocks("![Alt](/file/1/22)", 40)
		if len(blocks) != 1 || blocks[0].Kind != MarkdownPrintBlockImage || blocks[0].Alt != "Alt" || blocks[0].FileID != 22 {
			t.Fatalf("blocks = %+v", blocks)
		}
	})

	t.Run("multiple images on one line", func(t *testing.T) {
		blocks := MarkdownPrintBlocks("![A](/file/1/2) ![B](/file/1/3)", 40)
		if len(blocks) != 2 || blocks[0].FileID != 2 || blocks[1].FileID != 3 {
			t.Fatalf("blocks = %+v", blocks)
		}
	})

	t.Run("image with non-file URL keeps zero file id", func(t *testing.T) {
		blocks := MarkdownPrintBlocks("![A](https://example.com/x.png)", 40)
		if len(blocks) != 1 || blocks[0].Kind != MarkdownPrintBlockImage || blocks[0].FileID != 0 {
			t.Fatalf("blocks = %+v", blocks)
		}
	})

	t.Run("image mixed with text stays text", func(t *testing.T) {
		blocks := MarkdownPrintBlocks("![A](/file/1/2) extra", 40)
		if len(blocks) != 1 || blocks[0].Kind != MarkdownPrintBlockText || !strings.Contains(blocks[0].Text, "[Image: A]") {
			t.Fatalf("blocks = %+v", blocks)
		}
	})

	t.Run("heading adds blank block after", func(t *testing.T) {
		blocks := MarkdownPrintBlocks("# Title\nbody", 40)
		if len(blocks) != 3 || blocks[0].Text != "Title" || blocks[1].Kind != MarkdownPrintBlockBlank || blocks[2].Text != "body" {
			t.Fatalf("blocks = %+v", blocks)
		}
	})
}

// TestCovrecipe_ExtractFileIDFromMarkdownURL covers the URL parsing branches.
// Failure mode prevented: malformed image URLs yielding wrong file IDs (and
// thus printing the wrong image) or panicking.
func TestCovrecipe_ExtractFileIDFromMarkdownURL(t *testing.T) {
	cases := map[string]struct {
		in     string
		wantID int64
		wantOK bool
	}{
		"plain":           {in: "/file/1/22", wantID: 22, wantOK: true},
		"absolute url":    {in: "https://example.com/file/3/44", wantID: 44, wantOK: true},
		"title suffix":    {in: "/file/1/22 \"title\"", wantID: 22, wantOK: true},
		"angle brackets":  {in: "</file/1/7>", wantID: 7, wantOK: true},
		"no file segment": {in: "https://example.com/image.png", wantOK: false},
		"missing id part": {in: "/file/1", wantOK: false},
		"empty id part":   {in: "/file/1/", wantOK: false},
		"non numeric id":  {in: "/file/1/abc", wantOK: false},
		"zero id":         {in: "/file/1/0", wantOK: false},
		"negative id":     {in: "/file/1/-5", wantOK: false},
		"empty":           {in: "", wantOK: false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			id, ok := extractFileIDFromMarkdownURL(tc.in)
			if ok != tc.wantOK || id != tc.wantID {
				t.Fatalf("extractFileIDFromMarkdownURL(%q) = (%d, %v), want (%d, %v)", tc.in, id, ok, tc.wantID, tc.wantOK)
			}
		})
	}
}

// TestCovrecipe_MarkdownImagePlaceholder covers the placeholder branches.
func TestCovrecipe_MarkdownImagePlaceholder(t *testing.T) {
	if got := markdownImagePlaceholder(""); got != "[Image]" {
		t.Fatalf("empty alt = %q", got)
	}
	if got := markdownImagePlaceholder("  "); got != "[Image]" {
		t.Fatalf("blank alt = %q", got)
	}
	if got := markdownImagePlaceholder(" Cake "); got != "[Image: Cake]" {
		t.Fatalf("alt = %q", got)
	}
}

// TestCovrecipe_WriteMarkdownToReceipt covers the image-callback fallback
// branches. Failure mode prevented: unresolvable images crashing printing or
// vanishing silently instead of showing a placeholder.
func TestCovrecipe_WriteMarkdownToReceipt(t *testing.T) {
	t.Run("nil image printer prints placeholder", func(t *testing.T) {
		b := new(printer.Buf)
		b.Init()
		WriteMarkdownToReceipt(b, "![A](/file/1/22)", 40, nil)
		if !strings.Contains(string(b.Bytes()), "[Image: A]") {
			t.Fatalf("expected placeholder, got %q", string(b.Bytes()))
		}
	})

	t.Run("failing image printer falls back to placeholder", func(t *testing.T) {
		b := new(printer.Buf)
		b.Init()
		WriteMarkdownToReceipt(b, "![A](/file/1/22)", 40, func(b *printer.Buf, fileID int64) error {
			return context.DeadlineExceeded
		})
		if !strings.Contains(string(b.Bytes()), "[Image: A]") {
			t.Fatalf("expected placeholder fallback, got %q", string(b.Bytes()))
		}
	})

	t.Run("zero file id skips callback", func(t *testing.T) {
		b := new(printer.Buf)
		b.Init()
		called := false
		WriteMarkdownToReceipt(b, "![A](https://example.com/x.png)", 40, func(b *printer.Buf, fileID int64) error {
			called = true
			return nil
		})
		if called {
			t.Fatal("callback must not run for file id 0")
		}
		if !strings.Contains(string(b.Bytes()), "[Image: A]") {
			t.Fatalf("expected placeholder, got %q", string(b.Bytes()))
		}
	})

	t.Run("successful callback output is used", func(t *testing.T) {
		b := new(printer.Buf)
		b.Init()
		WriteMarkdownToReceipt(b, "![A](/file/1/22)", 40, func(b *printer.Buf, fileID int64) error {
			b.Text("[RAWIMAGE]")
			return nil
		})
		out := string(b.Bytes())
		if !strings.Contains(out, "[RAWIMAGE]") || strings.Contains(out, "[Image: A]") {
			t.Fatalf("expected raw image output only, got %q", out)
		}
	})
}

// TestCovrecipe_FormatRecipeReceipt_EdgeBranches covers receipt formatting
// branches the happy-path test misses. Failure mode prevented: empty
// recipes or long ingredient names producing malformed receipts.
func TestCovrecipe_FormatRecipeReceipt_EdgeBranches(t *testing.T) {
	t.Run("empty ingredients and body", func(t *testing.T) {
		buf := FormatRecipeReceipt(Payload{}, "Empty", "")
		out := string(buf.Bytes())
		if !strings.Contains(out, "(none)") {
			t.Fatalf("expected (none) ingredients marker, got %q", out)
		}
		if strings.Contains(out, "Notes") {
			t.Fatalf("empty body must not produce a Notes section, got %q", out)
		}
		if !strings.Contains(out, "Rating: 0/10") && !strings.Contains(out, "0/10") {
			t.Fatalf("expected rating line even when zero, got %q", out)
		}
		if strings.Contains(out, "Freezable") {
			t.Fatalf("non-freezable recipe must not print Freezable, got %q", out)
		}
	})

	t.Run("ingredient without amount prints name only", func(t *testing.T) {
		buf := FormatRecipeReceipt(Payload{Ingredients: []IngredientRow{{Name: "Salt"}}}, "T", "")
		if !strings.Contains(string(buf.Bytes()), "  Salt\n") {
			t.Fatalf("expected bare name line, got %q", string(buf.Bytes()))
		}
	})

	t.Run("long ingredient name is truncated with ellipsis", func(t *testing.T) {
		// The ESC/POS buffer encodes through the PC437 code page, which maps
		// the ellipsis rune to '.', so assert truncation via the plain-text
		// renderer and width-fitting via the receipt buffer.
		payload := Payload{Ingredients: []IngredientRow{{Name: strings.Repeat("x", 60), Amount: "1", Unit: "g"}}}
		text := RecipeTextPrint(payload, "T", "")
		if !strings.Contains(text, "…") {
			t.Fatalf("expected ellipsis truncation in text print, got %q", text)
		}
		if strings.Contains(text, strings.Repeat("x", 60)) {
			t.Fatalf("untruncated name present in text print: %q", text)
		}
		out := string(FormatRecipeReceipt(payload, "T", "").Bytes())
		if strings.Contains(out, strings.Repeat("x", 60)) {
			t.Fatalf("untruncated name present in receipt: %q", out)
		}
		if !strings.Contains(out, "1 g") {
			t.Fatalf("amount missing from truncated receipt line: %q", out)
		}
	})

	t.Run("text print mirrors empty branches", func(t *testing.T) {
		out := RecipeTextPrint(Payload{}, "Empty", "")
		if !strings.Contains(out, "(none)") {
			t.Fatalf("expected (none), got %q", out)
		}
		if strings.Contains(out, "Notes") {
			t.Fatalf("unexpected Notes section, got %q", out)
		}
	})
}

// TestCovrecipe_CenterPad covers centering and truncation.
func TestCovrecipe_CenterPad(t *testing.T) {
	got := CenterPad("ab", 6)
	if got != "  ab  " {
		t.Fatalf("CenterPad = %q, want %q", got, "  ab  ")
	}
	long := strings.Repeat("x", 20)
	if got := CenterPad(long, 5); got != "xxxxx" {
		t.Fatalf("CenterPad truncation = %q", got)
	}
}

// TestCovrecipe_ScalePayloadForServings_Edges covers the scaling guard
// branches. Failure mode prevented: unparseable servings zeroing out amounts
// or non-numeric amounts being corrupted on the printed receipt.
func TestCovrecipe_ScalePayloadForServings_Edges(t *testing.T) {
	base := func() Payload {
		return Payload{
			Servings: "4",
			Ingredients: []IngredientRow{
				{Name: "Flour", Amount: "200", Unit: "g", NonMetricAmount: "1", NonMetricUnit: "cup"},
				{Name: "Salt", Amount: "to taste"},
				{Name: "Pepper"},
			},
		}
	}
	cases := map[string]struct {
		baseServings string
		target       string
		wantServings string
		wantAmount   string // ingredient 0 amount after scaling
	}{
		"empty base servings": {baseServings: "", target: "8", wantServings: "", wantAmount: "200"},
		"unparseable base":    {baseServings: "four", target: "8", wantServings: "four", wantAmount: "200"},
		"zero base":           {baseServings: "0", target: "8", wantServings: "0", wantAmount: "200"},
		"negative base":       {baseServings: "-2", target: "8", wantServings: "-2", wantAmount: "200"},
		"empty target":        {baseServings: "4", target: "", wantServings: "4", wantAmount: "200"},
		"unparseable target":  {baseServings: "4", target: "many", wantServings: "4", wantAmount: "200"},
		"zero target":         {baseServings: "4", target: "0", wantServings: "4", wantAmount: "200"},
		"factor one":          {baseServings: "4", target: "4", wantServings: "4", wantAmount: "200"},
		"double":              {baseServings: "4", target: "8", wantServings: "8", wantAmount: "400"},
		"comma decimals":      {baseServings: "2,5", target: "5", wantServings: "5", wantAmount: "400"},
		"fractional result":   {baseServings: "3", target: "1", wantServings: "1", wantAmount: "66.666667"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			p := base()
			p.Servings = tc.baseServings
			scaled := ScalePayloadForServings(p, tc.target)
			if scaled.Servings != tc.wantServings {
				t.Fatalf("servings = %q, want %q", scaled.Servings, tc.wantServings)
			}
			if scaled.Ingredients[0].Amount != tc.wantAmount {
				t.Fatalf("amount = %q, want %q", scaled.Ingredients[0].Amount, tc.wantAmount)
			}
			// Non-numeric and empty amounts must survive any scaling.
			if scaled.Ingredients[1].Amount != "to taste" {
				t.Fatalf("non-numeric amount changed: %q", scaled.Ingredients[1].Amount)
			}
			if scaled.Ingredients[2].Amount != "" {
				t.Fatalf("empty amount changed: %q", scaled.Ingredients[2].Amount)
			}
		})
	}

	t.Run("non-metric amount scales alongside metric", func(t *testing.T) {
		p := base()
		scaled := ScalePayloadForServings(p, "8")
		if scaled.Ingredients[0].NonMetricAmount != "2" {
			t.Fatalf("non-metric amount = %q, want 2", scaled.Ingredients[0].NonMetricAmount)
		}
	})
}

// TestCovrecipe_ScalingHelpers covers the numeric helper branches directly.
// Failure mode prevented: NaN/Inf/zero values leaking into printed amounts.
func TestCovrecipe_ScalingHelpers(t *testing.T) {
	numCases := map[string]struct {
		in     string
		want   float64
		wantOK bool
	}{
		"empty":         {in: "", wantOK: false},
		"blank":         {in: "   ", wantOK: false},
		"letters":       {in: "abc", wantOK: false},
		"multi dot":     {in: "1.2.3", wantOK: false},
		"comma decimal": {in: "1,5", want: 1.5, wantOK: true},
		"zero":          {in: "0", wantOK: false},
		"negative":      {in: "-3", wantOK: false},
		"plain":         {in: " 3 ", want: 3, wantOK: true},
	}
	for name, tc := range numCases {
		t.Run("parse "+name, func(t *testing.T) {
			got, ok := parseRecipeNumericValue(tc.in)
			if ok != tc.wantOK || (ok && got != tc.want) {
				t.Fatalf("parseRecipeNumericValue(%q) = (%v, %v), want (%v, %v)", tc.in, got, ok, tc.want, tc.wantOK)
			}
		})
	}

	fmtCases := map[string]struct {
		in   float64
		want string
	}{
		"zero":           {in: 0, want: ""},
		"negative":       {in: -1, want: ""},
		"nan":            {in: math.NaN(), want: ""},
		"positive inf":   {in: math.Inf(1), want: ""},
		"integer":        {in: 5, want: "5"},
		"decimal":        {in: 2.5, want: "2.5"},
		"nearly integer": {in: 1 + 1e-10, want: "1"},
		"float artifact": {in: 0.1 + 0.2, want: "0.3"},
	}
	for name, tc := range fmtCases {
		t.Run("format "+name, func(t *testing.T) {
			if got := formatRecipeNumericValue(tc.in); got != tc.want {
				t.Fatalf("formatRecipeNumericValue(%v) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}

	amountCases := map[string]struct {
		amount string
		factor float64
		want   string
	}{
		"empty":           {amount: "", factor: 2, want: ""},
		"zero factor":     {amount: "5", factor: 0, want: "5"},
		"negative factor": {amount: "5", factor: -1, want: "5"},
		"nan factor":      {amount: "5", factor: math.NaN(), want: "5"},
		"non numeric":     {amount: "to taste", factor: 2, want: "to taste"},
		"scaled":          {amount: " 2 ", factor: 3, want: "6"},
	}
	for name, tc := range amountCases {
		t.Run("amount "+name, func(t *testing.T) {
			if got := scaleRecipeAmountString(tc.amount, tc.factor); got != tc.want {
				t.Fatalf("scaleRecipeAmountString(%q, %v) = %q, want %q", tc.amount, tc.factor, got, tc.want)
			}
		})
	}

	numericStringCases := map[string]struct {
		in   string
		want bool
	}{
		"empty":      {in: "", want: false},
		"dot only":   {in: ".", want: false},
		"comma only": {in: ",", want: false},
		"digits":     {in: "1.2,3", want: true},
		"letters":    {in: "1a", want: false},
	}
	for name, tc := range numericStringCases {
		t.Run("numeric string "+name, func(t *testing.T) {
			if got := isRecipeNumericString(tc.in); got != tc.want {
				t.Fatalf("isRecipeNumericString(%q) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}

	finiteCases := map[string]struct {
		in   float64
		want bool
	}{
		"nan":      {in: math.NaN(), want: false},
		"inf":      {in: math.Inf(1), want: false},
		"zero":     {in: 0, want: false},
		"negative": {in: -1, want: false},
		"positive": {in: 1, want: true},
	}
	for name, tc := range finiteCases {
		t.Run("finite "+name, func(t *testing.T) {
			if got := isFinitePositive(tc.in); got != tc.want {
				t.Fatalf("isFinitePositive(%v) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}

// covrecipeFastPrinterWrite eliminates throttled-write sleeps during print
// action tests by making every write a single chunk. It restores the previous
// value on cleanup. (WriteDelayMS=0 would NOT disable the delay — it selects
// the 50ms default — so the chunk size is the correct lever.)
func covrecipeFastPrinterWrite(t *testing.T) {
	t.Helper()
	old := config.Get().Printer.WriteChunkBytes
	config.Get().Printer.WriteChunkBytes = 1 << 20
	t.Cleanup(func() { config.Get().Printer.WriteChunkBytes = old })
}

// TestCovrecipe_PrintRecipe_Action covers the print action's error and
// fallback branches hermetically. Failure mode prevented: printer absence
// crashing the action instead of returning a preview, and invalid params or
// missing notes being silently ignored.
func TestCovrecipe_PrintRecipe_Action(t *testing.T) {
	ctx := context.Background()
	plugin := &RecipePlugin{}

	// seed creates a note with a saved config and body.
	seed := func(t *testing.T) (*db.DB, int64) {
		t.Helper()
		d := plugintest.DB(t, &RecipePlugin{})
		noteID := plugintest.CreateNote(t, d, "Print Cake", &RecipePlugin{})
		tx, err := d.Begin()
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		defer func() { _ = tx.Rollback() }()
		cfg := json.RawMessage(`{"ingredients":[{"name":"Flour","amount":"100","unit":"g"}],"servings":"2","rating":5}`)
		if err := plugin.SaveConfig(ctx, tx, 0, noteID, cfg); err != nil {
			t.Fatalf("SaveConfig: %v", err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatalf("commit: %v", err)
		}
		if _, err := d.Exec(`INSERT INTO updates (note_id, body) VALUES (?, ?)`, noteID, "Mix well."); err != nil {
			t.Fatalf("insert body: %v", err)
		}
		return d, noteID
	}

	t.Run("invalid params json", func(t *testing.T) {
		d, noteID := seed(t)
		defer func() { _ = d.Close() }()
		_, err := plugin.HandleAction(ctx, d.DB, 0, noteID, "print_recipe", json.RawMessage(`{"device_path":`))
		if err == nil || !strings.Contains(err.Error(), "invalid print params") {
			t.Fatalf("expected invalid params error, got: %v", err)
		}
	})

	t.Run("missing note", func(t *testing.T) {
		d := plugintest.DB(t, &RecipePlugin{})
		defer func() { _ = d.Close() }()
		_, err := plugin.HandleAction(ctx, d.DB, 0, 999999, "print_recipe", nil)
		if err == nil || !strings.Contains(err.Error(), "get title") {
			t.Fatalf("expected title lookup error, got: %v", err)
		}
	})

	t.Run("prints to device file", func(t *testing.T) {
		covrecipeFastPrinterWrite(t)
		d, noteID := seed(t)
		defer func() { _ = d.Close() }()
		devicePath := filepath.Join(t.TempDir(), "printer.dev")
		if err := os.WriteFile(devicePath, nil, 0o600); err != nil {
			t.Fatalf("create device file: %v", err)
		}
		// The allowlist permits the operator-configured [printer] device;
		// tests route their temp device file through that trusted path.
		oldDevice := config.Get().Printer.Device
		config.Get().Printer.Device = devicePath
		t.Cleanup(func() { config.Get().Printer.Device = oldDevice })
		params := json.RawMessage(`{"device_path":"` + devicePath + `"}`)
		result, err := plugin.HandleAction(ctx, d.DB, 0, noteID, "print_recipe", params)
		if err != nil {
			t.Fatalf("print_recipe: %v", err)
		}
		m, ok := result.(map[string]any)
		if !ok {
			t.Fatalf("expected map result, got %T", result)
		}
		if m["printed"] != true || m["device"] != devicePath {
			t.Fatalf("unexpected result: %v", m)
		}
		written, err := os.ReadFile(devicePath)
		if err != nil {
			t.Fatalf("read device file: %v", err)
		}
		if len(written) == 0 || written[0] != 0x1B || written[1] != '@' {
			t.Fatalf("expected ESC/POS init bytes, got %v", written[:min(len(written), 8)])
		}
		if !strings.Contains(string(written), "Print Cake") {
			t.Fatalf("expected title in printed bytes")
		}
	})

	// Regression (security H-1): a client-supplied device_path that is neither
	// a printer device node nor the configured device must be refused, and the
	// target file must remain untouched — previously this was an arbitrary
	// file-overwrite primitive.
	t.Run("arbitrary device path is refused without touching the file", func(t *testing.T) {
		d, noteID := seed(t)
		defer func() { _ = d.Close() }()
		target := filepath.Join(t.TempDir(), "victim.txt")
		const original = "ORIGINAL-CONTENT-DO-NOT-TOUCH"
		if err := os.WriteFile(target, []byte(original), 0o600); err != nil {
			t.Fatalf("create target: %v", err)
		}
		for _, path := range []string{target, "/etc/passwd", "../../etc/passwd", "/tmp/evil", "/dev/full"} {
			params := json.RawMessage(`{"device_path":"` + path + `"}`)
			if _, err := plugin.HandleAction(ctx, d.DB, 0, noteID, "print_recipe", params); err == nil {
				t.Fatalf("device_path %q must be refused by the allowlist", path)
			} else if !strings.Contains(err.Error(), "refusing device path") {
				t.Fatalf("device_path %q: expected allowlist refusal, got: %v", path, err)
			}
		}
		got, err := os.ReadFile(target)
		if err != nil {
			t.Fatalf("read target: %v", err)
		}
		if string(got) != original {
			t.Fatalf("target file was modified: %q", got)
		}
	})

	t.Run("unwritable device path returns preview", func(t *testing.T) {
		d, noteID := seed(t)
		defer func() { _ = d.Close() }()
		// Route the nonexistent path through the configured device so it
		// passes the allowlist and exercises the open-failure preview fallback.
		oldDevice := config.Get().Printer.Device
		config.Get().Printer.Device = "/nonexistent/covrecipe-printer"
		t.Cleanup(func() { config.Get().Printer.Device = oldDevice })
		params := json.RawMessage(`{"device_path":"/nonexistent/covrecipe-printer"}`)
		result, err := plugin.HandleAction(ctx, d.DB, 0, noteID, "print_recipe", params)
		if err != nil {
			t.Fatalf("expected preview fallback, got error: %v", err)
		}
		m := result.(map[string]any)
		if m["printed"] != false {
			t.Fatalf("expected printed=false, got %v", m)
		}
		preview, _ := m["preview"].(string)
		if !strings.Contains(preview, "Print Cake") || !strings.Contains(preview, "Flour") {
			t.Fatalf("preview missing content: %q", preview)
		}
		if errStr, _ := m["error"].(string); errStr == "" {
			t.Fatalf("expected error detail in preview result: %v", m)
		}
	})

	t.Run("no device configured returns preview", func(t *testing.T) {
		// Hermetic only while no printer device is configured and no
		// /dev/usb/lp* nodes exist (verified in the test environment).
		oldDevice := config.Get().Printer.Device
		config.Get().Printer.Device = ""
		t.Cleanup(func() { config.Get().Printer.Device = oldDevice })

		d, noteID := seed(t)
		defer func() { _ = d.Close() }()
		result, err := plugin.HandleAction(ctx, d.DB, 0, noteID, "print_recipe", nil)
		if err != nil {
			t.Fatalf("expected preview fallback, got error: %v", err)
		}
		m := result.(map[string]any)
		if m["printed"] != false {
			t.Fatalf("expected printed=false, got %v", m)
		}
	})

	t.Run("load config failure surfaces", func(t *testing.T) {
		d, noteID := seed(t)
		defer func() { _ = d.Close() }()
		if _, err := d.Exec(`DROP TABLE ct_recipe_ingredients`); err != nil {
			t.Fatalf("drop: %v", err)
		}
		_, err := plugin.HandleAction(ctx, d.DB, 0, noteID, "print_recipe", nil)
		if err == nil || !strings.Contains(err.Error(), "load config for print") {
			t.Fatalf("expected load config error, got: %v", err)
		}
	})

	t.Run("send failure surfaces as error", func(t *testing.T) {
		// /dev/full opens successfully but every write fails with ENOSPC,
		// exercising the post-connect send error branch hermetically. It is
		// routed through the configured device so it passes the allowlist.
		if _, err := os.Stat("/dev/full"); err != nil {
			t.Skip("/dev/full not available")
		}
		oldDevice := config.Get().Printer.Device
		config.Get().Printer.Device = "/dev/full"
		t.Cleanup(func() { config.Get().Printer.Device = oldDevice })
		d, noteID := seed(t)
		defer func() { _ = d.Close() }()
		params := json.RawMessage(`{"device_path":"/dev/full"}`)
		_, err := plugin.HandleAction(ctx, d.DB, 0, noteID, "print_recipe", params)
		if err == nil || !strings.Contains(err.Error(), "send to printer") {
			t.Fatalf("expected send error, got: %v", err)
		}
	})

	t.Run("unresolvable body image falls back to placeholder", func(t *testing.T) {
		// Media storage is unconfigured in tests, so PrintNoteImage fails and
		// the receipt must fall back to the readable placeholder.
		oldCacheDir := config.Get().Media.CacheDir
		config.Get().Media.CacheDir = ""
		t.Cleanup(func() { config.Get().Media.CacheDir = oldCacheDir })

		covrecipeFastPrinterWrite(t)
		d, noteID := seed(t)
		defer func() { _ = d.Close() }()
		if _, err := d.Exec(`INSERT INTO updates (note_id, body) VALUES (?, ?)`, noteID, "![Slice](/file/1/99)"); err != nil {
			t.Fatalf("insert image body: %v", err)
		}
		devicePath := filepath.Join(t.TempDir(), "printer.dev")
		if err := os.WriteFile(devicePath, nil, 0o600); err != nil {
			t.Fatalf("create device file: %v", err)
		}
		oldDevice := config.Get().Printer.Device
		config.Get().Printer.Device = devicePath
		t.Cleanup(func() { config.Get().Printer.Device = oldDevice })
		params := json.RawMessage(`{"device_path":"` + devicePath + `"}`)
		result, err := plugin.HandleAction(ctx, d.DB, 0, noteID, "print_recipe", params)
		if err != nil {
			t.Fatalf("print_recipe: %v", err)
		}
		if result.(map[string]any)["printed"] != true {
			t.Fatalf("expected printed=true, got %v", result)
		}
		written, err := os.ReadFile(devicePath)
		if err != nil {
			t.Fatalf("read device file: %v", err)
		}
		if !strings.Contains(string(written), "[Image: Slice]") {
			t.Fatalf("expected image placeholder in receipt, got %q", string(written))
		}
	})

	t.Run("display servings scales preview amounts", func(t *testing.T) {
		d, noteID := seed(t)
		defer func() { _ = d.Close() }()
		oldDevice := config.Get().Printer.Device
		config.Get().Printer.Device = "/nonexistent/covrecipe-printer"
		t.Cleanup(func() { config.Get().Printer.Device = oldDevice })
		params := json.RawMessage(`{"device_path":"/nonexistent/covrecipe-printer","display_servings":"4"}`)
		result, err := plugin.HandleAction(ctx, d.DB, 0, noteID, "print_recipe", params)
		if err != nil {
			t.Fatalf("print_recipe: %v", err)
		}
		preview := result.(map[string]any)["preview"].(string)
		// 100 g at 2 servings scaled to 4 servings → 200 g.
		if !strings.Contains(preview, "200 g") {
			t.Fatalf("expected scaled amount 200 g in preview, got %q", preview)
		}
	})
}

// TestCovrecipe_LoadNoteImage_MediaConfigUnavailable covers the media error
// path hermetically: without media.cache_dir the load must fail with a
// wrapped error rather than panicking. Failure mode prevented: printing a
// recipe with images crashing when media storage is unconfigured.
func TestCovrecipe_LoadNoteImage_MediaConfigUnavailable(t *testing.T) {
	oldCacheDir := config.Get().Media.CacheDir
	config.Get().Media.CacheDir = ""
	t.Cleanup(func() { config.Get().Media.CacheDir = oldCacheDir })

	d := plugintest.DB(t, &RecipePlugin{})
	defer func() { _ = d.Close() }()

	if _, err := LoadNoteImage(context.Background(), d.DB, 1); err == nil {
		t.Fatal("expected media config error")
	} else if !strings.Contains(err.Error(), "media config unavailable") {
		t.Fatalf("unexpected error: %v", err)
	}

	b := new(printer.Buf)
	b.Init()
	if err := PrintNoteImage(context.Background(), b, d.DB, 1); err == nil {
		t.Fatal("expected PrintNoteImage to propagate the media config error")
	}
}

// TestCovrecipe_LoadNoteImage_MissingFile covers the read-failure branch with
// a fully configured (but empty) media service: the file record lookup fails
// before any network access, keeping the test hermetic. Failure mode
// prevented: printing a recipe whose image row was deleted crashing instead
// of returning an error.
func TestCovrecipe_LoadNoteImage_MissingFile(t *testing.T) {
	oldCacheDir := config.Get().Media.CacheDir
	oldEndpoints := config.Get().Media.Endpoints
	config.Get().Media.CacheDir = t.TempDir()
	config.Get().Media.Endpoints = []config.MediaEndpointConfig{{ID: "covrecipe", Bucket: "bucket", Endpoint: "http://127.0.0.1:1"}}
	t.Cleanup(func() {
		config.Get().Media.CacheDir = oldCacheDir
		config.Get().Media.Endpoints = oldEndpoints
	})
	// BuildEndpoints requires credentials in env; dummy values are fine
	// because the read fails at the file-record lookup before any dial.
	t.Setenv("MEDIA_S3_COVRECIPE_ACCESS_KEY_ID", "dummy")
	t.Setenv("MEDIA_S3_COVRECIPE_SECRET_ACCESS_KEY", "dummy")

	d := plugintest.DB(t, &RecipePlugin{})
	defer func() { _ = d.Close() }()

	_, err := LoadNoteImage(context.Background(), d.DB, 999999)
	if err == nil {
		t.Fatal("expected read error for missing file")
	}
	if !strings.Contains(err.Error(), "read image file 999999") {
		t.Fatalf("unexpected error: %v", err)
	}

	b := new(printer.Buf)
	b.Init()
	if err := PrintNoteImage(context.Background(), b, d.DB, 999999); err == nil {
		t.Fatal("expected PrintNoteImage to propagate the read error")
	}
}
