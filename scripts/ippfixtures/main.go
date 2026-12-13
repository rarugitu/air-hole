// Command ippfixtures creates the documents that CUPS ipptool test files
// (ipp-1.1.test, ipp-2.0.test, ipp-everywhere.test) print, next to copies of
// those test files. ipptool 2.4 refuses to parse a test file when any FILE it
// names is missing, even for tests that would be skipped, so every
// referenced file must exist:
//
//   - *.pdf: a copy of the PDF given with -pdf
//   - *.jpg: a generated JPEG (color or gray)
//   - pwg-raster-samples-<dpi>/<type>/<name>.pwg: a generated PWG raster
//     document when <dpi> and <type> are ones air-hole advertises, otherwise
//     an empty placeholder (those tests are skipped at run time)
//   - anything else: an empty placeholder (e.g. PostScript, which air-hole
//     doesn't advertise, so its tests are skipped)
//
// Usage: go run ./scripts/ippfixtures -pdf valid.pdf -o DIR file.test...
package main

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"flag"
	"image"
	"image/color"
	"image/jpeg"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/rarugitu/air-hole/internal/capability"
)

func main() {
	pdf := flag.String("pdf", "", "PDF to use for *.pdf documents")
	out := flag.String("o", ".", "output directory")
	flag.Parse()
	pdfData, err := os.ReadFile(*pdf)
	if err != nil {
		log.Fatal(err)
	}
	seen := map[string]bool{}
	for _, test := range flag.Args() {
		data, err := os.ReadFile(test)
		if err != nil {
			log.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(*out, filepath.Base(test)), data, 0o644); err != nil {
			log.Fatal(err)
		}
		sc := bufio.NewScanner(bytes.NewReader(data))
		for sc.Scan() {
			f := strings.Fields(sc.Text())
			if len(f) != 2 || f[0] != "FILE" || strings.HasPrefix(f[1], "$") || seen[f[1]] {
				continue
			}
			seen[f[1]] = true
			path := filepath.Join(*out, filepath.FromSlash(f[1]))
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				log.Fatal(err)
			}
			if err := os.WriteFile(path, document(f[1], pdfData), 0o644); err != nil {
				log.Fatal(err)
			}
		}
	}
}

func document(name string, pdf []byte) []byte {
	switch {
	case strings.HasSuffix(name, ".pdf"):
		return pdf
	case strings.HasSuffix(name, ".jpg"):
		return makeJPEG(strings.Contains(name, "gray"))
	case strings.HasSuffix(name, ".pwg"):
		return makePWG(name)
	}
	return nil
}

func makeJPEG(gray bool) []byte {
	const w, h = 600, 400
	var img image.Image
	if gray {
		g := image.NewGray(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				g.SetGray(x, y, color.Gray{uint8(x * 255 / w)})
			}
		}
		img = g
	} else {
		c := image.NewRGBA(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				c.SetRGBA(x, y, color.RGBA{uint8(x * 255 / w), uint8(y * 255 / h), 0x80, 0xff})
			}
		}
		img = c
	}
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: 85}); err != nil {
		log.Fatal(err)
	}
	return b.Bytes()
}

// makePWG returns a PWG raster document for a sample name like
// pwg-raster-samples-300dpi/srgb-8/document-a4-srgb-8-300dpi.pwg, or nil
// when air-hole doesn't advertise that resolution and type.
func makePWG(name string) []byte {
	parts := strings.Split(name, "/")
	if len(parts) != 3 || parts[0] != "pwg-raster-samples-"+strconv.Itoa(capability.Resolution)+"dpi" {
		return nil
	}
	typ := strings.ReplaceAll(parts[1], "-", "_")
	var colorSpace, colors int
	switch typ {
	case "srgb_8":
		colorSpace, colors = 19, 3
	case "sgray_8":
		colorSpace, colors = 18, 1
	default:
		return nil
	}
	supported := false
	for _, t := range capability.PWGRasterTypes {
		supported = supported || t == typ
	}
	if !supported {
		return nil
	}
	base := parts[2]
	wPt, hPt, sizeName := 595, 842, "iso_a4_210x297mm"
	switch {
	case strings.Contains(base, "letter"):
		wPt, hPt, sizeName = 612, 792, "na_letter_8.5x11in"
	case strings.Contains(base, "4x6"):
		wPt, hPt, sizeName = 288, 432, "na_index-4x6_4x6in"
	}
	pages := 1
	if strings.HasPrefix(base, "document-") {
		pages = 2
	}
	dpi := capability.Resolution
	width, height := wPt*dpi/72, hPt*dpi/72

	var b bytes.Buffer
	b.WriteString("RaS2")
	for p := 1; p <= pages; p++ {
		hdr := make([]byte, 1796)
		copy(hdr, "PwgRaster")
		put := func(off, v int) { binary.BigEndian.PutUint32(hdr[off:], uint32(v)) }
		put(276, dpi)
		put(280, dpi)
		put(340, 1) // NumCopies
		put(352, wPt)
		put(356, hPt)
		put(372, width)
		put(376, height)
		put(384, 8)
		put(388, 8*colors)
		put(392, width*colors)
		put(400, colorSpace)
		put(420, colors)
		put(452, pages)
		put(456, 1)
		put(460, 1)
		put(476, 0)
		copy(hdr[1732:], sizeName)
		b.Write(hdr)
		writePage(&b, width, height, colors, p)
	}
	return b.Bytes()
}

// writePage writes PWG-compressed image data: a white page with a coloured
// band whose position depends on the page number.
func writePage(b *bytes.Buffer, width, height, colors, page int) {
	white := bytes.Repeat([]byte{0xff}, colors)
	ink := []byte{0x20, 0x60, 0xc0}[:colors]
	if colors == 1 {
		ink = []byte{0x40}
	}
	top, bottom := height*page/8, height*page/8+height/10
	left, right := width/10, width-width/10
	run := func(px []byte, n int) {
		for n > 0 {
			c := min(n, 128)
			b.WriteByte(byte(c - 1))
			b.Write(px)
			n -= c
		}
	}
	line := func(band bool) {
		if band {
			run(white, left)
			run(ink, right-left)
			run(white, width-right)
		} else {
			run(white, width)
		}
	}
	rows := func(n int, band bool) {
		for n > 0 {
			c := min(n, 256)
			b.WriteByte(byte(c - 1))
			line(band)
			n -= c
		}
	}
	rows(top, false)
	rows(bottom-top, true)
	rows(height-bottom, false)
}
