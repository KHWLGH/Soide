//go:build windows && amd64

package ui

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"os"
	"path/filepath"
	"testing"
)

func TestRenderDynamicTrayPNGAndCacheConsistency(t *testing.T) {
	// Exact percentage caching & 64x64 vector SVG rendering across all 10 digits
	for _, pct := range []int{0, 7, 18, 29, 34, 45, 56, 62, 78, 89, 99} {
		raw := RenderDynamicTrayPNG(true, pct, false)
		img, err := png.Decode(bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("pct=%d png.Decode failed: %v", pct, err)
		}
		if img.Bounds().Dx() != 64 || img.Bounds().Dy() != 64 {
			t.Fatalf("pct=%d tray icon size = %dx%d, want 64x64", pct, img.Bounds().Dx(), img.Bounds().Dy())
		}
	}

	// Cache returns identical bytes for same key
	a := RenderDynamicTrayPNG(false, 72, true)
	b := RenderDynamicTrayPNG(false, 72, true)
	if !bytes.Equal(a, b) {
		t.Fatal("cached tray icon bytes differed on repeated call")
	}

	// Custom warn/danger thresholds produce distinct icon bytes when crossing threshold
	normalBlue := RenderDynamicTrayPNGWithThresholds(true, 75, false, 80, 90)
	warnAmber := RenderDynamicTrayPNGWithThresholds(true, 75, false, 65, 85)
	if bytes.Equal(normalBlue, warnAmber) {
		t.Fatal("custom warn/danger thresholds did not affect rendered tray icon")
	}

	// Optional visual sheet dump for inspection
	if dumpDir := os.Getenv("VEILMEM_DUMP_DIR"); dumpDir != "" {
		sheet := image.NewRGBA(image.Rect(0, 0, 520, 180))
		// Top row: dark taskbar background; bottom row: light taskbar background
		draw.Draw(sheet, image.Rect(0, 0, 520, 90), &image.Uniform{color.RGBA{28, 30, 34, 255}}, image.Point{}, draw.Src)
		draw.Draw(sheet, image.Rect(0, 90, 520, 180), &image.Uniform{color.RGBA{238, 242, 246, 255}}, image.Point{}, draw.Src)

		samples := []struct {
			pct int
			bat bool
		}{
			{42, false},
			{58, true},
			{74, false},
			{89, false},
			{95, false},
			{8, false},
		}
		for i, sp := range samples {
			x := 16 + i*82
			for row, dark := range []bool{true, false} {
				y := 13 + row*90
				raw := RenderDynamicTrayPNG(dark, sp.pct, sp.bat)
				if im, err := png.Decode(bytes.NewReader(raw)); err == nil {
					draw.Draw(sheet, image.Rect(x, y, x+64, y+64), im, image.Point{}, draw.Over)
				}
			}
		}
		if f, err := os.Create(filepath.Join(dumpDir, "tray_icons.png")); err == nil {
			_ = png.Encode(f, sheet)
			_ = f.Close()
		}
	}
}

func TestRenderAppIconPNG(t *testing.T) {
	raw := RenderAppIconPNG()
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("app icon png invalid: %v", err)
	}
	if img.Bounds().Dx() != 64 || img.Bounds().Dy() != 64 {
		t.Fatalf("app icon size = %dx%d, want 64x64", img.Bounds().Dx(), img.Bounds().Dy())
	}
}
