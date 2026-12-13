package convert

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

var updateJPEGFixtures = flag.Bool("update-jpeg-fixtures", false, "regenerate testdata/jpeg")

// Quadrant colors of the upright test image.
var (
	qRed    = color.RGBA{255, 0, 0, 255}
	qGreen  = color.RGBA{0, 255, 0, 255}
	qBlue   = color.RGBA{0, 0, 255, 255}
	qYellow = color.RGBA{255, 255, 0, 255}
	qWhite  = color.RGBA{255, 255, 255, 255}
)

// quadrant returns the upright color at display pixel (x, y) of a w×h image:
// red top-left, green top-right, blue bottom-left, yellow bottom-right.
func jpegTQuadrant(x, y, w, h int) color.RGBA {
	switch {
	case x < w/2 && y < h/2:
		return qRed
	case y < h/2:
		return qGreen
	case x < w/2:
		return qBlue
	}
	return qYellow
}

// storedImage returns the pixels to store so that, after applying EXIF
// orientation o, the image displays as the dw×dh quadrant image.
func jpegTStoredImage(o, dw, dh int) *image.RGBA {
	sw, sh := dw, dh
	if o >= 5 {
		sw, sh = dh, dw
	}
	img := image.NewRGBA(image.Rect(0, 0, sw, sh))
	for dy := 0; dy < dh; dy++ {
		for dx := 0; dx < dw; dx++ {
			var c, r int // stored column, row
			switch o {
			case 2:
				c, r = sw-1-dx, dy
			case 3:
				c, r = sw-1-dx, sh-1-dy
			case 4:
				c, r = dx, sh-1-dy
			case 5:
				c, r = dy, dx
			case 6:
				c, r = dy, sh-1-dx
			case 7:
				c, r = sw-1-dy, sh-1-dx
			case 8:
				c, r = sw-1-dy, dx
			default:
				c, r = dx, dy
			}
			img.SetRGBA(c, r, jpegTQuadrant(dx, dy, dw, dh))
		}
	}
	return img
}

func encodeJPEG(t testing.TB, img image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// segment builds a marker segment.
func jpegTSegment(marker byte, payload []byte) []byte {
	s := []byte{0xFF, marker, 0, 0}
	binary.BigEndian.PutUint16(s[2:], uint16(len(payload)+2))
	return append(s, payload...)
}

// withSegments inserts segments right after SOI.
func jpegTWithSegments(jpg []byte, segs ...[]byte) []byte {
	out := append([]byte{}, jpg[:2]...)
	for _, s := range segs {
		out = append(out, s...)
	}
	return append(out, jpg[2:]...)
}

func jfifSegment(units byte, x, y uint16) []byte {
	p := []byte("JFIF\x00\x01\x02")
	p = append(p, units, byte(x>>8), byte(x), byte(y>>8), byte(y), 0, 0)
	return jpegTSegment(0xE0, p)
}

// exifSegment builds an APP1 EXIF segment with IFD0 holding orientation
// (if o > 0) and, if res > 0, X/Y resolution with unit (2 = inch, 3 = cm).
func exifSegment(o int, bigEndian bool, res uint32, unit int) []byte {
	var bo binary.AppendByteOrder = binary.LittleEndian
	hdr := []byte("II*\x00\x08\x00\x00\x00")
	if bigEndian {
		bo = binary.BigEndian
		hdr = []byte("MM\x00*\x00\x00\x00\x08")
	}
	type entry struct {
		tag, typ uint16
		val      uint32
	}
	var entries []entry
	n := 0
	if o > 0 {
		n++
	}
	if res > 0 {
		n += 3
	}
	dataOff := uint32(8 + 2 + 12*n + 4) // rationals after the IFD
	var extra []byte
	if res > 0 {
		entries = append(entries, entry{0x011A, 5, dataOff}, entry{0x011B, 5, dataOff + 8})
		for range 2 {
			extra = bo.AppendUint32(extra, res)
			extra = bo.AppendUint32(extra, 1)
		}
	}
	if o > 0 {
		entries = append(entries, entry{0x0112, 3, 0})
	}
	if res > 0 {
		entries = append(entries, entry{0x0128, 3, uint32(unit)})
	}
	t := append([]byte{}, hdr...)
	t = bo.AppendUint16(t, uint16(len(entries)))
	for _, e := range entries {
		t = bo.AppendUint16(t, e.tag)
		t = bo.AppendUint16(t, e.typ)
		t = bo.AppendUint32(t, 1)
		if e.typ == 3 {
			v := uint16(e.val)
			if e.tag == 0x0112 {
				v = uint16(o)
			}
			t = bo.AppendUint16(t, v)
			t = append(t, 0, 0)
		} else {
			t = bo.AppendUint32(t, e.val)
		}
	}
	t = append(t, 0, 0, 0, 0) // no next IFD
	t = append(t, extra...)
	return jpegTSegment(0xE1, append([]byte("Exif\x00\x00"), t...))
}

// splitJPEG returns the marker segments before SOS and the SOS segment plus
// entropy-coded data (without EOI) of a JPEG written by image/jpeg.
func jpegTSplitJPEG(t testing.TB, jpg []byte) (segs map[byte][][]byte, scan []byte) {
	t.Helper()
	segs = map[byte][][]byte{}
	i := 2
	for {
		m := jpg[i+1]
		n := int(binary.BigEndian.Uint16(jpg[i+2:]))
		if m == 0xDA {
			end := bytes.LastIndex(jpg, []byte{0xFF, 0xD9})
			return segs, jpg[i+2+n : end]
		}
		segs[m] = append(segs[m], jpg[i:i+2+n])
		i += 2 + n
	}
}

// cmykJPEG builds an Adobe CMYK JPEG (inverted values, transform 0) from
// four image/jpeg gray encodings, one non-interleaved scan per component.
func cmykJPEG(t testing.TB, img *image.RGBA) []byte {
	t.Helper()
	b := img.Bounds()
	planes := make([]*image.Gray, 4)
	for k := range planes {
		planes[k] = image.NewGray(b)
	}
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			c, m, yy, k := color.RGBToCMYK(img.RGBAAt(x, y).R, img.RGBAAt(x, y).G, img.RGBAAt(x, y).B)
			for p, v := range []uint8{c, m, yy, k} {
				planes[p].SetGray(x, y, color.Gray{255 - v}) // Adobe: inverted
			}
		}
	}
	out := []byte{0xFF, 0xD8}
	out = append(out, jpegTSegment(0xEE, []byte("Adobe\x00\x64\x00\x00\x00\x00\x00"))...)
	var scans [][]byte
	for k, p := range planes {
		segs, scan := jpegTSplitJPEG(t, encodeJPEG(t, p))
		if k == 0 {
			for _, s := range segs[0xDB] {
				out = append(out, s...)
			}
			sof := []byte{8, byte(b.Dy() >> 8), byte(b.Dy()), byte(b.Dx() >> 8), byte(b.Dx()), 4}
			for c := 1; c <= 4; c++ {
				sof = append(sof, byte(c), 0x11, 0)
			}
			out = append(out, jpegTSegment(0xC0, sof)...)
			for _, s := range segs[0xC4] {
				out = append(out, s...)
			}
		}
		scans = append(scans, scan)
	}
	for k, scan := range scans {
		out = append(out, jpegTSegment(0xDA, []byte{1, byte(k + 1), 0x00, 0, 63, 0})...)
		out = append(out, scan...)
	}
	return append(out, 0xFF, 0xD9)
}

// convertJPEGChecked converts and runs every available viewability check.
// It returns the PDF path.
func convertJPEGChecked(t *testing.T, jpg []byte, opt JPEGOptions) string {
	t.Helper()
	var buf bytes.Buffer
	n, err := ConvertJPEG(context.Background(), bytes.NewReader(jpg), &buf, opt)
	if err != nil {
		t.Fatalf("ConvertJPEG: %v", err)
	}
	if n != 1 {
		t.Fatalf("pages = %d", n)
	}
	res, err := CheckPDF(context.Background(), bytes.NewReader(buf.Bytes()))
	if err != nil || res.Pages != 1 || res.Warning != "" {
		t.Fatalf("CheckPDF: %v %+v", err, res)
	}
	path := filepath.Join(t.TempDir(), "out.pdf")
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := exec.LookPath("qpdf"); err == nil {
		if out, err := exec.Command("qpdf", "--check", path).CombinedOutput(); err != nil {
			t.Errorf("qpdf --check: %v\n%s", err, out)
		}
	}
	if _, err := exec.LookPath("mutool"); err == nil {
		cmd := exec.Command("mutool", "draw", "-q", "-o", filepath.Join(t.TempDir(), "m.png"), "-r", "10", path)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		err := cmd.Run()
		// Some mutool builds always warn about missing ICC support.
		msg := strings.TrimSpace(strings.ReplaceAll(stderr.String(), "warning: ICC support is not available", ""))
		if err != nil || msg != "" {
			t.Errorf("mutool draw: %v\n%s", err, stderr.String())
		}
	}
	return path
}

// render rasterizes page 1 at 72 dpi with pdftoppm (1 px = 1 pt).
func jpegTRender(t *testing.T, path string) image.Image {
	t.Helper()
	if _, err := exec.LookPath("pdftoppm"); err != nil {
		t.Skip("pdftoppm not installed")
	}
	base := filepath.Join(t.TempDir(), "r")
	cmd := exec.Command("pdftoppm", "-r", "72", "-png", "-singlefile", path, base)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil || stderr.Len() > 0 {
		t.Fatalf("pdftoppm: %v\n%s", err, stderr.String())
	}
	f, err := os.Open(base + ".png")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	img, err := png.Decode(f)
	if err != nil {
		t.Fatal(err)
	}
	return img
}

// pageSize returns the page size in points from pdfinfo.
func jpegTPageSize(t *testing.T, path string) (w, h float64) {
	t.Helper()
	if _, err := exec.LookPath("pdfinfo"); err != nil {
		t.Skip("pdfinfo not installed")
	}
	out, err := exec.Command("pdfinfo", path).CombinedOutput()
	if err != nil {
		t.Fatalf("pdfinfo: %v\n%s", err, out)
	}
	for _, line := range strings.Split(string(out), "\n") {
		if rest, ok := strings.CutPrefix(line, "Page size:"); ok {
			f := strings.Fields(rest) // "W x H pts ..."
			w, _ = strconv.ParseFloat(f[0], 64)
			h, _ = strconv.ParseFloat(f[2], 64)
			return w, h
		}
	}
	t.Fatalf("no page size in pdfinfo output:\n%s", out)
	return
}

// jpegTNear reports whether c is closer to want than to any other test
// color. Renderers convert CMYK differently, so exact matches aren't
// expected.
func jpegTNear(c color.Color, want color.RGBA) bool {
	r, g, b, _ := c.RGBA()
	dist := func(p color.RGBA) int {
		dr, dg, db := int(r>>8)-int(p.R), int(g>>8)-int(p.G), int(b>>8)-int(p.B)
		return dr*dr + dg*dg + db*db
	}
	best := qWhite
	for _, p := range []color.RGBA{qRed, qGreen, qBlue, qYellow} {
		if dist(p) < dist(best) {
			best = p
		}
	}
	return best == want
}

func jpegTExpectColor(t *testing.T, img image.Image, x, y int, want color.RGBA, what string) {
	t.Helper()
	if got := img.At(x, y); !jpegTNear(got, want) {
		t.Errorf("%s: pixel (%d,%d) = %v, want %v", what, x, y, got, want)
	}
}

// expectQuadrants checks the quadrant colors of an upright w×h image drawn
// at (x0, y0) in the rendering.
func jpegTExpectQuadrants(t *testing.T, img image.Image, x0, y0, w, h int, what string) {
	t.Helper()
	jpegTExpectColor(t, img, x0+w/4, y0+h/4, qRed, what+" top-left")
	jpegTExpectColor(t, img, x0+3*w/4, y0+h/4, qGreen, what+" top-right")
	jpegTExpectColor(t, img, x0+w/4, y0+3*h/4, qBlue, what+" bottom-left")
	jpegTExpectColor(t, img, x0+3*w/4, y0+3*h/4, qYellow, what+" bottom-right")
}

func TestConvertJPEGOrientation(t *testing.T) {
	const dw, dh = 96, 48 // displayed size; 72 dpi → points
	for o := 1; o <= 8; o++ {
		for _, be := range []bool{false, true} {
			t.Run(fmt.Sprintf("o%d-be%v", o, be), func(t *testing.T) {
				jpg := jpegTWithSegments(encodeJPEG(t, jpegTStoredImage(o, dw, dh)),
					jfifSegment(1, 72, 72), exifSegment(o, be, 0, 0))
				path := convertJPEGChecked(t, jpg, JPEGOptions{Title: "orient"})
				if w, h := jpegTPageSize(t, path); w != dw || h != dh {
					t.Errorf("page = %gx%g, want %dx%d", w, h, dw, dh)
				}
				jpegTExpectQuadrants(t, jpegTRender(t, path), 0, 0, dw, dh, "upright")
			})
		}
	}
}

func TestConvertJPEGScaling(t *testing.T) {
	const dw, dh = 64, 32
	// Stored rotated (orientation 6) to cover scaling + rotation together.
	jpg := jpegTWithSegments(encodeJPEG(t, jpegTStoredImage(6, dw, dh)), jfifSegment(1, 72, 72), exifSegment(6, false, 0, 0))
	for _, tc := range []struct {
		scaling  string
		x0, y0   int // displayed image box in the 200×200 rendering
		w, h     int
		marginAt [2]int // a pixel that must stay white (-1: none)
	}{
		{"", 0, 50, 200, 100, [2]int{100, 20}},
		{"auto", 0, 50, 200, 100, [2]int{100, 20}},
		{"fit", 0, 50, 200, 100, [2]int{100, 180}},
		{"fill", -100, 0, 400, 200, [2]int{-1, -1}},
		{"none", 68, 84, 64, 32, [2]int{10, 10}},
	} {
		t.Run("scaling="+tc.scaling, func(t *testing.T) {
			path := convertJPEGChecked(t, jpg, JPEGOptions{PageWidth: 200, PageHeight: 200, Scaling: tc.scaling})
			if w, h := jpegTPageSize(t, path); w != 200 || h != 200 {
				t.Errorf("page = %gx%g, want 200x200", w, h)
			}
			img := jpegTRender(t, path)
			if tc.scaling == "fill" {
				// Image spans x -100…300: the page shows its middle half.
				jpegTExpectColor(t, img, 10, 10, qRed, "fill top-left")
				jpegTExpectColor(t, img, 190, 10, qGreen, "fill top-right")
				jpegTExpectColor(t, img, 10, 190, qBlue, "fill bottom-left")
				jpegTExpectColor(t, img, 190, 190, qYellow, "fill bottom-right")
				return
			}
			jpegTExpectQuadrants(t, img, tc.x0, tc.y0, tc.w, tc.h, tc.scaling)
			jpegTExpectColor(t, img, tc.marginAt[0], tc.marginAt[1], qWhite, "margin")
		})
	}
}

func TestConvertJPEGGray(t *testing.T) {
	g := image.NewGray(image.Rect(0, 0, 40, 30))
	for i := range g.Pix {
		g.Pix[i] = byte(i)
	}
	jpg := encodeJPEG(t, g)
	var buf bytes.Buffer
	if _, err := ConvertJPEG(context.Background(), bytes.NewReader(jpg), &buf, JPEGOptions{}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(buf.Bytes(), []byte("/ColorSpace /DeviceGray")) || !bytes.Contains(buf.Bytes(), []byte("/DCTDecode")) {
		t.Error("gray JPEG not embedded as DeviceGray DCTDecode")
	}
	if !bytes.Contains(buf.Bytes(), jpg) {
		t.Error("JPEG not embedded as is")
	}
	path := convertJPEGChecked(t, jpg, JPEGOptions{})
	// No density: 300 dpi.
	if w, h := jpegTPageSize(t, path); w != 9.6 || h != 7.2 {
		t.Errorf("page = %gx%g, want 9.6x7.2 (300 dpi)", w, h)
	}
}

func TestConvertJPEGCMYK(t *testing.T) {
	const w, h = 64, 48
	jpg := jpegTWithSegments(cmykJPEG(t, jpegTStoredImage(1, w, h)), jfifSegment(1, 72, 72))
	info, err := parseJPEG(jpg)
	if err != nil {
		t.Fatal(err)
	}
	if info.components != 4 || !info.adobe || info.adobeTransform != 0 || !info.passthrough() {
		t.Fatalf("parsed %+v", info)
	}
	path := convertJPEGChecked(t, jpg, JPEGOptions{})
	pdf, _ := os.ReadFile(path)
	if !bytes.Contains(pdf, []byte("/ColorSpace /DeviceCMYK")) || !bytes.Contains(pdf, []byte("/Decode [1 0 1 0 1 0 1 0]")) {
		t.Error("CMYK JPEG not embedded as inverted DeviceCMYK")
	}
	jpegTExpectQuadrants(t, jpegTRender(t, path), 0, 0, w, h, "cmyk")
}

func TestConvertJPEGStripsEXIF(t *testing.T) {
	jpg := jpegTWithSegments(encodeJPEG(t, jpegTStoredImage(1, 16, 16)), exifSegment(1, false, 0, 0),
		jpegTSegment(0xE1, []byte("http://ns.adobe.com/xap/1.0/\x00<x:xmpmeta/>")))
	var buf bytes.Buffer
	if _, err := ConvertJPEG(context.Background(), bytes.NewReader(jpg), &buf, JPEGOptions{}); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(buf.Bytes(), []byte("Exif")) || bytes.Contains(buf.Bytes(), []byte("xmpmeta")) {
		t.Error("APP1 metadata left in the embedded JPEG")
	}
}

func TestJPEGDPI(t *testing.T) {
	base := encodeJPEG(t, jpegTStoredImage(1, 150, 300))
	for _, tc := range []struct {
		name string
		segs [][]byte
		w, h float64
	}{
		{"default 300", nil, 36, 72},
		{"jfif dpi", [][]byte{jfifSegment(1, 150, 150)}, 72, 144},
		{"jfif dpcm", [][]byte{jfifSegment(2, 59, 59)}, 72 * 150 / (59 * 2.54), 72 * 300 / (59 * 2.54)},
		{"jfif aspect only", [][]byte{jfifSegment(0, 1, 1)}, 36, 72},
		{"exif inch", [][]byte{exifSegment(0, true, 75, 2)}, 144, 288},
		{"exif cm", [][]byte{exifSegment(0, false, 59, 3)}, 72 * 150 / (59 * 2.54), 72 * 300 / (59 * 2.54)},
		{"jfif wins", [][]byte{jfifSegment(1, 150, 150), exifSegment(0, false, 75, 2)}, 72, 144},
		{"exif rotated", [][]byte{exifSegment(6, false, 75, 2)}, 288, 144},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info, err := parseJPEG(jpegTWithSegments(base, tc.segs...))
			if err != nil {
				t.Fatal(err)
			}
			w, h, pl := jpegLayout(info, JPEGOptions{})
			if jpegTAbs(w-tc.w) > 1e-9 || jpegTAbs(h-tc.h) > 1e-9 {
				t.Errorf("page = %gx%g, want %gx%g", w, h, tc.w, tc.h)
			}
			if jpegTAbs(pl.W) != w || jpegTAbs(pl.H) != h {
				t.Errorf("placement %+v doesn't fill the %gx%g page", pl, w, h)
			}
		})
	}
}

func jpegTAbs(f float64) float64 {
	if f < 0 {
		return -f
	}
	return f
}

func TestJPEGLayoutLimits(t *testing.T) {
	// 60000×20 px at 1 dpi would be 4.3 million points wide.
	info := &jpegInfo{sof: 0xC0, precision: 8, width: 60000, height: 20, components: 3, orientation: 1, xdpi: 1, ydpi: 1}
	w, h, _ := jpegLayout(info, JPEGOptions{})
	if w > pdfMaxPageSize || h > pdfMaxPageSize || w < pdfMinPageSize || h < pdfMinPageSize {
		t.Errorf("page %gx%g outside PDF limits", w, h)
	}
	info = &jpegInfo{sof: 0xC0, precision: 8, width: 1, height: 1, components: 3, orientation: 1}
	if w, h, _ := jpegLayout(info, JPEGOptions{}); w < pdfMinPageSize || h < pdfMinPageSize {
		t.Errorf("page %gx%g below PDF minimum", w, h)
	}
}

// patchSOF rewrites the SOF marker and precision of an image/jpeg output.
func jpegTPatchSOF(t *testing.T, jpg []byte, marker, precision byte) []byte {
	t.Helper()
	out := append([]byte{}, jpg...)
	i := bytes.Index(out, []byte{0xFF, 0xC0})
	if i < 0 {
		t.Fatal("no SOF0")
	}
	out[i+1] = marker
	out[i+4] = precision
	return out
}

func TestConvertJPEGNotViewable(t *testing.T) {
	good := encodeJPEG(t, jpegTStoredImage(1, 32, 32))
	for name, data := range map[string][]byte{
		"empty":        nil,
		"garbage":      []byte("hello, world"),
		"soi only":     {0xFF, 0xD8, 0xFF},
		"no sof":       append([]byte{0xFF, 0xD8}, jpegTSegment(0xDA, []byte{1, 1, 0, 0, 63, 0})...),
		"truncated":    good[:len(good)/2],
		"12-bit":       jpegTPatchSOF(t, good, 0xC1, 12),
		"arithmetic":   jpegTPatchSOF(t, good, 0xC9, 8),
		"lossless":     jpegTPatchSOF(t, good, 0xC3, 8),
		"hierarchical": jpegTPatchSOF(t, good, 0xC5, 8),
		"bad length":   {0xFF, 0xD8, 0xFF, 0xE0, 0xFF, 0xFF, 0},
	} {
		t.Run(name, func(t *testing.T) {
			var buf bytes.Buffer
			_, err := ConvertJPEG(context.Background(), bytes.NewReader(data), &buf, JPEGOptions{})
			if !errors.Is(err, ErrNotViewable) {
				t.Errorf("err = %v, want ErrNotViewable", err)
			}
		})
	}
}

func TestConvertJPEGCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := ConvertJPEG(ctx, bytes.NewReader(encodeJPEG(t, jpegTStoredImage(1, 8, 8))), &bytes.Buffer{}, JPEGOptions{})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
}

// jpegFixtures are the files in testdata/jpeg, regenerated with
// go test ./internal/convert -run TestJPEGFixtures -update-jpeg-fixtures.
// Names starting with "bad-" must fail with ErrNotViewable. The progressive-*,
// restart-markers, subsampling-3x1, rgb-no-transform and bad-arithmetic-real
// fixtures were made from these with libjpeg-turbo's jpegtran/cjpeg (which
// image/jpeg can't write) and aren't regenerated. Every fixture except the
// gray one shows the upright quadrant image at 120×80 px.
func jpegFixtures(t *testing.T) map[string][]byte {
	good := encodeJPEG(t, jpegTStoredImage(1, 120, 80))
	g := image.NewGray(image.Rect(0, 0, 120, 80))
	for i := range g.Pix {
		g.Pix[i] = byte(i % 251)
	}
	fx := map[string][]byte{
		"baseline-rgb.jpg":   jpegTWithSegments(good, jfifSegment(1, 72, 72)),
		"baseline-gray.jpg":  encodeJPEG(t, g),
		"cmyk-adobe.jpg":     cmykJPEG(t, jpegTStoredImage(1, 120, 80)),
		"bad-12bit.jpg":      jpegTPatchSOF(t, good, 0xC1, 12),
		"bad-arithmetic.jpg": jpegTPatchSOF(t, good, 0xC9, 8),
		"bad-truncated.jpg":  good[:len(good)/2],
	}
	for o := 2; o <= 8; o++ {
		fx[fmt.Sprintf("exif-orientation-%d.jpg", o)] = jpegTWithSegments(encodeJPEG(t, jpegTStoredImage(o, 120, 80)),
			jfifSegment(1, 72, 72), exifSegment(o, o%2 == 0, 0, 0))
	}
	return fx
}

func TestJPEGFixtures(t *testing.T) {
	dir := filepath.Join("..", "..", "testdata", "jpeg")
	if *updateJPEGFixtures {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for name, data := range jpegFixtures(t) {
			if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*.jpg"))
	if len(files) == 0 {
		t.Skip("no fixtures")
	}
	for _, f := range files {
		name := filepath.Base(f)
		t.Run(name, func(t *testing.T) {
			data, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			if strings.HasPrefix(name, "bad-") {
				_, err := ConvertJPEG(context.Background(), bytes.NewReader(data), &bytes.Buffer{}, JPEGOptions{})
				if !errors.Is(err, ErrNotViewable) {
					t.Errorf("err = %v, want ErrNotViewable", err)
				}
				return
			}
			path := convertJPEGChecked(t, data, JPEGOptions{PageWidth: 595.28, PageHeight: 841.89})
			if name != "baseline-gray.jpg" {
				// 120×80 fitted to A4 width: 595.28 × 396.85 pt, centered.
				img := jpegTRender(t, path)
				jpegTExpectQuadrants(t, img, 0, 222, 595, 397, name)
			}
		})
	}
}
