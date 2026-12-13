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
	if dumpDir := os.Getenv("SOIDE_DUMP_DIR"); dumpDir != "" {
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
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	if w != 256 || h != 256 {
		t.Fatalf("app icon size = %dx%d, want 256x256", w, h)
	}
	_, _, _, aCorner := img.At(0, 0).RGBA()
	_, _, _, aCenter := img.At(w/2, h/2).RGBA()
	if aCorner != 0 {
		t.Fatalf("app icon top-left corner alpha = %d, want 0 (transparent)", aCorner)
	}
	if aCenter == 0 {
		t.Fatal("app icon center pixel is unexpectedly transparent")
	}
}

func TestRenderDynamicTrayPNGThresholdsNoClampInversion(t *testing.T) {
	cases := []struct {
		warnIn   int
		dangerIn int
		wantWarn int
		wantDang int
	}{
		{88, 85, 88, 93},
		{88, 88, 88, 93},
		{90, 86, 90, 95},
		{88, 99, 88, 93},
		{95, 70, 70, 85},
		{50, 60, 50, 60},
		{86, 95, 86, 95},
	}
	for _, tc := range cases {
		gotW, gotD := normalizeTrayThresholds(tc.warnIn, tc.dangerIn)
		if gotW != tc.wantWarn || gotD != tc.wantDang {
			t.Fatalf("normalizeTrayThresholds(%d, %d) = (%d, %d), want (%d, %d)",
				tc.warnIn, tc.dangerIn, gotW, gotD, tc.wantWarn, tc.wantDang)
		}
		if gotD < gotW+5 {
			t.Fatalf("threshold invariant violated for (%d, %d): danger=%d < warn+5 (%d)",
				tc.warnIn, tc.dangerIn, gotD, gotW+5)
		}
	}

	// Verify warnPct=88, dangerPct=88 normalizes to (88, 93) so 80=normal, 90=warn, 95=danger are distinct.
	normal := RenderDynamicTrayPNGWithThresholds(true, 80, false, 88, 88)
	warn := RenderDynamicTrayPNGWithThresholds(true, 90, false, 88, 88)
	danger := RenderDynamicTrayPNGWithThresholds(true, 95, false, 88, 88)
	defaultDanger90 := RenderDynamicTrayPNGWithThresholds(true, 90, false, 70, 85)

	for name, raw := range map[string][]byte{
		"normal":          normal,
		"warn":            warn,
		"danger":          danger,
		"defaultDanger90": defaultDanger90,
	} {
		img, err := png.Decode(bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("%s png invalid: %v", name, err)
		}
		if img.Bounds().Dx() != 64 || img.Bounds().Dy() != 64 {
			t.Fatalf("%s size = %dx%d, want 64x64", name, img.Bounds().Dx(), img.Bounds().Dy())
		}
	}
	if bytes.Equal(normal, warn) || bytes.Equal(warn, danger) || bytes.Equal(normal, danger) {
		t.Fatal("rendered tray icons did not stay distinct across normal/warn/danger with warnPct > 85")
	}
	if bytes.Equal(warn, defaultDanger90) {
		t.Fatal("memLoadPct=90 with warnPct=88 unexpectedly matched default danger rendering at 85%")
	}
}
