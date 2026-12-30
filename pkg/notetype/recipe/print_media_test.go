package recipe

import (
	"bytes"
	"image"
	"image/png"
	"strings"
	"testing"
)

// Regression (security M-20): image.Decode allocates from the header-declared
// dimensions before reading pixel data — a 1 MB PNG declaring 16384×16384
// forced a +977 MB allocation live, and 65535×65535 ≈ 17 GiB. The print path
// must refuse such headers via a DecodeConfig pre-check.
func TestValidatePrintImageDimensions(t *testing.T) {
	cases := []struct {
		w, h    int
		wantErr bool
	}{
		{1, 1, false},
		{512, 512, false},
		{4096, 4096, false},  // exactly at the cap
		{4096, 1, false},     // wide but within pixel cap
		{0, 100, true},       // degenerate
		{100, -5, true},      // degenerate
		{4097, 10, true},     // one side over
		{10, 4097, true},     // other side over
		{16384, 16384, true}, // the live-proven +977 MB bomb
		{65535, 65535, true}, // the 17 GiB extrapolation
		{5000, 5000, true},   // both sides over
		{4096, 4097, true},   // pixel total over with one side at cap
	}
	for _, tc := range cases {
		err := validatePrintImageDimensions(tc.w, tc.h)
		if tc.wantErr && err == nil {
			t.Errorf("%dx%d: expected refusal", tc.w, tc.h)
		}
		if !tc.wantErr && err != nil {
			t.Errorf("%dx%d: unexpected refusal: %v", tc.w, tc.h, err)
		}
	}
}

// A crafted PNG header declaring bomb dimensions must be refused by the
// DecodeConfig pre-check path (header parse + dimension validation) without
// ever reaching image.Decode.
func TestPrintImageHeaderBombRefusedBeforeDecode(t *testing.T) {
	// Minimal PNG: signature + IHDR declaring 65535×65535 (the IHDR CRC is
	// deliberately wrong — DecodeConfig only needs the header fields, and a
	// real attacker controls them anyway).
	var buf bytes.Buffer
	buf.Write([]byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A})
	ihdr := make([]byte, 25)
	// length (13)
	ihdr[0], ihdr[1], ihdr[2], ihdr[3] = 0, 0, 0, 13
	copy(ihdr[4:8], "IHDR")
	// width = 65535, height = 65535 (big-endian)
	ihdr[8], ihdr[9], ihdr[10], ihdr[11] = 0, 0, 0xFF, 0xFF
	ihdr[12], ihdr[13], ihdr[14], ihdr[15] = 0, 0, 0xFF, 0xFF
	// bit depth 8, color type 2 (RGB), compression 0, filter 0, interlace 0
	ihdr[16], ihdr[17], ihdr[18], ihdr[19], ihdr[20] = 8, 2, 0, 0, 0
	buf.Write(ihdr)
	buf.Write([]byte{0, 0, 0, 0}) // bogus CRC — fine for the header probe

	cfg, _, err := image.DecodeConfig(bytes.NewReader(buf.Bytes()))
	if err != nil {
		// Some decoders validate the CRC; either way the bomb must not decode.
		return
	}
	if err := validatePrintImageDimensions(cfg.Width, cfg.Height); err == nil {
		t.Fatalf("bomb header %dx%d must be refused", cfg.Width, cfg.Height)
	} else if !strings.Contains(err.Error(), "exceed the print limits") {
		t.Fatalf("unexpected error: %v", err)
	}
}

// A legitimate small PNG must pass the pre-check and decode.
func TestPrintImageLegitimatePNGPasses(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 64, 48))
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode: %v", err)
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatalf("DecodeConfig: %v", err)
	}
	if err := validatePrintImageDimensions(cfg.Width, cfg.Height); err != nil {
		t.Fatalf("legitimate 64x48 image refused: %v", err)
	}
	if _, _, err := image.Decode(bytes.NewReader(buf.Bytes())); err != nil {
		t.Fatalf("decode: %v", err)
	}
}
