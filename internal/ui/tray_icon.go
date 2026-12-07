//go:build windows && amd64

package ui

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"sync"

	"github.com/egoist/mygo/ui"
)

type iconCacheKey struct {
	darkBar   bool
	pct       int // exact 0..99 readout (cached lazily, ~1.5 KB per seen value)
	onBattery bool
	warnPct   int
	dangerPct int
}

var (
	iconCacheMu  sync.Mutex
	iconCache    = make(map[iconCacheKey][]byte, 32)
	appIconOnce  sync.Once
	appIconBytes []byte
)

// Smooth geometric vector paths for digits 0..9 in a 16x24 cell (clean sans-serif proportions).
var vectorDigitPaths = [10]string{
	// 0: smooth stadium oval
	`<rect x="1.5" y="1.5" width="13" height="21" rx="6.5"/>`,
	// 1: clean serifless numeral 1
	`<path d="M5 5.5 9.5 1.5V22.5M4.5 22.5h10"/>`,
	// 2: smooth top arch + diagonal + flat base
	`<path d="M2 7C2 3.5 4.6 1.5 8 1.5c3.5 0 6 2 6 5.2 0 2.5-1.5 4.4-4.2 6.8L2 22.5h12.5"/>`,
	// 3: crisp double curves
	`<path d="M2.5 5.5C3.4 2.8 5.4 1.5 8.2 1.5c3.2 0 5.5 1.8 5.5 4.6 0 2.4-1.6 4.2-4.4 4.8 3.2.5 5 2.4 5 5.3 0 3.5-2.6 6.3-6.3 6.3-2.9 0-5-1.4-6-3.7"/>`,
	// 4: sharp geometric 4
	`<path d="M11.5 22.5V1.5L1.8 15.8h12.8"/>`,
	// 5: flat top + smooth lower bowl
	`<path d="M13.2 1.5H3.5l-.8 9.2c1.2-.9 2.9-1.4 4.8-1.4 3.9 0 6.7 2.4 6.7 6.4 0 4-2.8 6.8-6.8 6.8-2.8 0-4.9-1.2-6-3.3"/>`,
	// 6: sweeping top + round lower loop
	`<path d="M12.8 3.8C11.7 2.2 10 1.5 8.2 1.5 4 1.5 1.8 5.5 1.8 12.2c0 6.5 2.4 10.3 6.5 10.3 3.7 0 6.2-2.6 6.2-6.3 0-3.6-2.4-6-5.9-6-2.8 0-5 1.5-6.2 3.8"/>`,
	// 7: clean angled 7
	`<path d="M1.8 1.5h12.6L6.2 22.5"/>`,
	// 8: balanced twin loops
	`<circle cx="8" cy="6.6" r="5.1"/><circle cx="8" cy="16.8" r="5.7"/>`,
	// 9: round upper loop + sweeping tail
	`<path d="M3.2 20.2c1.1 1.6 2.8 2.3 4.6 2.3 4.2 0 6.4-4 6.4-10.7 0-6.5-2.4-10.3-6.5-10.3-3.7 0-6.2 2.6-6.2 6.3 0 3.6 2.4 6 5.9 6 2.8 0 5-1.5 6.2-3.8"/>`,
}

// RenderDynamicTrayPNG generates a studio-grade 64x64 anti-aliased vector SVG tray icon
// using the default warning (70%) and danger (85%) color thresholds.
func RenderDynamicTrayPNG(darkBar bool, memLoadPct int, onBattery bool) []byte {
	return RenderDynamicTrayPNGWithThresholds(darkBar, memLoadPct, onBattery, 70, 85)
}

func normalizeTrayThresholds(warnPct, dangerPct int) (int, int) {
	if warnPct < 50 || warnPct > 90 {
		warnPct = 70
	}
	if dangerPct < 60 || dangerPct > 98 {
		dangerPct = min(98, max(85, warnPct+5))
	}
	if dangerPct < warnPct+5 {
		dangerPct = min(98, max(85, warnPct+5))
	}
	if warnPct > dangerPct-5 {
		warnPct = max(50, dangerPct-5)
	}
	return warnPct, dangerPct
}

// RenderDynamicTrayPNGWithThresholds renders the 64x64 vector tray icon using custom warn/danger thresholds.
func RenderDynamicTrayPNGWithThresholds(darkBar bool, memLoadPct int, onBattery bool, warnPct int, dangerPct int) []byte {
	if memLoadPct < 0 {
		memLoadPct = 0
	} else if memLoadPct > 99 {
		memLoadPct = 99
	}
	warnPct, dangerPct = normalizeTrayThresholds(warnPct, dangerPct)
	key := iconCacheKey{darkBar: darkBar, pct: memLoadPct, onBattery: onBattery, warnPct: warnPct, dangerPct: dangerPct}

	iconCacheMu.Lock()
	if cached, ok := iconCache[key]; ok {
		iconCacheMu.Unlock()
		return cached
	}
	iconCacheMu.Unlock()

	// Taskbar-harmonized palette
	bgHex := "#181C24"
	borderHex := "#334155"
	trackHex := "#2B3445"
	numHex := "#F8FAFC"
	if !darkBar {
		bgHex = "#F8FAFC"
		borderHex = "#CBD5E1"
		trackHex = "#E2E8F0"
		numHex = "#0F172A"
	}

	accentHex := "#3B82F6" // Cobalt normal
	if memLoadPct >= dangerPct {
		accentHex = "#EF4444" // Coral high pressure
	} else if memLoadPct >= warnPct {
		accentHex = "#F59E0B" // Amber warm
	} else if onBattery {
		accentHex = "#10B981" // Emerald battery saver
	}

	// Build smooth vector digits centered cleanly in upper chamber
	var digitsSVG string
	if memLoadPct >= 10 {
		d1 := vectorDigitPaths[memLoadPct/10]
		d2 := vectorDigitPaths[memLoadPct%10]
		digitsSVG = fmt.Sprintf(
			`<g fill="none" stroke="%s" stroke-width="3.6" stroke-linecap="round" stroke-linejoin="round">`+
				`<g transform="translate(10 10.5) scale(1.22)">%s</g>`+
				`<g transform="translate(34.5 10.5) scale(1.22)">%s</g>`+
				`</g>`,
			numHex, d1, d2,
		)
	} else {
		d := vectorDigitPaths[memLoadPct]
		digitsSVG = fmt.Sprintf(
			`<g fill="none" stroke="%s" stroke-width="3.6" stroke-linecap="round" stroke-linejoin="round">`+
				`<g transform="translate(22 10.5) scale(1.22)">%s</g>`+
				`</g>`,
			numHex, d,
		)
	}

	// Bottom sleek pressure bar (x=9..55, width=46, height=6, rx=3)
	barW := float64(memLoadPct) / 100.0 * 46.0
	if memLoadPct > 0 && barW < 6.0 {
		barW = 6.0
	}

	svgSrc := fmt.Sprintf(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 64">`+
			`<rect x="2" y="2" width="60" height="60" rx="14" fill="%s" stroke="%s" stroke-width="2.2"/>`+
			`%s`+
			`<rect x="9" y="49" width="46" height="6" rx="3" fill="%s"/>`+
			`<rect x="9" y="49" width="%.1f" height="6" rx="3" fill="%s"/>`+
			`</svg>`,
		bgHex, borderHex, digitsSVG, trackHex, barW, accentHex,
	)

	parsed := ui.MustParseSVG([]byte(svgSrc))
	img := parsed.Image(64, 64, color.NRGBA{R: 255, G: 255, B: 255, A: 255})

	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	out := buf.Bytes()

	iconCacheMu.Lock()
	iconCache[key] = out
	iconCacheMu.Unlock()
	return out
}

// RenderAppIconPNG returns a cached 64x64 anti-aliased brand icon PNG for the main window & taskbar.
func RenderAppIconPNG() []byte {
	appIconOnce.Do(func() {
		const sz = 64
		img := image.NewNRGBA(image.Rect(0, 0, sz, sz))

		topCol := color.NRGBA{R: 30, G: 64, B: 175, A: 255}
		botCol := color.NRGBA{R: 14, G: 165, B: 233, A: 255}
		borderCol := color.NRGBA{R: 186, G: 230, B: 253, A: 215}
		glyphCol := color.NRGBA{R: 248, G: 250, B: 252, A: 255}

		for y := 0; y < sz; y++ {
			for x := 0; x < sz; x++ {
				fx, fy := float64(x)+0.5, float64(y)+0.5
				dOuter := sdfRoundedBox(fx-32.0, fy-32.0, 28.0, 28.0, 14.0)
				if dOuter >= 1.0 {
					continue
				}
				outerAlpha := clamp01(0.5 - dOuter)
				dInner := sdfRoundedBox(fx-32.0, fy-32.0, 25.5, 25.5, 11.5)
				borderMix := clamp01(dInner + 0.5)

				gradT := clamp01((fy - 4.0) / 56.0)
				bg := lerpColor(topCol, botCol, gradT)
				base := lerpColor(bg, borderCol, borderMix*0.55)

				// Crisp anti-aliased stylized "V" emblem
				dLeft := sdfSegment(fx, fy, 19.0, 20.0, 32.0, 45.0) - 3.6
				dRight := sdfSegment(fx, fy, 45.0, 20.0, 32.0, 45.0) - 3.6
				dGlyph := math.Min(dLeft, dRight)
				if dGlyph < 0.8 {
					cov := clamp01(0.5 - dGlyph)
					base = blendOver(base, glyphCol, cov)
				}

				base.A = uint8(float64(base.A) * outerAlpha)
				img.SetNRGBA(x, y, base)
			}
		}

		var buf bytes.Buffer
		_ = png.Encode(&buf, img)
		appIconBytes = buf.Bytes()
	})
	return appIconBytes
}

func sdfSegment(px, py, ax, ay, bx, by float64) float64 {
	pax, pay := px-ax, py-ay
	bax, bay := bx-ax, by-ay
	den := bax*bax + bay*bay
	h := 0.0
	if den > 0 {
		h = clamp01((pax*bax + pay*bay) / den)
	}
	return math.Hypot(pax-bax*h, pay-bay*h)
}

func sdfRoundedBox(px, py, bx, by, r float64) float64 {
	qx := math.Abs(px) - bx + r
	qy := math.Abs(py) - by + r
	outDist := math.Hypot(math.Max(qx, 0), math.Max(qy, 0))
	inDist := math.Min(math.Max(qx, qy), 0)
	return outDist + inDist - r
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func lerpColor(a, b color.NRGBA, t float64) color.NRGBA {
	return color.NRGBA{
		R: uint8(float64(a.R)*(1-t) + float64(b.R)*t),
		G: uint8(float64(a.G)*(1-t) + float64(b.G)*t),
		B: uint8(float64(a.B)*(1-t) + float64(b.B)*t),
		A: uint8(float64(a.A)*(1-t) + float64(b.A)*t),
	}
}

func blendOver(dst, src color.NRGBA, cov float64) color.NRGBA {
	sa := (float64(src.A) / 255.0) * cov
	inv := 1.0 - sa
	return color.NRGBA{
		R: uint8(float64(src.R)*sa + float64(dst.R)*inv),
		G: uint8(float64(src.G)*sa + float64(dst.G)*inv),
		B: uint8(float64(src.B)*sa + float64(dst.B)*inv),
		A: uint8(math.Min(255, float64(dst.A)+255.0*sa*inv)),
	}
}
