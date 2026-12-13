//go:build windows && amd64

package ui

import (
	"bytes"
	"fmt"
	"image/color"
	"image/png"
	"sync"

	"soide/resources"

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
	iconCacheMu sync.Mutex
	iconCache   = make(map[iconCacheKey][]byte, 32)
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

// RenderAppIconPNG returns the embedded high-resolution Soide brand icon PNG
// for the main window, taskbar, and desktop notifications.
func RenderAppIconPNG() []byte {
	return resources.IconPNG
}
