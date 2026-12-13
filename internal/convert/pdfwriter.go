package convert

import (
	"bufio"
	"fmt"
	"io"
	"strings"
	"time"
)

// Image is an already-encoded image to place on a PDF page.
type Image struct {
	Width, Height    int    // pixels
	ColorSpace       string // DeviceRGB, DeviceGray or DeviceCMYK
	BitsPerComponent int    // usually 8
	Filter           string // FlateDecode (zlib data) or DCTDecode (JPEG data)
	// Decode is the optional /Decode array, e.g. [1 0 1 0 1 0 1 0] for
	// inverted (Adobe) CMYK JPEGs.
	Decode []float64
	// DecodeParms is an optional raw /DecodeParms dictionary,
	// e.g. "<< /Predictor 15 /Colors 3 /Columns 2480 >>".
	DecodeParms string
	Data        []byte
}

// Placement positions an image on a page, in PDF points (1/72 in), origin
// bottom-left. Rotate is the clockwise rotation of the image itself in
// degrees (0, 90, 180 or 270), applied around the placement box: the box is
// the area the rotated image occupies.
type Placement struct {
	X, Y, W, H float64
	Rotate     int
}

// PDFWriter writes a PDF 1.7 file made of image pages (PRD F-H7). Pages are
// written as they are added, so memory stays bounded to one page.
type PDFWriter struct {
	w       *bufio.Writer
	pos     int64
	offsets map[int]int64
	nextObj int
	pages   []int
	title   string
	err     error
}

const (
	objCatalog = 1
	objPages   = 2
	objInfo    = 3
)

// NewPDFWriter starts a PDF. title goes into the document info dictionary.
func NewPDFWriter(w io.Writer, title string) *PDFWriter {
	p := &PDFWriter{w: bufio.NewWriterSize(w, 64<<10), offsets: map[int]int64{}, nextObj: 4, title: title}
	p.printf("%%PDF-1.7\n%%\xe2\xe3\xcf\xd3\n")
	return p
}

func (p *PDFWriter) printf(format string, args ...any) {
	if p.err != nil {
		return
	}
	n, err := fmt.Fprintf(p.w, format, args...)
	p.pos += int64(n)
	p.err = err
}

func (p *PDFWriter) write(b []byte) {
	if p.err != nil {
		return
	}
	n, err := p.w.Write(b)
	p.pos += int64(n)
	p.err = err
}

func (p *PDFWriter) begin(obj int) {
	p.offsets[obj] = p.pos
	p.printf("%d 0 obj\n", obj)
}

func (p *PDFWriter) alloc() int {
	n := p.nextObj
	p.nextObj++
	return n
}

// Pages returns how many pages were added.
func (p *PDFWriter) Pages() int { return len(p.pages) }

// AddImagePage adds a page of pageW × pageH points showing img at pl.
func (p *PDFWriter) AddImagePage(pageW, pageH float64, img Image, pl Placement) error {
	if img.Width <= 0 || img.Height <= 0 || pageW <= 0 || pageH <= 0 {
		return fmt.Errorf("pdf: invalid page or image size")
	}
	if img.BitsPerComponent == 0 {
		img.BitsPerComponent = 8
	}
	imgObj, contentObj, pageObj := p.alloc(), p.alloc(), p.alloc()

	p.begin(imgObj)
	p.printf("<< /Type /XObject /Subtype /Image /Width %d /Height %d /ColorSpace /%s /BitsPerComponent %d /Filter /%s",
		img.Width, img.Height, img.ColorSpace, img.BitsPerComponent, img.Filter)
	if len(img.Decode) > 0 {
		p.printf(" /Decode [%s]", floats(img.Decode))
	}
	if img.DecodeParms != "" {
		p.printf(" /DecodeParms %s", img.DecodeParms)
	}
	p.printf(" /Length %d >>\nstream\n", len(img.Data))
	p.write(img.Data)
	p.printf("\nendstream\nendobj\n")

	content := fmt.Sprintf("q %s cm /Im0 Do Q\n", placementMatrix(pl))
	p.begin(contentObj)
	p.printf("<< /Length %d >>\nstream\n%sendstream\nendobj\n", len(content), content)

	p.begin(pageObj)
	p.printf("<< /Type /Page /Parent %d 0 R /MediaBox [0 0 %s %s] /Resources << /XObject << /Im0 %d 0 R >> >> /Contents %d 0 R >>\nendobj\n",
		objPages, num(pageW), num(pageH), imgObj, contentObj)
	p.pages = append(p.pages, pageObj)
	return p.err
}

// placementMatrix maps the unit square of the image to the placement box,
// rotated clockwise by pl.Rotate.
func placementMatrix(pl Placement) string {
	x, y, w, h := pl.X, pl.Y, pl.W, pl.H
	var a, b, c, d, e, f float64
	switch ((pl.Rotate % 360) + 360) % 360 {
	case 90:
		a, b, c, d, e, f = 0, -h, w, 0, x, y+h
	case 180:
		a, b, c, d, e, f = -w, 0, 0, -h, x+w, y+h
	case 270:
		a, b, c, d, e, f = 0, h, -w, 0, x+w, y
	default:
		a, b, c, d, e, f = w, 0, 0, h, x, y
	}
	return strings.Join([]string{num(a), num(b), num(c), num(d), num(e), num(f)}, " ")
}

// Close writes the page tree, catalog, info dictionary, xref and trailer.
func (p *PDFWriter) Close() error {
	if p.err != nil {
		return p.err
	}
	if len(p.pages) == 0 {
		return fmt.Errorf("pdf: no pages")
	}
	p.begin(objPages)
	p.printf("<< /Type /Pages /Count %d /Kids [", len(p.pages))
	for i, obj := range p.pages {
		if i > 0 {
			p.printf(" ")
		}
		p.printf("%d 0 R", obj)
	}
	p.printf("] >>\nendobj\n")

	p.begin(objCatalog)
	p.printf("<< /Type /Catalog /Pages %d 0 R >>\nendobj\n", objPages)

	p.begin(objInfo)
	p.printf("<< /Title %s /Producer %s /CreationDate %s >>\nendobj\n",
		pdfString(p.title), pdfString("air-hole"), pdfString(time.Now().Format("D:20060102150405-07'00'")))

	xref := p.pos
	p.printf("xref\n0 %d\n0000000000 65535 f \n", p.nextObj)
	for obj := 1; obj < p.nextObj; obj++ {
		p.printf("%010d 00000 n \n", p.offsets[obj])
	}
	p.printf("trailer\n<< /Size %d /Root %d 0 R /Info %d 0 R >>\nstartxref\n%d\n%%%%EOF\n", p.nextObj, objCatalog, objInfo, xref)
	if p.err != nil {
		return p.err
	}
	return p.w.Flush()
}

func num(f float64) string {
	s := fmt.Sprintf("%.4f", f)
	s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	if s == "-0" || s == "" {
		return "0"
	}
	return s
}

func floats(fs []float64) string {
	parts := make([]string, len(fs))
	for i, f := range fs {
		parts[i] = num(f)
	}
	return strings.Join(parts, " ")
}

// pdfString encodes s as a PDF text string: UTF-16BE with BOM when it isn't
// plain ASCII.
func pdfString(s string) string {
	ascii := true
	for _, r := range s {
		if r > 0x7e || r < 0x20 {
			ascii = false
			break
		}
	}
	if ascii {
		r := strings.NewReplacer(`\`, `\\`, `(`, `\(`, `)`, `\)`)
		return "(" + r.Replace(s) + ")"
	}
	var b strings.Builder
	b.WriteString("<FEFF")
	for _, r := range s {
		if r >= 0x10000 {
			r -= 0x10000
			fmt.Fprintf(&b, "%04X%04X", 0xD800+(r>>10), 0xDC00+(r&0x3FF))
			continue
		}
		fmt.Fprintf(&b, "%04X", r)
	}
	b.WriteString(">")
	return b.String()
}
