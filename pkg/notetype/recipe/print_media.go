package recipe

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"

	dbwrap "github.com/i5heu/MentisEterna/internal/db"
	"github.com/i5heu/MentisEterna/internal/media"
	"github.com/i5heu/MentisEterna/pkg/printer"
	_ "golang.org/x/image/bmp"
	_ "golang.org/x/image/tiff"
	_ "golang.org/x/image/webp"
)

// Image dimension caps for the print path. image.Decode allocates from the
// dimensions declared in the file header BEFORE reading pixel data, so a tiny
// crafted PNG declaring 65535×65535 forced a ~17 GiB allocation (live-proven
// at +977 MB from a 1 MB upload). DecodeConfig reads only the header; anything
// beyond these caps is refused before the full decode. The receipt rasterizer
// downsamples to ≤512 px wide anyway, so these caps are far above any
// legitimate print image.
const (
	maxPrintImageDimension = 4096
	maxPrintImagePixels    = 4096 * 4096
)

// validatePrintImageDimensions refuses declared dimensions beyond the print
// caps. image.Decode allocates from the header-declared dimensions before
// reading pixel data, so this check must run on DecodeConfig output first.
func validatePrintImageDimensions(width, height int) error {
	if width <= 0 || height <= 0 ||
		width > maxPrintImageDimension || height > maxPrintImageDimension ||
		width*height > maxPrintImagePixels {
		return fmt.Errorf("image dimensions %dx%d exceed the print limits (%d px per side, %d px total)",
			width, height, maxPrintImageDimension, maxPrintImagePixels)
	}
	return nil
}

func LoadNoteImage(ctx context.Context, sqlDB *sql.DB, fileID int64) (image.Image, error) {
	cfg, err := media.LoadConfigFromEnv()
	if err != nil {
		return nil, fmt.Errorf("recipe: media config unavailable for image printing: %w", err)
	}
	service := media.NewService(&dbwrap.DB{DB: sqlDB}, cfg)

	var plaintext bytes.Buffer
	if _, err := service.ReadFile(ctx, fileID, &plaintext); err != nil {
		return nil, fmt.Errorf("recipe: read image file %d: %w", fileID, err)
	}

	// Header-only pre-check: refuse dimension bombs before image.Decode
	// allocates from the declared (attacker-controlled) dimensions.
	cfgImg, _, err := image.DecodeConfig(bytes.NewReader(plaintext.Bytes()))
	if err != nil {
		return nil, fmt.Errorf("recipe: decode image header file %d: %w", fileID, err)
	}
	if err := validatePrintImageDimensions(cfgImg.Width, cfgImg.Height); err != nil {
		return nil, fmt.Errorf("recipe: image file %d: %w", fileID, err)
	}

	img, _, err := image.Decode(bytes.NewReader(plaintext.Bytes()))
	if err != nil {
		return nil, fmt.Errorf("recipe: decode image file %d: %w", fileID, err)
	}
	return img, nil
}

func PrintNoteImage(ctx context.Context, b *printer.Buf, sqlDB *sql.DB, fileID int64) error {
	img, err := LoadNoteImage(ctx, sqlDB, fileID)
	if err != nil {
		return err
	}
	return b.ImageBitColumn(img)
}
