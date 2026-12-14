//go:build windows && amd64

package ui

import (
	"bytes"
	"image/color"
	"image/png"
	"sync"

	"soide/resources"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

func strokedSVG(shapes string) *ui.SVG {
	return ui.MustParseSVG([]byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.85" stroke-linecap="round" stroke-linejoin="round">` +
			shapes +
			`</svg>`,
	))
}

// Cohesive 24x24 Lucide-style vector icon set (zero emoji anywhere in the UI or menus).
var (
	icoBrand = ui.MustParseSVG([]byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.1" stroke-linecap="round" stroke-linejoin="round">` +
			`<rect x="3" y="3" width="18" height="18" rx="5"/>` +
			`<path d="M6.5 14.5 9.2 9.5c.7-1.3 2.5-1.3 3.3 0l2 3.3c.6 1 1.7 1.6 2.9 1.6h.6"/>` +
			`</svg>`,
	))

	// Navigation icons
	icoGauge   = strokedSVG(`<path d="m12 14 4-4"/><path d="M3.34 19a10 10 0 1 1 17.32 0"/>`)
	icoLayers  = strokedSVG(`<path d="m12.83 2.18a2 2 0 0 0-1.66 0L2.6 6.08a1 1 0 0 0 0 1.83l8.58 3.91a2 2 0 0 0 1.66 0l8.58-3.9a1 1 0 0 0 0-1.83Z"/><path d="m2 12 8.58 3.91a2 2 0 0 0 1.66 0L22 12"/><path d="m2 17 8.58 3.91a2 2 0 0 0 1.66 0L22 17"/>`)
	icoSliders = strokedSVG(`<line x1="21" x2="14" y1="4" y2="4"/><line x1="10" x2="3" y1="4" y2="4"/><line x1="21" x2="12" y1="12" y2="12"/><line x1="8" x2="3" y1="12" y2="12"/><line x1="21" x2="16" y1="20" y2="20"/><line x1="12" x2="3" y1="20" y2="20"/><line x1="14" x2="14" y1="2" y2="6"/><line x1="8" x2="8" y1="10" y2="14"/><line x1="16" x2="16" y1="18" y2="22"/>`)

	// Action & telemetry icons
	icoZap        = strokedSVG(`<path d="M4 14a1 1 0 0 1-.78-1.63l9.9-10.2a.5.5 0 0 1 .86.46l-1.92 6.02A1 1 0 0 0 13 10h7a1 1 0 0 1 .78 1.63l-9.9 10.2a.5.5 0 0 1-.86-.46l1.92-6.02A1 1 0 0 0 11 14z"/>`)
	icoPlug       = strokedSVG(`<path d="M12 22v-5"/><path d="M9 8V2"/><path d="M15 8V2"/><path d="M18 8v5a4 4 0 0 1-4 4h-4a4 4 0 0 1-4-4V8Z"/>`)
	icoBattery    = strokedSVG(`<rect width="16" height="10" x="2" y="7" rx="2" ry="2"/><line x1="22" x2="22" y1="11" y2="13"/><line x1="6" x2="6" y1="11" y2="13"/><line x1="10" x2="10" y1="11" y2="13"/>`)
	icoPause      = strokedSVG(`<rect x="6" y="4" width="4" height="16" rx="1"/><rect x="14" y="4" width="4" height="16" rx="1"/>`)
	icoPlay       = strokedSVG(`<polygon points="6 3 20 12 6 21 6 3"/>`)
	icoShield     = strokedSVG(`<path d="M20 13c0 5-3.5 7.5-7.66 8.95a1 1 0 0 1-.67-.01C7.5 20.5 4 18 4 13V6a1 1 0 0 1 1-1c2 0 4.5-1.2 6.24-2.72a1.17 1.17 0 0 1 1.52 0C14.51 3.81 17 5 19 5a1 1 0 0 1 1 1z"/>`)
	icoShieldChk  = strokedSVG(`<path d="M20 13c0 5-3.5 7.5-7.66 8.95a1 1 0 0 1-.67-.01C7.5 20.5 4 18 4 13V6a1 1 0 0 1 1-1c2 0 4.5-1.2 6.24-2.72a1.17 1.17 0 0 1 1.52 0C14.51 3.81 17 5 19 5a1 1 0 0 1 1 1z"/><path d="m9 12 2 2 4-4"/>`)
	icoGamepad    = strokedSVG(`<line x1="6" x2="10" y1="12" y2="12"/><line x1="8" x2="8" y1="10" y2="14"/><line x1="15" x2="15.01" y1="13" y2="13"/><line x1="18" x2="18.01" y1="11" y2="11"/><rect width="20" height="12" x="2" y="6" rx="2"/>`)
	icoVolume     = strokedSVG(`<polygon points="11 5 6 9 2 9 2 15 6 15 11 19 11 5"/><path d="M15.54 8.46a5 5 0 0 1 0 7.07"/><path d="M19.07 4.93a10 10 0 0 1 0 14.14"/>`)
	icoLeaf       = strokedSVG(`<path d="M11 20A7 7 0 0 1 9.8 6.1C15.5 5 17 4.48 19 2c1 2 2 4.18 2 8 0 5.5-4.78 10-10 10Z"/><path d="M2 21c0-3 1.85-5.36 5.08-6C9.5 14.52 12 13 13 12"/>`)
	icoLock       = strokedSVG(`<rect width="18" height="11" x="3" y="11" rx="2" ry="2"/><path d="M7 11V7a5 5 0 0 1 10 0v4"/>`)
	icoUnlock     = strokedSVG(`<rect width="18" height="11" x="3" y="11" rx="2" ry="2"/><path d="M7 11V7a5 5 0 0 1 8.9-3"/>`)
	icoClock      = strokedSVG(`<circle cx="12" cy="12" r="10"/><polyline points="12 6 12 12 16 14"/>`)
	icoTerminal   = strokedSVG(`<polyline points="4 17 10 11 4 5"/><line x1="12" x2="20" y1="19" y2="19"/>`)
	icoRefresh    = strokedSVG(`<path d="M3 12a9 9 0 0 1 9-9 9.75 9.75 0 0 1 6.74 2.74L21 8"/><path d="M21 3v5h-5"/><path d="M21 12a9 9 0 0 1-9 9 9.75 9.75 0 0 1-6.74-2.74L3 16"/><path d="M8 16H3v5"/>`)
	icoScissors   = strokedSVG(`<circle cx="6" cy="6" r="3"/><path d="M8.12 8.12 12 12"/><path d="M20 4 8.12 15.88"/><circle cx="6" cy="18" r="3"/><path d="M14.8 14.8 20 20"/>`)
	icoFolder     = strokedSVG(`<path d="M20 20a2 2 0 0 0 2-2V8a2 2 0 0 0-2-2h-7.9a2 2 0 0 1-1.69-.9L9.6 3.9A2 2 0 0 0 7.93 3H4a2 2 0 0 0-2 2v13a2 2 0 0 0 2 2Z"/>`)
	icoAlert      = strokedSVG(`<path d="m21.73 18-8-14a2 2 0 0 0-3.48 0l-8 14A2 2 0 0 0 4 21h16a2 2 0 0 0 1.73-3Z"/><path d="M12 9v4"/><path d="M12 17h.01"/>`)
	icoRotateCcw  = strokedSVG(`<path d="M3 12a9 9 0 1 0 9-9 9.75 9.75 0 0 0-6.74 2.74L3 8"/><path d="M3 3v5h5"/>`)
	icoPower      = strokedSVG(`<path d="M12 2v10"/><path d="M18.4 6.6a9 9 0 1 1-12.77.04"/>`)
	icoWindow     = strokedSVG(`<rect width="18" height="18" x="3" y="3" rx="2"/><path d="M3 9h18"/>`)
	icoCheck      = strokedSVG(`<path d="M20 6 9 17l-5-5"/>`)
	icoCpu        = strokedSVG(`<rect width="16" height="16" x="4" y="4" rx="2"/><rect width="6" height="6" x="9" y="9" rx="1"/><path d="M15 2v2"/><path d="M15 20v2"/><path d="M2 15h2"/><path d="M2 9h2"/><path d="M20 15h2"/><path d="M20 9h2"/><path d="M9 2v2"/><path d="M9 20v2"/>`)
	icoRocket         = strokedSVG(`<path d="M4.5 16.5c-1.5 1.26-2 5-2 5s3.74-.5 5-2c.71-.84.7-2.13-.09-2.91a2.18 2.18 0 0 0-2.91-.09z"/><path d="m12 15-3-3a22 22 0 0 1 2-3.95A12.88 12.88 0 0 1 22 2c0 2.72-.78 7.5-6 11a22.35 22.35 0 0 1-4 2z"/><path d="M9 12H4s.55-3.03 2-4c1.62-1.08 5 0 5 0"/><path d="M12 15v5s3.03-.55 4-2c1.08-1.62 0-5 0-5"/>`)
	icoMemory         = strokedSVG(`<rect x="2" y="6" width="20" height="12" rx="2"/><path d="M6 10v4"/><path d="M10 10v4"/><path d="M14 10v4"/><path d="M18 10v4"/>`)
	icoBan            = strokedSVG(`<circle cx="12" cy="12" r="10"/><path d="m4.9 4.9 14.2 14.2"/>`)
	icoFileText       = strokedSVG(`<path d="M15 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V7Z"/><path d="M14 2v4a2 2 0 0 0 2 2h4"/><path d="M10 9H8"/><path d="M16 13H8"/><path d="M16 17H8"/>`)
	icoPlus           = strokedSVG(`<path d="M5 12h14"/><path d="M12 5v14"/>`)
	icoTrash          = strokedSVG(`<path d="M3 6h18"/><path d="M19 6v14c0 1-1 2-2 2H7c-1 0-2-1-2-2V6"/><path d="M8 6V4c0-1 1-2 2-2h4c1 0 2 1 2 2v2"/>`)
	icoEdit           = strokedSVG(`<path d="M12 20h9"/><path d="M16.5 3.5a2.12 2.12 0 0 1 3 3L7 19l-4 1 1-4Z"/>`)
	icoCopy           = strokedSVG(`<rect width="14" height="14" x="8" y="8" rx="2" ry="2"/><path d="M4 16c-1.1 0-2-.9-2-2V4c0-1.1.9-2 2-2h10c1.1 0 2 .9 2 2"/>`)
	icoDownload       = strokedSVG(`<path d="M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4"/><polyline points="7 10 12 15 17 10"/><line x1="12" x2="12" y1="15" y2="3"/>`)
	icoArrowLeftRight = strokedSVG(`<path d="M8 3 4 7l4 4"/><path d="M4 7h16"/><path d="m16 21 4-4-4-4"/><path d="M20 17H4"/>`)
	icoBell           = strokedSVG(`<path d="M6 8a6 6 0 0 1 12 0c0 7 3 9 3 9H3s3-2 3-9"/><path d="M10.3 21a1.94 1.94 0 0 0 3.4 0"/>`)
	icoSparkles       = strokedSVG(`<path d="m12 3-1.9 5.8a2 2 0 0 1-1.3 1.3L3 12l5.8 1.9a2 2 0 0 1 1.3 1.3L12 21l1.9-5.8a2 2 0 0 1 1.3-1.3L21 12l-5.8-1.9a2 2 0 0 1-1.3-1.3Z"/>`)
	icoInfo           = strokedSVG(`<circle cx="12" cy="12" r="10"/><path d="M12 16v-4"/><path d="M12 8h.01"/>`)
	icoStar           = strokedSVG(`<polygon points="12 2 15.09 8.26 22 9.27 17 14.14 18.18 21.02 12 17.77 5.82 21.02 7 14.14 2 9.27 8.91 8.26 12 2"/>`)
	icoExternalLink   = strokedSVG(`<path d="M15 3h6v6"/><path d="M10 14 21 3"/><path d="M18 13v6a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V8a2 2 0 0 1 2-2h6"/>`)
)

var (
	menuIconCacheMu    sync.Mutex
	menuIconCache      = make(map[*ui.SVG]*mygo.MenuIcon, 24)
	getBrandIconBitmap = sync.OnceValue(func() *ui.Bitmap {
		bmp, _ := ui.DecodeBitmap(resources.IconPNG)
		return bmp
	})
)

// renderBrandIcon draws the embedded full-color Soide app icon, falling back to the monochrome SVG mark.
func renderBrandIcon(c *ui.Context, size, radius float32) {
	if bmp := getBrandIconBitmap(); bmp != nil {
		ui.Image(c, bmp).Size(size, size).Radius(radius).Shrink(0)
		return
	}
	t := c.Theme()
	ui.Icon(c, icoBrand).Size(size, size).TextColor(t.Accent).Shrink(0)
}

// menuIconFor rasterizes any vector SVG once into a monochrome template MenuIcon
// that automatically adapts to Windows 11 Light/Dark native menus.
func menuIconFor(s *ui.SVG) *mygo.MenuIcon {
	if s == nil {
		return nil
	}
	menuIconCacheMu.Lock()
	if cached, ok := menuIconCache[s]; ok {
		menuIconCacheMu.Unlock()
		return cached
	}
	menuIconCacheMu.Unlock()

	img := s.Image(32, 32, color.NRGBA{R: 0, G: 0, B: 0, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil
	}
	mi, err := mygo.NewMenuIcon(buf.Bytes(), true)
	if err != nil {
		return nil
	}

	menuIconCacheMu.Lock()
	menuIconCache[s] = mi
	menuIconCacheMu.Unlock()
	return mi
}

// cardBg returns an elevated card surface tint that feels crisp on both Light and Dark Mica.
func cardBg(t *ui.Theme) ui.Color {
	if t.Dark {
		return t.Surface.Alpha(0.76)
	}
	return t.Surface.Alpha(0.88)
}

func subtleSurfaceBg(t *ui.Theme) ui.Color {
	if t.Dark {
		return t.Surface.Alpha(0.45)
	}
	return t.Surface.Alpha(0.62)
}

// iconLabelButton renders a crisp native Fluent secondary button with a leading vector SVG icon.
func iconLabelButton(c *ui.Context, icon *ui.SVG, label string, disabled bool) ui.Element {
	t := c.Theme()
	btn := ui.ButtonBase(c).
		Disabled(disabled).
		Padding(6, 11).
		Radius(7).
		Border(1, t.Border).
		Background(t.Surface).
		AlignItems(ui.Center).
		Gap(6)
	if label == "" {
		btn.Justify(ui.Center).Gap(0)
	}
	if !disabled {
		if btn.Pressed() {
			btn.Background(t.SurfacePressed)
		} else if btn.Hovered() {
			btn.Background(t.SurfaceHover)
		}
	}
	fg := t.Text
	if disabled {
		fg = t.TextMuted
	}
	btn.Children(func() {
		if icon != nil {
			ui.Icon(c, icon).Size(14, 14).TextColor(fg)
		}
		if label != "" {
			ui.Text(c, label).FontSize(12.5).TextColor(fg).SingleLine()
		}
	})
	return btn
}

// primaryIconButton renders a high-emphasis Accent button with a leading vector SVG icon.
func primaryIconButton(c *ui.Context, icon *ui.SVG, label string, disabled bool) ui.Element {
	t := c.Theme()
	btn := ui.ButtonBase(c).
		Disabled(disabled).
		Padding(8, 14).
		Radius(8).
		Background(t.Accent).
		AlignItems(ui.Center).
		Justify(ui.Center).
		Gap(7)
	if !disabled {
		if btn.Pressed() {
			btn.Background(t.AccentPressed)
		} else if btn.Hovered() {
			btn.Background(t.AccentHover)
		}
	}
	btn.Children(func() {
		if icon != nil {
			ui.Icon(c, icon).Size(15, 15).TextColor(t.AccentText)
		}
		ui.Text(c, label).FontSize(13).Bold().TextColor(t.AccentText).SingleLine()
	})
	return btn
}

// statusPill renders a subtle tinted semantic chip with a leading vector icon.
func statusPill(c *ui.Context, icon *ui.SVG, text string, tone ui.Color) {
	ui.Row(c).
		Shrink(0).
		Padding(3, 8).
		Radius(999).
		Background(tone.Alpha(0.14)).
		Border(1, tone.Alpha(0.28)).
		AlignItems(ui.Center).
		Gap(5).
		Children(func() {
			if icon != nil {
				ui.Icon(c, icon).Size(12, 12).TextColor(tone)
			}
			ui.Text(c, text).FontSize(11.5).FontWeight(500).TextColor(tone).SingleLine()
		})
}
