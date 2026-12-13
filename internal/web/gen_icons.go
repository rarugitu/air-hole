//go:build ignore

// gen_icons draws the printer icons (a page turning into a PDF) and writes
// icon-48.png, icon-128.png and icon-512.png. Run with `go generate
// ./internal/web/`.
package main

import (
	"image"
	"image/color"
	"image/png"
	"log"
	"math"
	"os"
	"strconv"
)

func main() {
	for _, n := range []int{48, 128, 512} {
		f, err := os.Create("icon-" + strconv.Itoa(n) + ".png")
		if err != nil {
			log.Fatal(err)
		}
		enc := png.Encoder{CompressionLevel: png.BestCompression}
		if err := enc.Encode(f, draw(n)); err != nil {
			log.Fatal(err)
		}
		if err := f.Close(); err != nil {
			log.Fatal(err)
		}
	}
}

var (
	outline = color.NRGBA{0x44, 0x4b, 0x55, 0xff}
	paper   = color.NRGBA{0xff, 0xff, 0xff, 0xff}
	fold    = color.NRGBA{0xd5, 0xd9, 0xde, 0xff}
	line    = color.NRGBA{0x9a, 0xa3, 0xad, 0xff}
	badge   = color.NRGBA{0xd9, 0x30, 0x25, 0xff}
	arrow   = color.NRGBA{0xff, 0xff, 0xff, 0xff}
)

// shade returns the colour at (x, y) in unit coordinates (0..1), or ok=false
// for transparent.
func shade(x, y float64) (color.NRGBA, bool) {
	// Badge: a red disc in the lower right with a white down arrow.
	cx, cy, r := 0.70, 0.72, 0.23
	if d := math.Hypot(x-cx, y-cy); d <= r {
		if (math.Abs(x-cx) <= 0.035 && y >= cy-0.13 && y <= cy+0.02) ||
			(y >= cy && y <= cy+0.12 && math.Abs(x-cx) <= (cy+0.12-y)) {
			return arrow, true
		}
		return badge, true
	}
	// Page with a folded top-right corner.
	const l, t, rr, b, c, w = 0.16, 0.06, 0.76, 0.94, 0.18, 0.025
	if x < l || x > rr || y < t || y > b || x-(rr-c) > y-t {
		return color.NRGBA{}, false
	}
	if x <= l+w || x >= rr-w || y <= t+w || y >= b-w || x-(rr-c) > y-t-w*1.4 {
		return outline, true
	}
	if x >= rr-c && y <= t+c && x-(rr-c) < y-t {
		if x <= rr-c+w || y >= t+c-w {
			return outline, true
		}
		return fold, true
	}
	// Text lines.
	for i, ly := range []float64{0.30, 0.42, 0.54, 0.66, 0.78} {
		end := 0.62
		if i == 0 {
			end = 0.50
		}
		if x >= 0.26 && x <= end && math.Abs(y-ly) <= 0.022 {
			return line, true
		}
	}
	return paper, true
}

// draw renders the icon at n×n pixels with 4×4 supersampling.
func draw(n int) image.Image {
	const ss = 4
	img := image.NewNRGBA(image.Rect(0, 0, n, n))
	for py := 0; py < n; py++ {
		for px := 0; px < n; px++ {
			var r, g, b, a float64
			for sy := 0; sy < ss; sy++ {
				for sx := 0; sx < ss; sx++ {
					x := (float64(px) + (float64(sx)+0.5)/ss) / float64(n)
					y := (float64(py) + (float64(sy)+0.5)/ss) / float64(n)
					if c, ok := shade(x, y); ok {
						r += float64(c.R)
						g += float64(c.G)
						b += float64(c.B)
						a++
					}
				}
			}
			if a == 0 {
				continue
			}
			img.SetNRGBA(px, py, color.NRGBA{
				uint8(r/a + 0.5), uint8(g/a + 0.5), uint8(b/a + 0.5),
				uint8(a/(ss*ss)*255 + 0.5),
			})
		}
	}
	return img
}
