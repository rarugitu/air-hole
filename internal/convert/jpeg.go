package convert

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"math"
	"strings"
)

// JPEGOptions controls how a JPEG is printed as a page (PRD F-H4).
type JPEGOptions struct {
	// PageWidth, PageHeight are the page size in points. 0 = use the
	// image's own size at its dpi (300 dpi if unknown), as displayed
	// (after the EXIF orientation).
	PageWidth, PageHeight float64
	// Scaling is the IPP print-scaling value: "auto" (= fit), "fit",
	// "fill" or "none". "" means auto; unknown values are treated as fit.
	Scaling string
	// Title goes into the PDF document info dictionary.
	Title string
}

const (
	jpegDefaultDPI = 300
	// jpegMaxDecodePixels bounds the pixels decoded in memory, both to
	// validate a JPEG that is embedded as is and to re-encode one viewers
	// can't show (≈ 400 MB as RGBA).
	jpegMaxDecodePixels = 100_000_000
	// pdfMaxPageSize and pdfMinPageSize are Acrobat's page size limits in
	// points (200 in and 3 units).
	pdfMaxPageSize = 14400
	pdfMinPageSize = 3
)

// ConvertJPEG reads one JPEG and writes a one-page PDF. The image is placed
// on the page according to opt.Scaling, its EXIF orientation is applied, and
// it is embedded as is (DCTDecode) when standard viewers can display it,
// otherwise decoded and re-encoded. Input that can't be made viewable gives
// an error wrapping ErrNotViewable.
func ConvertJPEG(ctx context.Context, r io.Reader, w io.Writer, opt JPEGOptions) (pages int, err error) {
	defer func() {
		// The JPEG comes from the network: never let a bug take the
		// printer down.
		if rec := recover(); rec != nil {
			pages, err = 0, fmt.Errorf("%w: JPEG conversion failure: %v", ErrNotViewable, rec)
		}
	}()
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	data, err := io.ReadAll(r)
	if err != nil {
		return 0, err
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	info, err := parseJPEG(data)
	if err != nil {
		return 0, fmt.Errorf("%w: JPEG: %v", ErrNotViewable, err)
	}
	img, err := jpegImage(ctx, data, info)
	if err != nil {
		return 0, err
	}
	pageW, pageH, pl := jpegLayout(info, opt)
	pw := NewPDFWriter(w, opt.Title)
	if err := pw.AddImagePage(pageW, pageH, img, pl); err != nil {
		return 0, err
	}
	if err := pw.Close(); err != nil {
		return 0, err
	}
	return 1, nil
}

// jpegInfo is what parseJPEG learns from the JPEG markers.
type jpegInfo struct {
	sof           byte // SOFn marker (0xC0…0xCF)
	precision     int  // bits per sample
	width, height int
	components    int
	// adobe is set when an Adobe APP14 segment is present; transform is
	// its color transform (0 = none/CMYK, 1 = YCbCr, 2 = YCCK).
	adobe          bool
	adobeTransform int
	orientation    int     // EXIF orientation 1…8
	xdpi, ydpi     float64 // 0 when unknown
	// strip are the [start, end) byte ranges of APP1 (EXIF/XMP) segments,
	// dropped from the embedded copy: PDF viewers ignore them, and they may
	// carry private data such as GPS position.
	strip [][2]int
}

// passthrough reports whether standard PDF viewers display the JPEG when
// embedded as is: baseline or progressive Huffman, 8 bit, gray/RGB/CMYK.
func (j *jpegInfo) passthrough() bool {
	switch j.sof {
	case 0xC0, 0xC1, 0xC2:
	default:
		return false
	}
	return j.precision == 8 && j.width > 0 && j.height > 0 &&
		(j.components == 1 || j.components == 3 || j.components == 4)
}

// parseJPEG walks the markers up to the first SOS.
func parseJPEG(data []byte) (*jpegInfo, error) {
	if len(data) < 4 || data[0] != 0xFF || data[1] != 0xD8 {
		return nil, errors.New("missing SOI marker")
	}
	info := &jpegInfo{orientation: 1}
	var jfifUnits int
	var jfifX, jfifY float64
	var exifX, exifY float64
	exifUnit := 2 // inches, the EXIF default
	sawSOF := false
	i := 2
	for {
		// Skip anything up to the next marker (libjpeg tolerates
		// extraneous bytes), then fill bytes.
		for i < len(data) && data[i] != 0xFF {
			i++
		}
		for i < len(data) && data[i] == 0xFF {
			i++
		}
		if i >= len(data) {
			return nil, errors.New("no image data (SOS marker missing)")
		}
		start := i - 1
		m := data[i]
		i++
		switch {
		case m == 0x00:
			continue // stuffed byte, not a marker
		case m == 0x01 || (m >= 0xD0 && m <= 0xD7):
			continue // TEM, RSTn: no length
		case m == 0xD8:
			return nil, errors.New("unexpected SOI marker")
		case m == 0xD9:
			return nil, errors.New("EOI before image data")
		}
		if i+2 > len(data) {
			return nil, errors.New("truncated marker segment")
		}
		n := int(binary.BigEndian.Uint16(data[i:]))
		if n < 2 || i+n > len(data) {
			return nil, errors.New("bad marker segment length")
		}
		seg := data[i+2 : i+n]
		end := i + n
		i = end
		switch {
		case m == 0xDA: // SOS
			if !sawSOF {
				return nil, errors.New("SOS before SOF")
			}
			info.applyDPI(jfifUnits, jfifX, jfifY, exifUnit, exifX, exifY)
			return info, nil
		case m >= 0xC0 && m <= 0xCF && m != 0xC4 && m != 0xC8 && m != 0xCC: // SOFn
			if sawSOF {
				return nil, errors.New("multiple SOF markers")
			}
			sawSOF = true
			if len(seg) < 6 {
				return nil, errors.New("short SOF segment")
			}
			info.sof = m
			info.precision = int(seg[0])
			info.height = int(binary.BigEndian.Uint16(seg[1:]))
			info.width = int(binary.BigEndian.Uint16(seg[3:]))
			info.components = int(seg[5])
			if len(seg) < 6+3*info.components {
				return nil, errors.New("short SOF segment")
			}
		case m == 0xE0: // APP0
			if len(seg) >= 12 && bytes.HasPrefix(seg, []byte("JFIF\x00")) {
				jfifUnits = int(seg[7])
				jfifX = float64(binary.BigEndian.Uint16(seg[8:]))
				jfifY = float64(binary.BigEndian.Uint16(seg[10:]))
			}
		case m == 0xE1: // APP1
			if bytes.HasPrefix(seg, []byte("Exif\x00\x00")) {
				o, unit, x, y := parseEXIF(seg[6:])
				if o >= 1 && o <= 8 {
					info.orientation = o
				}
				if unit != 0 {
					exifUnit = unit
				}
				exifX, exifY = x, y
			}
			info.strip = append(info.strip, [2]int{start, end})
		case m == 0xEE: // APP14
			if len(seg) >= 12 && bytes.HasPrefix(seg, []byte("Adobe")) {
				info.adobe = true
				info.adobeTransform = int(seg[11])
			}
		}
	}
}

// applyDPI sets the resolution: JFIF density when it has units, otherwise
// EXIF resolution. Implausible values count as unknown.
func (j *jpegInfo) applyDPI(jfifUnits int, jfifX, jfifY float64, exifUnit int, exifX, exifY float64) {
	toDPI := func(v float64, cm bool) float64 {
		if cm {
			v *= 2.54
		}
		if math.IsNaN(v) || v < 1 || v > 100000 {
			return 0
		}
		return v
	}
	if jfifUnits == 1 || jfifUnits == 2 {
		j.xdpi, j.ydpi = toDPI(jfifX, jfifUnits == 2), toDPI(jfifY, jfifUnits == 2)
	}
	if (j.xdpi == 0 || j.ydpi == 0) && (exifUnit == 2 || exifUnit == 3) {
		j.xdpi, j.ydpi = toDPI(exifX, exifUnit == 3), toDPI(exifY, exifUnit == 3)
	}
	if j.xdpi == 0 || j.ydpi == 0 {
		j.xdpi, j.ydpi = 0, 0
	}
}

// parseEXIF reads IFD0 of a TIFF-structured EXIF block: orientation
// (0x0112), resolution unit (0x0128) and X/Y resolution (0x011A/0x011B).
// Zero values mean absent or malformed.
func parseEXIF(t []byte) (orientation, unit int, xres, yres float64) {
	if len(t) < 8 {
		return
	}
	var bo binary.ByteOrder
	switch string(t[:4]) {
	case "II*\x00":
		bo = binary.LittleEndian
	case "MM\x00*":
		bo = binary.BigEndian
	default:
		return
	}
	ifd := int64(bo.Uint32(t[4:]))
	if ifd < 8 || ifd+2 > int64(len(t)) {
		return
	}
	count := int(bo.Uint16(t[ifd:]))
	rational := func(off uint32) float64 {
		o := int64(off)
		if o+8 > int64(len(t)) {
			return 0
		}
		num, den := bo.Uint32(t[o:]), bo.Uint32(t[o+4:])
		if den == 0 {
			return 0
		}
		return float64(num) / float64(den)
	}
	short := func(e []byte) int {
		switch bo.Uint16(e[2:]) {
		case 3: // SHORT
			return int(bo.Uint16(e[8:]))
		case 4: // LONG
			return int(bo.Uint32(e[8:]))
		}
		return 0
	}
	for k := 0; k < count; k++ {
		p := ifd + 2 + int64(k)*12
		if p+12 > int64(len(t)) {
			break
		}
		e := t[p : p+12]
		switch bo.Uint16(e) {
		case 0x0112:
			orientation = short(e)
		case 0x0128:
			unit = short(e)
		case 0x011A:
			if bo.Uint16(e[2:]) == 5 {
				xres = rational(bo.Uint32(e[8:]))
			}
		case 0x011B:
			if bo.Uint16(e[2:]) == 5 {
				yres = rational(bo.Uint32(e[8:]))
			}
		}
	}
	return
}

// jpegImage returns the image to embed: the JPEG itself when viewers can
// display it, otherwise a re-encoded baseline JPEG.
func jpegImage(ctx context.Context, data []byte, info *jpegInfo) (Image, error) {
	pixels := int64(info.width) * int64(info.height)
	if info.passthrough() {
		// Decode once to make sure the image data is sound: viewers show
		// a corrupt JPEG with errors or not at all. Features the standard
		// library doesn't implement (e.g. rare subsampling ratios) are
		// trusted to the viewers.
		if pixels <= jpegMaxDecodePixels {
			if _, err := jpeg.Decode(bytes.NewReader(data)); err != nil {
				var unsupported jpeg.UnsupportedError
				if !errors.As(err, &unsupported) {
					return Image{}, fmt.Errorf("%w: JPEG: %v", ErrNotViewable, err)
				}
			}
			if err := ctx.Err(); err != nil {
				return Image{}, err
			}
		}
		img := Image{
			Width: info.width, Height: info.height, BitsPerComponent: 8,
			Filter: "DCTDecode", Data: stripRanges(data, info.strip),
		}
		switch info.components {
		case 1:
			img.ColorSpace = "DeviceGray"
		case 3:
			img.ColorSpace = "DeviceRGB"
		case 4:
			img.ColorSpace = "DeviceCMYK"
			if info.adobe {
				// Adobe (Photoshop) CMYK JPEGs store inverted values.
				img.Decode = []float64{1, 0, 1, 0, 1, 0, 1, 0}
			}
		}
		return img, nil
	}

	// Not displayable as is: decode and re-encode as baseline JPEG.
	if pixels <= 0 || pixels > jpegMaxDecodePixels {
		return Image{}, fmt.Errorf("%w: JPEG: unsupported variant (SOF %#x, %d bit, %d components, %dx%d)",
			ErrNotViewable, info.sof, info.precision, info.components, info.width, info.height)
	}
	dec, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		return Image{}, fmt.Errorf("%w: JPEG: unsupported variant (SOF %#x, %d bit, %d components): %v",
			ErrNotViewable, info.sof, info.precision, info.components, err)
	}
	if err := ctx.Err(); err != nil {
		return Image{}, err
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, dec, &jpeg.Options{Quality: 92}); err != nil {
		return Image{}, fmt.Errorf("%w: JPEG re-encode: %v", ErrNotViewable, err)
	}
	b := dec.Bounds()
	img := Image{
		Width: b.Dx(), Height: b.Dy(), BitsPerComponent: 8, ColorSpace: "DeviceRGB",
		Filter: "DCTDecode", Data: buf.Bytes(),
	}
	if _, ok := dec.(*image.Gray); ok {
		img.ColorSpace = "DeviceGray"
	}
	info.width, info.height = img.Width, img.Height
	return img, nil
}

// stripRanges returns data without the given sorted, disjoint ranges.
func stripRanges(data []byte, ranges [][2]int) []byte {
	if len(ranges) == 0 {
		return data
	}
	out := make([]byte, 0, len(data))
	prev := 0
	for _, r := range ranges {
		out = append(out, data[prev:r[0]]...)
		prev = r[1]
	}
	return append(out, data[prev:]...)
}

// jpegLayout computes the page size and the image placement: scaled per
// print-scaling, centered, and oriented per EXIF so the image is upright.
func jpegLayout(info *jpegInfo, opt JPEGOptions) (pageW, pageH float64, pl Placement) {
	xdpi, ydpi := info.xdpi, info.ydpi
	if xdpi <= 0 || ydpi <= 0 {
		xdpi, ydpi = jpegDefaultDPI, jpegDefaultDPI
	}
	// Natural size of the displayed (upright) image, in points.
	dw, dh := float64(info.width)*72/xdpi, float64(info.height)*72/ydpi
	if info.orientation >= 5 {
		dw, dh = dh, dw
	}

	var x, y, bw, bh float64
	if opt.PageWidth <= 0 || opt.PageHeight <= 0 {
		// The page is the image, kept within PDF page size limits.
		s := 1.0
		if mx := math.Max(dw, dh); mx > pdfMaxPageSize {
			s = pdfMaxPageSize / mx
		} else if mn := math.Min(dw, dh); mn < pdfMinPageSize {
			s = math.Min(pdfMinPageSize/mn, pdfMaxPageSize/mx)
		}
		bw, bh = math.Min(dw*s, pdfMaxPageSize), math.Min(dh*s, pdfMaxPageSize)
		pageW, pageH = math.Max(bw, pdfMinPageSize), math.Max(bh, pdfMinPageSize)
	} else {
		pageW, pageH = opt.PageWidth, opt.PageHeight
		switch strings.ToLower(opt.Scaling) {
		case "none":
			bw, bh = dw, dh
		case "fill":
			// Covers the page; the overflow lies outside the MediaBox
			// and is cropped by viewers.
			s := math.Max(pageW/dw, pageH/dh)
			bw, bh = dw*s, dh*s
		default: // "", auto, fit, auto-fit
			s := math.Min(pageW/dw, pageH/dh)
			bw, bh = dw*s, dh*s
		}
	}
	x, y = (pageW-bw)/2, (pageH-bh)/2

	// Map EXIF orientation to the writer's clockwise rotation; mirrored
	// orientations flip the box with a negative width or height.
	switch info.orientation {
	case 2: // mirrored horizontally
		pl = Placement{X: x + bw, Y: y, W: -bw, H: bh}
	case 3: // rotated 180°
		pl = Placement{X: x, Y: y, W: bw, H: bh, Rotate: 180}
	case 4: // mirrored vertically
		pl = Placement{X: x, Y: y + bh, W: bw, H: -bh}
	case 5: // transposed
		pl = Placement{X: x + bw, Y: y, W: -bw, H: bh, Rotate: 90}
	case 6: // needs 90° clockwise
		pl = Placement{X: x, Y: y, W: bw, H: bh, Rotate: 90}
	case 7: // transversed
		pl = Placement{X: x + bw, Y: y, W: -bw, H: bh, Rotate: 270}
	case 8: // needs 90° counter-clockwise
		pl = Placement{X: x, Y: y, W: bw, H: bh, Rotate: 270}
	default:
		pl = Placement{X: x, Y: y, W: bw, H: bh}
	}
	return pageW, pageH, pl
}
