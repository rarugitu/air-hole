package convert

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"context"
	"errors"
	"fmt"
	"io"
)

// Limits on raster page headers. Headers come from the network, so they are
// bounded before anything is allocated (no allocation bombs).
var (
	maxRasterDim        = 32768     // pixels per side
	maxRasterPagePixels = 200 << 20 // pixels per page
	maxRasterDPI        = 10000
)

// PDF viewers (Acrobat in particular) only accept page sides between 3 and
// 14400 points (200 in).
const (
	minPagePoints = 3
	maxPagePoints = 14400
)

// rasterPage describes one decoded raster page, whatever the source format.
type rasterPage struct {
	width, height int // pixels
	dpiX, dpiY    int
	bitsPerColor  int // 1, 2, 4, 8 or 16
	numColors     int // 1, 3 or 4
	colorSpace    string
	decode        []float64 // /Decode array, for inverted (black) gray
	fill          byte      // value of a "fill rest of line" (128) run: white
}

func (p *rasterPage) bitsPerPixel() int { return p.bitsPerColor * p.numColors }

// unit is the size in bytes of the "pixel" that runs repeat or copy: CUPS
// uses (bitsPerPixel+7)/8.
func (p *rasterPage) unit() int { return (p.bitsPerPixel() + 7) / 8 }

func (p *rasterPage) bytesPerLine() int { return (p.width*p.bitsPerPixel() + 7) / 8 }

// colorModel fills numColors, colorSpace, decode and fill from a CUPS
// color space (cups_cspace_t). It returns false for unsupported spaces.
func (p *rasterPage) colorModel(cupsSpace int) bool {
	p.decode = nil
	p.fill = 0xFF
	switch cupsSpace {
	case 0, 18: // W, sW: luminance, 0 = black
		p.numColors, p.colorSpace = 1, "DeviceGray"
	case 3: // K: 0 = white
		p.numColors, p.colorSpace = 1, "DeviceGray"
		p.decode = []float64{1, 0}
		p.fill = 0x00
	case 1, 19, 20: // RGB, sRGB, AdobeRGB (shown as RGB)
		p.numColors, p.colorSpace = 3, "DeviceRGB"
	case 6: // CMYK
		p.numColors, p.colorSpace = 4, "DeviceCMYK"
		p.fill = 0x00
	default:
		return false
	}
	return true
}

// validate checks a page header against what we can convert and the limits.
func (p *rasterPage) validate() error {
	switch {
	case p.width <= 0 || p.height <= 0:
		return fmt.Errorf("empty page (%dx%d pixels)", p.width, p.height)
	case p.width > maxRasterDim || p.height > maxRasterDim || p.width*p.height > maxRasterPagePixels:
		return fmt.Errorf("page too large (%dx%d pixels)", p.width, p.height)
	case p.dpiX <= 0 || p.dpiY <= 0 || p.dpiX > maxRasterDPI || p.dpiY > maxRasterDPI:
		return fmt.Errorf("invalid resolution %dx%d dpi", p.dpiX, p.dpiY)
	}
	switch p.bitsPerColor {
	case 8, 16:
	case 1, 2, 4:
		if p.numColors != 1 {
			return fmt.Errorf("unsupported %d-bit color with %d colors", p.bitsPerColor, p.numColors)
		}
	default:
		return fmt.Errorf("unsupported %d bits per color", p.bitsPerColor)
	}
	w, h := p.pageSize()
	if w < minPagePoints || h < minPagePoints || w > maxPagePoints || h > maxPagePoints {
		return fmt.Errorf("unsupported page size %.1fx%.1f pt", w, h)
	}
	return nil
}

// pageSize is the physical page size in points.
func (p *rasterPage) pageSize() (w, h float64) {
	return float64(p.width) * 72 / float64(p.dpiX), float64(p.height) * 72 / float64(p.dpiY)
}

// rasterFormat reads the headers of one raster format.
type rasterFormat interface {
	// fileHeader reads and checks the stream header.
	fileHeader(br *bufio.Reader) error
	// pageHeader reads the next page header. It returns io.EOF when the
	// stream ends cleanly before a header.
	pageHeader(br *bufio.Reader) (*rasterPage, error)
}

func errNotViewable(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrNotViewable}, args...)...)
}

// ConvertRaster reads a URF or PWG raster stream (format is URF or
// PWGRaster) and writes a PDF with one page per raster page (PRD F-H3). The
// page size is pixels / dpi from each page header, and the image fills the
// page. It returns the number of pages. Malformed or empty input gives an
// error wrapping ErrNotViewable. Memory is bounded to about one compressed
// page.
func ConvertRaster(ctx context.Context, format string, r io.Reader, w io.Writer, title string) (pages int, err error) {
	var f rasterFormat
	switch format {
	case URF:
		f = &urfFormat{}
	case PWGRaster:
		f = &pwgFormat{}
	default:
		return 0, fmt.Errorf("convert: %q is not a raster format", format)
	}
	defer func() {
		// The stream comes from the network: never let a decoder bug take
		// the printer down.
		if rec := recover(); rec != nil {
			err = errNotViewable("%s: decoder failure: %v", Short(format), rec)
		}
	}()

	br := bufio.NewReaderSize(r, 64<<10)
	if err := f.fileHeader(br); err != nil {
		return 0, wrapRasterErr(format, 0, err)
	}
	pw := NewPDFWriter(w, title)
	var buf bytes.Buffer
	for n := 1; ; n++ {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		pg, err := f.pageHeader(br)
		if err == io.EOF {
			break
		}
		if err != nil {
			return 0, wrapRasterErr(format, n, err)
		}
		if err := pg.validate(); err != nil {
			return 0, wrapRasterErr(format, n, err)
		}
		buf.Reset()
		if err := decodeRasterPage(ctx, br, pg, &buf); err != nil {
			return 0, wrapRasterErr(format, n, err)
		}
		pageW, pageH := pg.pageSize()
		img := Image{
			Width:            pg.width,
			Height:           pg.height,
			ColorSpace:       pg.colorSpace,
			BitsPerComponent: pg.bitsPerColor,
			Filter:           "FlateDecode",
			Decode:           pg.decode,
			Data:             buf.Bytes(),
		}
		if err := pw.AddImagePage(pageW, pageH, img, Placement{W: pageW, H: pageH}); err != nil {
			return 0, err
		}
	}
	if pw.Pages() == 0 {
		return 0, errNotViewable("%s: no pages", Short(format))
	}
	if err := pw.Close(); err != nil {
		return 0, err
	}
	return pw.Pages(), nil
}

// wrapRasterErr makes decoding errors wrap ErrNotViewable and leaves context
// and already-wrapped errors alone.
func wrapRasterErr(format string, page int, err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrNotViewable) {
		return err
	}
	if err == io.EOF || err == io.ErrUnexpectedEOF {
		err = errors.New("unexpected end of data (truncated?)")
	}
	if page == 0 {
		return errNotViewable("%s: %v", Short(format), err)
	}
	return errNotViewable("%s page %d: %v", Short(format), page, err)
}

// decodeRasterPage decodes the compressed lines of one page and writes them
// zlib-compressed to out.
//
// Both URF and PWG raster use the same line encoding (CUPS
// cups_raster_read): each line starts with a line-repeat byte (the line is
// used byte+1 times), then runs until the line is full. A run byte n of
// 0..127 repeats the next pixel n+1 times; 129..255 copies 257-n literal
// pixels; 128 fills the rest of the line with white. Runs longer than the
// rest of the line are clipped, as CUPS does.
func decodeRasterPage(ctx context.Context, br *bufio.Reader, pg *rasterPage, out io.Writer) error {
	zw, err := zlib.NewWriterLevel(out, zlib.BestSpeed)
	if err != nil {
		return err
	}
	line := make([]byte, pg.bytesPerLine())
	unit := pg.unit()
	for y := 0; y < pg.height; {
		if y&63 == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		rep, err := br.ReadByte()
		if err != nil {
			return err
		}
		if err := decodeRasterLine(br, line, unit, pg.fill); err != nil {
			return err
		}
		for n := int(rep) + 1; n > 0 && y < pg.height; n-- {
			if _, err := zw.Write(line); err != nil {
				return err
			}
			y++
		}
	}
	return zw.Close()
}

func decodeRasterLine(br *bufio.Reader, line []byte, unit int, fill byte) error {
	for pos := 0; pos < len(line); {
		c, err := br.ReadByte()
		if err != nil {
			return err
		}
		rest := len(line) - pos
		switch {
		case c == 128:
			for i := pos; i < len(line); i++ {
				line[i] = fill
			}
			pos = len(line)
		case c > 128:
			n := min((257-int(c))*unit, rest)
			if _, err := io.ReadFull(br, line[pos:pos+n]); err != nil {
				return err
			}
			pos += n
		default:
			n := min((int(c)+1)*unit, rest)
			px := min(unit, n)
			if _, err := io.ReadFull(br, line[pos:pos+px]); err != nil {
				return err
			}
			for i := px; i < n; i += px {
				copy(line[pos+i:pos+n], line[pos:pos+px])
			}
			pos += n
		}
	}
	return nil
}

func be32(b []byte) int {
	return int(uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3]))
}
