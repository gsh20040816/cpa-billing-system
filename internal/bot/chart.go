package bot

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"strings"

	"github.com/gsh20040816/cpa-billing-system/internal/service"
)

// Swiss Technical Ledger chart palette.
var (
	chartPaper  = color.RGBA{0xF7, 0xF6, 0xF2, 0xFF}
	chartSheet  = color.RGBA{0xFF, 0xFF, 0xFF, 0xFF}
	chartGrid   = color.RGBA{0xE6, 0xE2, 0xD8, 0xFF}
	chartBorder = color.RGBA{0xC8, 0xC2, 0xB6, 0xFF}
	chartInk    = color.RGBA{0x18, 0x1A, 0x18, 0xFF}
	chartMuted  = color.RGBA{0x6E, 0x6E, 0x68, 0xFF}
	seriesCols  = []color.RGBA{
		{0x14, 0x53, 0x48, 0xFF}, // Pine teal
		{0xB8, 0x5D, 0x19, 0xFF}, // Warm ochre
		{0x27, 0x5D, 0x8A, 0xFF}, // Slate blue
		{0x9B, 0x2C, 0x2C, 0xFF}, // Brick crimson
		{0x6B, 0x4C, 0x9A, 0xFF}, // Muted plum
		{0x4A, 0x77, 0x3C, 0xFF}, // Olive green
		{0x52, 0x52, 0x4E, 0xFF}, // Graphite
	}
)

// RenderHourlyUsagePNG renders a clean high-DPI line chart of hourly token usage into PNG bytes.
func RenderHourlyUsagePNG(title string, labels []string, series []service.HourlySeries) ([]byte, error) {
	const (
		width  = 960
		height = 500
		padL   = 82
		padR   = 28
		padT   = 58
		padB   = 96
	)

	img := image.NewRGBA(image.Rect(0, 0, width, height))
	fillRect(img, 0, 0, width, height, chartPaper)

	plotX0, plotY0 := padL, padT
	plotX1, plotY1 := width-padR, height-padB
	fillRect(img, plotX0, plotY0, plotX1, plotY1, chartSheet)
	drawRectBorder(img, plotX0, plotY0, plotX1, plotY1, chartBorder)

	drawText(img, plotX0, 20, 2, title, chartInk)

	if len(labels) == 0 || len(series) == 0 {
		drawText(img, plotX0+220, (plotY0+plotY1)/2-10, 2, "NO USAGE DATA IN WINDOW", chartMuted)
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			return nil, err
		}
		return buf.Bytes(), nil
	}

	var maxVal int64
	for _, s := range series {
		for _, lbl := range labels {
			if v := s.Values[lbl]; v > maxVal {
				maxVal = v
			}
		}
	}
	if maxVal <= 0 {
		maxVal = 100
	}
	// Round up maxVal to a clean step.
	maxVal = niceAxisMax(maxVal)

	// Horizontal grid lines (5 ticks).
	const yTicks = 4
	for i := 0; i <= yTicks; i++ {
		val := maxVal * int64(yTicks-i) / yTicks
		y := plotY0 + (plotY1-plotY0)*i/yTicks
		if i > 0 && i < yTicks {
			drawHLine(img, plotX0+1, plotX1-1, y, chartGrid)
		}
		lbl := formatCompactInt(val)
		tw := textWidth(lbl, 1)
		drawText(img, plotX0-tw-8, y-3, 1, lbl, chartMuted)
	}

	// Vertical ticks (up to 7 labels).
	n := len(labels)
	step := 1
	if n > 8 {
		step = int(math.Ceil(float64(n-1) / 6.0))
	}
	xAt := func(i int) int {
		if n <= 1 {
			return (plotX0 + plotX1) / 2
		}
		return plotX0 + (plotX1-plotX0)*i/(n-1)
	}
	yAt := func(v int64) int {
		ratio := float64(v) / float64(maxVal)
		if ratio < 0 {
			ratio = 0
		}
		if ratio > 1 {
			ratio = 1
		}
		return plotY1 - int(math.Round(ratio*float64(plotY1-plotY0)))
	}

	for i := 0; i < n; i += step {
		x := xAt(i)
		if i > 0 && i < n-1 {
			drawVLine(img, x, plotY0+1, plotY1-1, chartGrid)
		}
		lbl := labels[i]
		tw := textWidth(lbl, 1)
		lx := x - tw/2
		if lx < plotX0 {
			lx = plotX0
		}
		if lx+tw > plotX1 {
			lx = plotX1 - tw
		}
		drawText(img, lx, plotY1+10, 1, lbl, chartMuted)
	}

	// Draw series lines (reverse order so top-1 renders cleanly on top).
	shown := series
	if len(shown) > len(seriesCols) {
		shown = shown[:len(seriesCols)]
	}
	for idx := len(shown) - 1; idx >= 0; idx-- {
		sr := shown[idx]
		col := seriesCols[idx%len(seriesCols)]
		prevX, prevY := 0, 0
		for i, lbl := range labels {
			x := xAt(i)
			y := yAt(sr.Values[lbl])
			if i > 0 {
				drawThickLine(img, prevX, prevY, x, y, col)
			}
			fillRect(img, x-2, y-2, x+3, y+3, col)
			prevX, prevY = x, y
		}
	}

	// Legend along the bottom margin (2 rows if needed).
	lx := plotX0
	ly := plotY1 + 36
	for idx, sr := range shown {
		col := seriesCols[idx%len(seriesCols)]
		item := fmt.Sprintf("%s (%s)", asciiLabel(sr.Name), formatCompactInt(sr.Total))
		needed := 16 + textWidth(item, 1) + 18
		if lx+needed > plotX1 {
			lx = plotX0
			ly += 16
		}
		fillRect(img, lx, ly+1, lx+10, ly+7, col)
		drawText(img, lx+14, ly, 1, item, chartInk)
		lx += needed
	}

	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func niceAxisMax(v int64) int64 {
	if v <= 10 {
		return 10
	}
	pow := int64(1)
	for v/pow >= 100 {
		pow *= 10
	}
	rem := v % pow
	if rem == 0 {
		return v
	}
	return v - rem + pow
}

func formatCompactInt(v int64) string {
	switch {
	case v >= 1_000_000_000:
		return fmt.Sprintf("%.1fB", float64(v)/1e9)
	case v >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(v)/1e6)
	case v >= 1_000:
		return fmt.Sprintf("%.1fK", float64(v)/1e3)
	default:
		return fmt.Sprintf("%d", v)
	}
}

// asciiLabel keeps ASCII printable glyphs for the bitmap legend, falling back cleanly for non-ASCII names.
func asciiLabel(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= 32 && r <= 126 {
			b.WriteRune(r)
		} else if r > 126 {
			b.WriteByte('?')
		}
	}
	out := strings.TrimSpace(b.String())
	if len(out) > 22 {
		out = out[:22]
	}
	if out == "" {
		return "user"
	}
	return out
}

func fillRect(img *image.RGBA, x0, y0, x1, y1 int, c color.RGBA) {
	b := img.Bounds()
	if x0 < b.Min.X {
		x0 = b.Min.X
	}
	if y0 < b.Min.Y {
		y0 = b.Min.Y
	}
	if x1 > b.Max.X {
		x1 = b.Max.X
	}
	if y1 > b.Max.Y {
		y1 = b.Max.Y
	}
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			img.SetRGBA(x, y, c)
		}
	}
}

func drawHLine(img *image.RGBA, x0, x1, y int, c color.RGBA) {
	fillRect(img, x0, y, x1+1, y+1, c)
}

func drawVLine(img *image.RGBA, x, y0, y1 int, c color.RGBA) {
	fillRect(img, x, y0, x+1, y1+1, c)
}

func drawRectBorder(img *image.RGBA, x0, y0, x1, y1 int, c color.RGBA) {
	drawHLine(img, x0, x1, y0, c)
	drawHLine(img, x0, x1, y1, c)
	drawVLine(img, x0, y0, y1, c)
	drawVLine(img, x1, y0, y1, c)
}

func drawThickLine(img *image.RGBA, x0, y0, x1, y1 int, c color.RGBA) {
	dx := int(math.Abs(float64(x1 - x0)))
	dy := -int(math.Abs(float64(y1 - y0)))
	sx := -1
	if x0 < x1 {
		sx = 1
	}
	sy := -1
	if y0 < y1 {
		sy = 1
	}
	err := dx + dy
	for {
		fillRect(img, x0, y0, x0+2, y0+2, c)
		if x0 == x1 && y0 == y1 {
			break
		}
		e2 := 2 * err
		if e2 >= dy {
			err += dy
			x0 += sx
		}
		if e2 <= dx {
			err += dx
			y0 += sy
		}
	}
}

func textWidth(s string, scale int) int {
	if s == "" {
		return 0
	}
	return (len([]rune(s))*6 - 1) * scale
}

func drawText(img *image.RGBA, x, y, scale int, s string, c color.RGBA) {
	cx := x
	for _, r := range strings.ToUpper(s) {
		g, ok := font5x7[r]
		if !ok {
			g = font5x7['?']
		}
		for row := 0; row < 7; row++ {
			bits := g[row]
			for col := 0; col < 5; col++ {
				if (bits>>(4-col))&1 == 1 {
					fillRect(img, cx+col*scale, y+row*scale, cx+(col+1)*scale, y+(row+1)*scale, c)
				}
			}
		}
		cx += 6 * scale
	}
}

// Compact 5x7 uppercase + digit bitmap font for zero-dependency PNG charts.
var font5x7 = map[rune][7]uint8{
	' ': {0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00},
	'-': {0x00, 0x00, 0x00, 0x1F, 0x00, 0x00, 0x00},
	'.': {0x00, 0x00, 0x00, 0x00, 0x00, 0x06, 0x06},
	',': {0x00, 0x00, 0x00, 0x00, 0x00, 0x06, 0x0C},
	':': {0x00, 0x06, 0x06, 0x00, 0x06, 0x06, 0x00},
	'/': {0x01, 0x02, 0x04, 0x04, 0x08, 0x10, 0x00},
	'(': {0x02, 0x04, 0x08, 0x08, 0x08, 0x04, 0x02},
	')': {0x08, 0x04, 0x02, 0x02, 0x02, 0x04, 0x08},
	'+': {0x00, 0x04, 0x04, 0x1F, 0x04, 0x04, 0x00},
	'_': {0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x1F},
	'@': {0x0E, 0x11, 0x17, 0x15, 0x17, 0x10, 0x0E},
	'?': {0x0E, 0x11, 0x02, 0x04, 0x04, 0x00, 0x04},
	'0': {0x0E, 0x11, 0x13, 0x15, 0x19, 0x11, 0x0E},
	'1': {0x04, 0x0C, 0x04, 0x04, 0x04, 0x04, 0x0E},
	'2': {0x0E, 0x11, 0x01, 0x06, 0x08, 0x10, 0x1F},
	'3': {0x1F, 0x02, 0x04, 0x06, 0x01, 0x11, 0x0E},
	'4': {0x02, 0x06, 0x0A, 0x12, 0x1F, 0x02, 0x02},
	'5': {0x1F, 0x10, 0x1E, 0x01, 0x01, 0x11, 0x0E},
	'6': {0x06, 0x08, 0x10, 0x1E, 0x11, 0x11, 0x0E},
	'7': {0x1F, 0x01, 0x02, 0x04, 0x08, 0x08, 0x08},
	'8': {0x0E, 0x11, 0x11, 0x0E, 0x11, 0x11, 0x0E},
	'9': {0x0E, 0x11, 0x11, 0x0F, 0x01, 0x02, 0x0C},
	'A': {0x0E, 0x11, 0x11, 0x1F, 0x11, 0x11, 0x11},
	'B': {0x1E, 0x11, 0x11, 0x1E, 0x11, 0x11, 0x1E},
	'C': {0x0E, 0x11, 0x10, 0x10, 0x10, 0x11, 0x0E},
	'D': {0x1C, 0x12, 0x11, 0x11, 0x11, 0x12, 0x1C},
	'E': {0x1F, 0x10, 0x10, 0x1E, 0x10, 0x10, 0x1F},
	'F': {0x1F, 0x10, 0x10, 0x1E, 0x10, 0x10, 0x10},
	'G': {0x0E, 0x11, 0x10, 0x17, 0x11, 0x11, 0x0F},
	'H': {0x11, 0x11, 0x11, 0x1F, 0x11, 0x11, 0x11},
	'I': {0x0E, 0x04, 0x04, 0x04, 0x04, 0x04, 0x0E},
	'J': {0x07, 0x02, 0x02, 0x02, 0x02, 0x12, 0x0C},
	'K': {0x11, 0x12, 0x14, 0x18, 0x14, 0x12, 0x11},
	'L': {0x10, 0x10, 0x10, 0x10, 0x10, 0x10, 0x1F},
	'M': {0x11, 0x1B, 0x15, 0x15, 0x11, 0x11, 0x11},
	'N': {0x11, 0x19, 0x15, 0x13, 0x11, 0x11, 0x11},
	'O': {0x0E, 0x11, 0x11, 0x11, 0x11, 0x11, 0x0E},
	'P': {0x1E, 0x11, 0x11, 0x1E, 0x10, 0x10, 0x10},
	'Q': {0x0E, 0x11, 0x11, 0x11, 0x15, 0x12, 0x0D},
	'R': {0x1E, 0x11, 0x11, 0x1E, 0x14, 0x12, 0x11},
	'S': {0x0E, 0x11, 0x10, 0x0E, 0x01, 0x11, 0x0E},
	'T': {0x1F, 0x04, 0x04, 0x04, 0x04, 0x04, 0x04},
	'U': {0x11, 0x11, 0x11, 0x11, 0x11, 0x11, 0x0E},
	'V': {0x11, 0x11, 0x11, 0x11, 0x11, 0x0A, 0x04},
	'W': {0x11, 0x11, 0x11, 0x15, 0x15, 0x1B, 0x11},
	'X': {0x11, 0x11, 0x0A, 0x04, 0x0A, 0x11, 0x11},
	'Y': {0x11, 0x11, 0x0A, 0x04, 0x04, 0x04, 0x04},
	'Z': {0x1F, 0x01, 0x02, 0x04, 0x08, 0x10, 0x1F},
}
