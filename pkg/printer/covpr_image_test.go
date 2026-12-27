package printer

import (
	"bytes"
	"image"
	"image/color"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"pgregory.net/rapid"

	"github.com/i5heu/MentisEterna/internal/config"
)

// covprResetConfig restores default config for tests that depend on the
// default image threshold/darkness values.
func covprResetConfig(t *testing.T) {
	t.Helper()
	config.Reset()
	t.Cleanup(config.Reset)
}

// covprUniformGray returns a w×h opaque grayscale image filled with value v.
func covprUniformGray(w, h int, v uint8) *image.Gray {
	img := image.NewGray(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetGray(x, y, color.Gray{Y: v})
		}
	}
	return img
}

// TestCovprConfiguredImageThreshold pins the threshold fallback contract:
// out-of-range and zero values mean "use the default", valid values (including
// the 255 boundary) pass through.
func TestCovprConfiguredImageThreshold(t *testing.T) {
	tests := map[string]struct {
		configured float64
		want       float64
	}{
		"negative means default":  {configured: -1, want: defaultImageThreshold},
		"above 255 means default": {configured: 256, want: defaultImageThreshold},
		"zero means default":      {configured: 0, want: defaultImageThreshold},
		"default passes through":  {configured: 120, want: 120},
		"fraction passes through": {configured: 100.5, want: 100.5},
		"255 boundary valid":      {configured: 255, want: 255},
		"tiny positive valid":     {configured: 0.5, want: 0.5},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			covprResetConfig(t)
			config.Get().Printer.ImageThreshold = tt.configured
			if got := configuredImageThreshold(); got != tt.want {
				t.Errorf("configuredImageThreshold() = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestCovprConfiguredImageDarknessScale pins the darkness-scale fallback:
// non-positive values mean "use the default", positive values pass through.
func TestCovprConfiguredImageDarknessScale(t *testing.T) {
	tests := map[string]struct {
		configured float64
		want       float64
	}{
		"negative means default":   {configured: -0.5, want: defaultImageDarknessScale},
		"zero means default":       {configured: 0, want: defaultImageDarknessScale},
		"default passes through":   {configured: 0.96, want: 0.96},
		"above one passes through": {configured: 1.5, want: 1.5},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			covprResetConfig(t)
			config.Get().Printer.ImageDarknessScale = tt.configured
			if got := configuredImageDarknessScale(); got != tt.want {
				t.Errorf("configuredImageDarknessScale() = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestCovprRasterizeMonoErrors pins the input-validation contract: nil images
// and zero-area images must return errors, not panics.
func TestCovprRasterizeMonoErrors(t *testing.T) {
	covprResetConfig(t)
	tests := map[string]image.Image{
		"nil image":       nil,
		"zero-area image": image.NewRGBA(image.Rect(0, 0, 0, 0)),
	}
	for name, img := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := rasterizeMono(img, 64); err == nil {
				t.Errorf("rasterizeMono(%s) should return an error", name)
			}
		})
	}
}

// TestCovprRasterizeMonoScaling pins the aspect-ratio-preserving downscale:
// images wider than maxWidth are shrunk proportionally, narrower ones keep
// their size.
func TestCovprRasterizeMonoScaling(t *testing.T) {
	covprResetConfig(t)
	tests := map[string]struct {
		srcW, srcH int
		maxWidth   int
		wantW      int
		wantH      int
	}{
		"downscale halves":          {srcW: 100, srcH: 50, maxWidth: 10, wantW: 10, wantH: 5},
		"narrower stays":            {srcW: 8, srcH: 4, maxWidth: 64, wantW: 8, wantH: 4},
		"exact maxWidth stays":      {srcW: 16, srcH: 16, maxWidth: 16, wantW: 16, wantH: 16},
		"rounding up":               {srcW: 100, srcH: 33, maxWidth: 10, wantW: 10, wantH: 3},
		"zero maxWidth default":     {srcW: 600, srcH: 10, maxWidth: 0, wantW: DefaultImageMaxWidth, wantH: 9},
		"negative maxWidth default": {srcW: 600, srcH: 10, maxWidth: -3, wantW: DefaultImageMaxWidth, wantH: 9},
		"height clamps to one":      {srcW: 100, srcH: 1, maxWidth: 1, wantW: 1, wantH: 1},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			raster, err := rasterizeMono(covprUniformGray(tt.srcW, tt.srcH, 200), tt.maxWidth)
			if err != nil {
				t.Fatalf("rasterizeMono returned error: %v", err)
			}
			if raster.width != tt.wantW || raster.height != tt.wantH {
				t.Errorf("raster size = %dx%d, want %dx%d",
					raster.width, raster.height, tt.wantW, tt.wantH)
			}
			if len(raster.black) != raster.width*raster.height {
				t.Errorf("len(black) = %d, want %d", len(raster.black), raster.width*raster.height)
			}
		})
	}
}

// TestCovprRasterizeMonoBlackWhite pins the threshold behavior at the
// extremes: a pure-white image dithers to no black pixels (zero error
// diffusion), while a pure-black image produces black pixels.
func TestCovprRasterizeMonoBlackWhite(t *testing.T) {
	covprResetConfig(t)

	white, err := rasterizeMono(covprUniformGray(4, 4, 255), 64)
	if err != nil {
		t.Fatal(err)
	}
	for i, b := range white.black {
		if b {
			t.Errorf("white image: black[%d] = true, want all false", i)
		}
	}

	black, err := rasterizeMono(covprUniformGray(4, 4, 0), 64)
	if err != nil {
		t.Fatal(err)
	}
	if !black.black[0] {
		t.Error("black image: first pixel must be black")
	}
	count := 0
	for _, b := range black.black {
		if b {
			count++
		}
	}
	if count == 0 {
		t.Error("black image: expected at least one black pixel")
	}
}

// TestCovprRasterizeMonoAlphaBlending pins the alpha compositing: a fully
// transparent pixel is treated as white (paper), an opaque black pixel as
// black. Getting this wrong would print empty rectangles as solid blocks.
func TestCovprRasterizeMonoAlphaBlending(t *testing.T) {
	covprResetConfig(t)
	tests := map[string]struct {
		c         color.NRGBA
		wantBlack bool
	}{
		"opaque black is black":   {c: color.NRGBA{R: 0, G: 0, B: 0, A: 255}, wantBlack: true},
		"transparent is white":    {c: color.NRGBA{R: 0, G: 0, B: 0, A: 0}, wantBlack: false},
		"transparent white white": {c: color.NRGBA{R: 255, G: 255, B: 255, A: 0}, wantBlack: false},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			img := image.NewNRGBA(image.Rect(0, 0, 1, 1))
			img.SetNRGBA(0, 0, tt.c)
			raster, err := rasterizeMono(img, 1)
			if err != nil {
				t.Fatal(err)
			}
			if raster.black[0] != tt.wantBlack {
				t.Errorf("black[0] = %v, want %v for %+v", raster.black[0], tt.wantBlack, tt.c)
			}
		})
	}
}

// TestCovprDiffuseErrorBounds pins the bounds checking of the Floyd-Steinberg
// diffusion helper directly, including the y<0 case that rasterizeMono's
// call sites never produce.
func TestCovprDiffuseErrorBounds(t *testing.T) {
	tests := map[string]struct {
		x, y      int
		wantDelta float64
	}{
		"in bounds":        {x: 1, y: 1, wantDelta: 0.5},
		"x negative":       {x: -1, y: 1, wantDelta: 0},
		"y negative":       {x: 1, y: -1, wantDelta: 0},
		"x at width":       {x: 3, y: 1, wantDelta: 0},
		"y at height":      {x: 1, y: 2, wantDelta: 0},
		"corner out":       {x: 3, y: 2, wantDelta: 0},
		"origin in bounds": {x: 0, y: 0, wantDelta: 0.5},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			buf := make([]float64, 6) // 3x2
			diffuseError(buf, 3, 2, tt.x, tt.y, 0.5)
			want := make([]float64, 6)
			if tt.wantDelta != 0 {
				want[tt.y*3+tt.x] = tt.wantDelta
			}
			if !cmp.Equal(buf, want) {
				t.Errorf("diffuseError(%d,%d) buf = %v, want %v", tt.x, tt.y, buf, want)
			}
		})
	}
}

// TestCovprImageBitColumnWrapper covers the DefaultImageMaxWidth wrapper.
func TestCovprImageBitColumnWrapper(t *testing.T) {
	covprResetConfig(t)
	b := new(Buf)
	if err := b.ImageBitColumn(covprUniformGray(2, 2, 0)); err != nil {
		t.Fatalf("ImageBitColumn returned error: %v", err)
	}
	if !bytes.Contains(b.Bytes(), []byte{ESC, '*', 33}) {
		t.Errorf("ImageBitColumn output missing ESC * 33 command: %v", b.Bytes())
	}
}

// TestCovprImageBitColumnWidthErrors pins error propagation from rasterization.
func TestCovprImageBitColumnWidthErrors(t *testing.T) {
	covprResetConfig(t)
	tests := map[string]image.Image{
		"nil image":       nil,
		"zero-area image": image.NewRGBA(image.Rect(0, 0, 0, 0)),
	}
	for name, img := range tests {
		t.Run(name, func(t *testing.T) {
			b := new(Buf)
			if err := b.ImageBitColumnWidth(img, 64); err == nil {
				t.Errorf("ImageBitColumnWidth(%s) should return an error", name)
			}
		})
	}
}

// TestCovprImageBitColumnExactBytes pins the complete byte stream for a 1×1
// black image: tightened line spacing, one 24-dot column band with only the
// top bit set, newline, and the deferred line-spacing reset.
func TestCovprImageBitColumnExactBytes(t *testing.T) {
	covprResetConfig(t)
	tests := map[string]struct {
		v    uint8
		want []byte
	}{
		"black pixel sets top bit": {
			v: 0,
			want: []byte{
				ESC, '3', defaultImageLineSpacingDots,
				ESC, '*', 33, 1, 0, // 24-dot mode, width 1 (little-endian)
				0x80, 0x00, 0x00, // column: bit 0 (top row) black
				'\n',
				ESC, '2', // deferred ResetLineSpacing
			},
		},
		"white pixel leaves column empty": {
			v: 255,
			want: []byte{
				ESC, '3', defaultImageLineSpacingDots,
				ESC, '*', 33, 1, 0,
				0x00, 0x00, 0x00,
				'\n',
				ESC, '2',
			},
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			b := new(Buf)
			if err := b.ImageBitColumnWidth(covprUniformGray(1, 1, tt.v), 1); err != nil {
				t.Fatalf("ImageBitColumnWidth returned error: %v", err)
			}
			if got := b.Bytes(); !cmp.Equal(got, tt.want) {
				t.Errorf("ImageBitColumnWidth bytes = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestCovprImageBitColumnMultiBand verifies that images taller than 24 pixels
// are emitted as multiple 24-dot bands, and that the final partial band skips
// rows past the image bottom instead of reading out of bounds.
func TestCovprImageBitColumnMultiBand(t *testing.T) {
	covprResetConfig(t)
	b := new(Buf)
	// 2x25: band 1 covers rows 0-23, band 2 covers row 24 plus 23 skipped rows.
	if err := b.ImageBitColumnWidth(covprUniformGray(2, 25, 0), 2); err != nil {
		t.Fatalf("ImageBitColumnWidth returned error: %v", err)
	}
	out := b.Bytes()
	bandCmd := []byte{ESC, '*', 33, 2, 0}
	if count := bytes.Count(out, bandCmd); count != 2 {
		t.Errorf("found %d image bands, want 2 (25 rows = 24 + 1)", count)
	}
	// Line spacing is tightened once up front and reset once at the end.
	if !bytes.HasPrefix(out, []byte{ESC, '3', defaultImageLineSpacingDots}) {
		t.Errorf("output does not start with LineSpacing(%d): %v", defaultImageLineSpacingDots, out)
	}
	if !bytes.HasSuffix(out, []byte{ESC, '2'}) {
		t.Errorf("output does not end with ResetLineSpacing: %v", out)
	}
}

// TestCovprImageBitColumnWidthScaling verifies the width cap is honored in the
// emitted band header (little-endian width field).
func TestCovprImageBitColumnWidthScaling(t *testing.T) {
	covprResetConfig(t)
	b := new(Buf)
	if err := b.ImageBitColumnWidth(covprUniformGray(300, 4, 255), 100); err != nil {
		t.Fatalf("ImageBitColumnWidth returned error: %v", err)
	}
	// Width 100 = 0x64 little-endian: low byte 100, high byte 0.
	if !bytes.Contains(b.Bytes(), []byte{ESC, '*', 33, 100, 0}) {
		t.Errorf("band header does not carry scaled width 100")
	}
}

// TestCovprRasterizeMonoInvariant is a property test: for arbitrary image
// sizes and width caps, rasterization must succeed, preserve aspect-ratio
// bounds, and produce a consistent black-pixel array — a panic or dimension
// mismatch here would crash a print action.
func TestCovprRasterizeMonoInvariant(t *testing.T) {
	covprResetConfig(t)
	rapid.Check(t, func(t *rapid.T) {
		srcW := rapid.IntRange(1, 64).Draw(t, "srcW")
		srcH := rapid.IntRange(1, 64).Draw(t, "srcH")
		maxW := rapid.IntRange(-1, 600).Draw(t, "maxWidth")
		gray := rapid.Uint8().Draw(t, "gray")

		raster, err := rasterizeMono(covprUniformGray(srcW, srcH, gray), maxW)
		if err != nil {
			t.Fatalf("rasterizeMono(%dx%d, maxW=%d) returned error: %v", srcW, srcH, maxW, err)
		}
		if raster.width < 1 || raster.width > srcW {
			t.Fatalf("width %d out of bounds for srcW %d", raster.width, srcW)
		}
		if maxW > 0 && raster.width > maxW {
			t.Fatalf("width %d exceeds maxWidth %d", raster.width, maxW)
		}
		if maxW <= 0 && raster.width > DefaultImageMaxWidth {
			t.Fatalf("width %d exceeds default cap %d", raster.width, DefaultImageMaxWidth)
		}
		if raster.height < 1 {
			t.Fatalf("height %d must be at least 1", raster.height)
		}
		if len(raster.black) != raster.width*raster.height {
			t.Fatalf("len(black) %d != %dx%d", len(raster.black), raster.width, raster.height)
		}
	})
}

// TestCovprImageBitColumnNoPanicOnWideImage is a regression guard: the band
// header encodes width as two bytes, so widths above 255 must not overflow
// into a corrupt header.
func TestCovprImageBitColumnWideHeader(t *testing.T) {
	covprResetConfig(t)
	b := new(Buf)
	// 300 px wide capped at 300: width 300 = 0x012C -> bytes 0x2C, 0x01.
	if err := b.ImageBitColumnWidth(covprUniformGray(300, 2, 255), 300); err != nil {
		t.Fatalf("ImageBitColumnWidth returned error: %v", err)
	}
	if !bytes.Contains(b.Bytes(), []byte{ESC, '*', 33, 0x2C, 0x01}) {
		t.Errorf("band header missing little-endian width 300")
	}
	if strings.Count(string(b.Bytes()), string([]byte{ESC, '*', 33})) != 1 {
		t.Errorf("expected exactly one band for a 2px-tall image")
	}
}
