package convert

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// --- In-test raster encoder -------------------------------------------------

// rasterTestPage is a raster page to encode: raw chunky pixel lines.
type rasterTestPage struct {
	width, height int
	dpiX, dpiY    int
	bitsPerColor  int
	numColors     int
	cupsSpace     int // CUPS color space (PWG header)
	urfSpace      int // URF color space byte
	fill          byte
	useFill       bool // encode trailing white with the 128 "fill" run
	lines         [][]byte
}

func (p *rasterTestPage) unit() int { return (p.bitsPerColor*p.numColors + 7) / 8 }

func (p *rasterTestPage) bytesPerLine() int { return (p.width*p.bitsPerColor*p.numColors + 7) / 8 }

// rasterEncodeLine writes one line (without the line-repeat byte) using repeat
// runs, literal runs and, if useFill, a trailing fill run.
func rasterEncodeLine(dst *bytes.Buffer, line []byte, unit int, useFill bool, fill byte) {
	px := func(i int) []byte { return line[i*unit : (i+1)*unit] }
	n := len(line) / unit
	end := n
	if useFill {
		for end > 0 && bytes.Count(px(end-1), []byte{fill}) == unit {
			end--
		}
	}
	for i := 0; i < end; {
		// Length of the run of identical pixels starting at i.
		j := i + 1
		for j < end && j-i < 128 && bytes.Equal(px(j), px(i)) {
			j++
		}
		if j-i >= 2 {
			dst.WriteByte(byte(j - i - 1))
			dst.Write(px(i))
			i = j
			continue
		}
		// Literal run until the next pair of identical pixels.
		j = i + 1
		for j < end && j-i < 128 && !(j+1 < end && bytes.Equal(px(j), px(j+1))) {
			j++
		}
		dst.WriteByte(byte(257 - (j - i)))
		dst.Write(line[i*unit : j*unit])
		i = j
	}
	if end < n {
		dst.WriteByte(128)
	}
}

// rasterEncodeLines writes all lines, grouping identical lines with the
// line-repeat byte.
func rasterEncodeLines(dst *bytes.Buffer, p *rasterTestPage) {
	for y := 0; y < len(p.lines); {
		j := y + 1
		for j < len(p.lines) && j-y < 256 && bytes.Equal(p.lines[j], p.lines[y]) {
			j++
		}
		dst.WriteByte(byte(j - y - 1))
		rasterEncodeLine(dst, p.lines[y], p.unit(), p.useFill, p.fill)
		y = j
	}
}

func rasterPut32(b []byte, v int) { binary.BigEndian.PutUint32(b, uint32(v)) }

func encodeTestURF(pages ...*rasterTestPage) []byte {
	var b bytes.Buffer
	b.WriteString("UNIRAST\x00")
	var n [4]byte
	rasterPut32(n[:], len(pages))
	b.Write(n[:])
	for _, p := range pages {
		var h [32]byte
		h[0] = byte(p.bitsPerColor * p.numColors)
		h[1] = byte(p.urfSpace)
		h[2] = 1 // simplex
		h[3] = 4 // normal quality
		rasterPut32(h[12:], p.width)
		rasterPut32(h[16:], p.height)
		rasterPut32(h[20:], p.dpiX)
		b.Write(h[:])
		rasterEncodeLines(&b, p)
	}
	return b.Bytes()
}

func testPWGHeader(p *rasterTestPage) []byte {
	h := make([]byte, 1796)
	copy(h[0:], "PwgRaster")
	rasterPut32(h[276:], p.dpiX)
	rasterPut32(h[280:], p.dpiY)
	rasterPut32(h[352:], p.width*72/p.dpiX)
	rasterPut32(h[356:], p.height*72/p.dpiY)
	rasterPut32(h[372:], p.width)
	rasterPut32(h[376:], p.height)
	rasterPut32(h[384:], p.bitsPerColor)
	rasterPut32(h[388:], p.bitsPerColor*p.numColors)
	rasterPut32(h[392:], p.bytesPerLine())
	rasterPut32(h[396:], 0)
	rasterPut32(h[400:], p.cupsSpace)
	rasterPut32(h[420:], p.numColors)
	return h
}

func encodeTestPWG(pages ...*rasterTestPage) []byte {
	var b bytes.Buffer
	b.WriteString("RaS2")
	for _, p := range pages {
		b.Write(testPWGHeader(p))
		rasterEncodeLines(&b, p)
	}
	return b.Bytes()
}

// --- Test images ------------------------------------------------------------

type rasterRGB [3]uint8

// rasterBlockColor is the color of the 16x16 block (bx, by).
func rasterBlockColor(bx, by, page int) rasterRGB {
	return rasterRGB{uint8(40*bx + 30*page), uint8(255 - 50*by), uint8(80 + 37*(bx+by))}
}

// rasterTestColor is the reference image: a gradient band at the top (literal
// runs), colored 16x16 blocks (repeat runs, line repeats) and a white right
// margin (fill runs).
func rasterTestColor(x, y, w, page int) rasterRGB {
	switch {
	case x >= w-16:
		return rasterRGB{255, 255, 255}
	case y < 8:
		v := uint8(x * 255 / w)
		return rasterRGB{v, 255 - v, uint8(128 + x*127/w)}
	}
	return rasterBlockColor(x/16, y/16, page)
}

func rasterGray(c rasterRGB) uint8 { return uint8((int(c[0]) + int(c[1]) + int(c[2])) / 3) }

// makeRasterPage builds a page in the given model: "rgb8", "rgb16", "gray8",
// "black8" (K, inverted), "black1", "cmyk8".
func makeRasterPage(model string, w, h, dpiX, dpiY, page int) *rasterTestPage {
	p := &rasterTestPage{width: w, height: h, dpiX: dpiX, dpiY: dpiY, useFill: true, fill: 0xFF}
	switch model {
	case "rgb8":
		p.bitsPerColor, p.numColors, p.cupsSpace, p.urfSpace = 8, 3, 19, 1
	case "rgb16":
		p.bitsPerColor, p.numColors, p.cupsSpace, p.urfSpace = 16, 3, 19, 1
	case "gray8":
		p.bitsPerColor, p.numColors, p.cupsSpace, p.urfSpace = 8, 1, 18, 0
	case "black8":
		p.bitsPerColor, p.numColors, p.cupsSpace, p.fill = 8, 1, 3, 0
	case "black1":
		p.bitsPerColor, p.numColors, p.cupsSpace, p.fill = 1, 1, 3, 0
	case "cmyk8":
		p.bitsPerColor, p.numColors, p.cupsSpace, p.urfSpace, p.fill = 8, 4, 6, 6, 0
	default:
		panic(model)
	}
	for y := 0; y < h; y++ {
		line := make([]byte, p.bytesPerLine())
		for x := 0; x < w; x++ {
			c := rasterTestColor(x, y, w, page)
			g := rasterGray(c)
			switch model {
			case "rgb8":
				copy(line[3*x:], c[:])
			case "rgb16":
				for i := range 3 {
					binary.BigEndian.PutUint16(line[6*x+2*i:], uint16(c[i])*257)
				}
			case "gray8":
				line[x] = g
			case "black8":
				line[x] = 255 - g
			case "black1":
				if g < 128 {
					line[x/8] |= 0x80 >> (x % 8)
				}
			case "cmyk8":
				copy(line[4*x:], []byte{255 - c[0], 255 - c[1], 255 - c[2], 0})
			}
		}
		p.lines = append(p.lines, line)
	}
	return p
}

// --- Helpers ----------------------------------------------------------------

func convertTestRaster(t *testing.T, format string, data []byte) ([]byte, int) {
	t.Helper()
	var out bytes.Buffer
	n, err := ConvertRaster(context.Background(), format, bytes.NewReader(data), &out, "raster test")
	if err != nil {
		t.Fatalf("ConvertRaster: %v", err)
	}
	return out.Bytes(), n
}

// checkRasterPDF checks the PDF with CheckPDF, qpdf and pdftoppm, and
// returns its path on disk.
func checkRasterPDF(t *testing.T, pdf []byte, pages int) string {
	t.Helper()
	res, err := CheckPDF(context.Background(), bytes.NewReader(pdf))
	if err != nil {
		t.Fatalf("CheckPDF: %v", err)
	}
	if res.Pages != pages {
		t.Fatalf("CheckPDF pages = %d, want %d", res.Pages, pages)
	}
	if res.Warning != "" {
		t.Errorf("CheckPDF warning: %s", res.Warning)
	}
	path := filepath.Join(t.TempDir(), "out.pdf")
	if err := os.WriteFile(path, pdf, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := exec.LookPath("qpdf"); err == nil {
		out, err := exec.Command("qpdf", "--check", path).CombinedOutput()
		if err != nil || strings.Contains(strings.ToLower(string(out)), "warning") {
			t.Errorf("qpdf --check: %v\n%s", err, out)
		}
	} else {
		t.Log("qpdf not installed; skipping qpdf --check")
	}
	if _, err := exec.LookPath("mutool"); err == nil {
		out, err := exec.Command("mutool", "draw", "-q", "-o", filepath.Join(t.TempDir(), "p%d.png"), "-r", "20", path).CombinedOutput()
		// "ICC support is not available" describes the mutool build.
		msg := strings.TrimSpace(strings.ReplaceAll(string(out), "warning: ICC support is not available", ""))
		if err != nil || msg != "" {
			t.Errorf("mutool draw: %v\n%s", err, out)
		}
	}
	return path
}

// rasterRender renders page (1-based) at dpi with pdftoppm and returns the
// pixels. It skips the test if pdftoppm isn't installed.
func rasterRender(t *testing.T, path string, page, dpi int) (w, h int, pix []byte) {
	t.Helper()
	if _, err := exec.LookPath("pdftoppm"); err != nil {
		t.Skip("pdftoppm not installed")
	}
	cmd := exec.Command("pdftoppm", "-r", strconv.Itoa(dpi), "-f", strconv.Itoa(page), "-l", strconv.Itoa(page), path)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil || stderr.Len() > 0 {
		t.Fatalf("pdftoppm: %v\n%s", err, stderr.String())
	}
	// P6\n<w> <h>\n255\n<data>
	br := bufio.NewReader(bytes.NewReader(out))
	var magic string
	var maxv int
	if _, err := fmt.Fscan(br, &magic, &w, &h, &maxv); err != nil || magic != "P6" || maxv != 255 {
		t.Fatalf("bad PPM header: %v %q", err, magic)
	}
	br.ReadByte()
	pix = make([]byte, 3*w*h)
	if _, err := io.ReadFull(br, pix); err != nil {
		t.Fatal(err)
	}
	return w, h, pix
}

func rasterNear(a, b uint8, tol int) bool {
	d := int(a) - int(b)
	return d >= -tol && d <= tol
}

// compareRasterPage samples the rendering against the reference image at the
// centers of blocks and in the gradient band.
func compareRasterPage(t *testing.T, path string, page int, model string, p *rasterTestPage) {
	t.Helper()
	w, h, pix := rasterRender(t, path, page, p.dpiX)
	if w != p.width || h != p.height {
		t.Fatalf("page %d rendered %dx%d, want %dx%d", page, w, h, p.width, p.height)
	}
	at := func(x, y int) rasterRGB { i := 3 * (y*w + x); return rasterRGB{pix[i], pix[i+1], pix[i+2]} }
	var points [][2]int
	for by := 1; by*16+8 < p.height; by++ {
		for bx := 0; bx*16+8 < p.width; bx++ {
			points = append(points, [2]int{bx*16 + 8, by*16 + 8})
		}
	}
	for x := 2; x < p.width-18; x += 9 {
		points = append(points, [2]int{x, 4})
	}
	points = append(points, [2]int{p.width - 2, p.height - 2}, [2]int{p.width - 8, 3})
	for _, pt := range points {
		x, y := pt[0], pt[1]
		if model == "black1" && y < 8 {
			continue // thresholded gradient: sharp edges blur when rendered
		}
		want := rasterTestColor(x, y, p.width, page-1)
		got := at(x, y)
		switch model {
		case "gray8", "black8":
			g := rasterGray(want)
			want = rasterRGB{g, g, g}
		case "black1":
			want = rasterRGB{255, 255, 255}
			if rasterGray(rasterTestColor(x, y, p.width, page-1)) < 128 {
				want = rasterRGB{0, 0, 0}
			}
		}
		tol := 6
		if y < 8 {
			tol = 16 // gradient: neighbours differ, allow for resampling
		}
		for i := range 3 {
			if !rasterNear(got[i], want[i], tol) {
				t.Errorf("page %d (%s) pixel (%d,%d) = %v, want %v", page, model, x, y, got, want)
				break
			}
		}
	}
}

// --- Tests ------------------------------------------------------------------

func TestConvertRasterRoundTrip(t *testing.T) {
	type pageSpec struct {
		model            string
		w, h, dpiX, dpiY int
	}
	tests := []struct {
		name   string
		format string
		pages  []pageSpec
	}{
		{"urf-rgb-gray", URF, []pageSpec{
			{"rgb8", 96, 64, 72, 72},
			{"gray8", 96, 64, 72, 72},
			{"rgb8", 300, 40, 150, 150}, // literal runs > 128 pixels
		}},
		{"urf-16", URF, []pageSpec{{"rgb16", 64, 48, 72, 72}}},
		{"pwg-rgb-gray", PWGRaster, []pageSpec{
			{"rgb8", 128, 96, 144, 144},
			{"gray8", 96, 64, 72, 72},
		}},
		{"pwg-black", PWGRaster, []pageSpec{
			{"black8", 96, 64, 72, 72},
			{"black1", 100, 64, 72, 72}, // width not a multiple of 8
		}},
		{"pwg-16", PWGRaster, []pageSpec{{"rgb16", 64, 48, 72, 72}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var pages []*rasterTestPage
			for i, ps := range tc.pages {
				pages = append(pages, makeRasterPage(ps.model, ps.w, ps.h, ps.dpiX, ps.dpiY, i))
			}
			var data []byte
			if tc.format == URF {
				data = encodeTestURF(pages...)
			} else {
				data = encodeTestPWG(pages...)
			}
			pdf, n := convertTestRaster(t, tc.format, data)
			if n != len(pages) {
				t.Fatalf("pages = %d, want %d", n, len(pages))
			}
			path := checkRasterPDF(t, pdf, n)
			for i, ps := range tc.pages {
				compareRasterPage(t, path, i+1, ps.model, pages[i])
			}
		})
	}
}

// TestConvertRasterCMYK checks that CMYK pages convert and render; colors
// aren't compared because CMYK→RGB isn't exact.
func TestConvertRasterCMYK(t *testing.T) {
	for _, format := range []string{URF, PWGRaster} {
		p := makeRasterPage("cmyk8", 64, 48, 72, 72, 0)
		var data []byte
		if format == URF {
			data = encodeTestURF(p)
		} else {
			data = encodeTestPWG(p)
		}
		pdf, n := convertTestRaster(t, format, data)
		path := checkRasterPDF(t, pdf, n)
		rasterRender(t, path, 1, 72)
	}
}

// TestConvertRasterPageSize checks the page size comes from pixels / dpi,
// including different x and y resolutions.
func TestConvertRasterPageSize(t *testing.T) {
	tests := []struct {
		format       string
		w, h, dx, dy int
		wantW, wantH string
	}{
		{URF, 850, 1100, 100, 100, "612", "792"},           // US Letter
		{PWGRaster, 1240, 877, 150, 75, "595.2", "841.92"}, // A4, 150x75 dpi
	}
	for _, tc := range tests {
		p := makeRasterPage("gray8", tc.w, tc.h, tc.dx, tc.dy, 0)
		var data []byte
		if tc.format == URF {
			data = encodeTestURF(p)
		} else {
			data = encodeTestPWG(p)
		}
		pdf, _ := convertTestRaster(t, tc.format, data)
		m := regexp.MustCompile(`/MediaBox \[0 0 ([0-9.]+) ([0-9.]+)\]`).FindSubmatch(pdf)
		if m == nil || string(m[1]) != tc.wantW || string(m[2]) != tc.wantH {
			t.Errorf("%s: MediaBox %q, want %s x %s", tc.format, m, tc.wantW, tc.wantH)
		}
	}
}

// TestDecodeRasterLine checks the run encoding on hand-made data,
// including the clipping of runs past the end of the line.
func TestDecodeRasterLine(t *testing.T) {
	tests := []struct {
		name string
		in   []byte
		unit int
		fill byte
		want []byte
	}{
		{"repeat", []byte{3, 7}, 1, 0xFF, []byte{7, 7, 7, 7}},
		{"literal", []byte{257 - 4, 1, 2, 3, 4}, 1, 0xFF, []byte{1, 2, 3, 4}},
		{"fill-white", []byte{1, 9, 128}, 1, 0xFF, []byte{9, 9, 0xFF, 0xFF}},
		{"fill-black", []byte{128}, 1, 0x00, []byte{0, 0, 0, 0}},
		{"rgb", []byte{1, 1, 2, 3, 255, 4, 5, 6}, 3, 0xFF, []byte{1, 2, 3, 1, 2, 3, 4, 5, 6}},
		{"clip-repeat", []byte{127, 5}, 1, 0xFF, []byte{5, 5, 5, 5}},
		{"clip-literal", []byte{257 - 8, 1, 2, 3, 4}, 1, 0xFF, []byte{1, 2, 3, 4}},
	}
	for _, tc := range tests {
		line := make([]byte, len(tc.want))
		br := bufio.NewReader(bytes.NewReader(tc.in))
		if err := decodeRasterLine(br, line, tc.unit, tc.fill); err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if !bytes.Equal(line, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, line, tc.want)
		}
	}
}

func TestConvertRasterErrors(t *testing.T) {
	good := encodeTestURF(makeRasterPage("rgb8", 64, 48, 72, 72, 0))
	goodPWG := encodeTestPWG(makeRasterPage("rgb8", 64, 48, 72, 72, 0))
	urfHeader := func(bpp, cs byte, w, h, dpi int) []byte {
		b := []byte("UNIRAST\x00\x00\x00\x00\x01")
		var ph [32]byte
		ph[0], ph[1] = bpp, cs
		rasterPut32(ph[12:], w)
		rasterPut32(ph[16:], h)
		rasterPut32(ph[20:], dpi)
		return append(b, ph[:]...)
	}
	pwgWith := func(off, v int) []byte {
		b := bytes.Clone(goodPWG)
		rasterPut32(b[4+off:], v)
		return b
	}
	tests := []struct {
		name   string
		format string
		data   []byte
		want   string
	}{
		{"empty-urf", URF, nil, "truncated"},
		{"empty-pwg", PWGRaster, nil, "truncated"},
		{"bad-magic-urf", URF, []byte("UNIRASX\x00\x00\x00\x00\x00"), "bad magic"},
		{"bad-magic-pwg", PWGRaster, []byte("RaS3"), "bad magic"},
		{"no-pages-urf", URF, []byte("UNIRAST\x00\x00\x00\x00\x00"), "no pages"},
		{"no-pages-pwg", PWGRaster, []byte("RaS2"), "no pages"},
		{"truncated-header", URF, good[:20], "truncated"},
		{"truncated-data", URF, good[:len(good)-5], "truncated"},
		{"truncated-pwg", PWGRaster, goodPWG[:len(goodPWG)-1], "truncated"},
		{"lab", URF, urfHeader(24, 2, 10, 10, 72), "color space"},
		{"bad-cs", URF, urfHeader(24, 99, 10, 10, 72), "color space"},
		{"bad-bpp", URF, urfHeader(25, 1, 10, 10, 72), "bits per pixel"},
		{"bpc-12", URF, urfHeader(36, 1, 10, 10, 72), "bits per color"},
		{"huge", URF, urfHeader(24, 1, 1<<30, 1<<30, 72), "too large"},
		{"zero-width", URF, urfHeader(24, 1, 0, 10, 72), "empty page"},
		{"zero-dpi", URF, urfHeader(24, 1, 10, 10, 0), "resolution"},
		{"tiny-page", URF, urfHeader(8, 0, 1, 1, 600), "page size"},
		{"pwg-cs", PWGRaster, pwgWith(400, 2), "color space"},
		{"pwg-order", PWGRaster, pwgWith(396, 1), "color order"},
		{"pwg-bpl", PWGRaster, pwgWith(392, 7), "bytes per line"},
		{"pwg-bpp", PWGRaster, pwgWith(388, 32), "bits per pixel"},
		{"pwg-huge", PWGRaster, pwgWith(372, 0x7fffffff), "too large"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			_, err := ConvertRaster(context.Background(), tc.format, bytes.NewReader(tc.data), &out, "x")
			if !errors.Is(err, ErrNotViewable) {
				t.Fatalf("err = %v, want ErrNotViewable", err)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want it to mention %q", err, tc.want)
			}
		})
	}
}

func TestConvertRasterContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	data := encodeTestURF(makeRasterPage("rgb8", 64, 48, 72, 72, 0))
	_, err := ConvertRaster(ctx, URF, bytes.NewReader(data), &bytes.Buffer{}, "x")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestConvertRasterBadFormat(t *testing.T) {
	_, err := ConvertRaster(context.Background(), JPEG, bytes.NewReader(nil), &bytes.Buffer{}, "x")
	if err == nil {
		t.Fatal("want error for non-raster format")
	}
}

// TestConvertRasterLineRepeatBomb checks that a tiny stream describing a
// large page (one line repeated) is handled quickly and compresses well.
func TestConvertRasterLineRepeatBomb(t *testing.T) {
	var b bytes.Buffer
	b.WriteString("UNIRAST\x00\x00\x00\x00\x01")
	var ph [32]byte
	ph[0], ph[1] = 24, 1
	rasterPut32(ph[12:], 2550)
	rasterPut32(ph[16:], 3300)
	rasterPut32(ph[20:], 300)
	b.Write(ph[:])
	for y := 0; y < 3300; y += 256 {
		b.Write([]byte{255, 128}) // 256 white lines
	}
	pdf, n := convertTestRaster(t, URF, b.Bytes())
	if n != 1 {
		t.Fatalf("pages = %d", n)
	}
	if len(pdf) > 1<<20 {
		t.Errorf("PDF is %d bytes, expected a small file", len(pdf))
	}
	checkRasterPDF(t, pdf, 1)
}
