package convert

import (
	"bufio"
	"fmt"
	"io"
)

// PWG raster (PWG 5102.4) stream layout:
//
//	file header: "RaS2"
//	page header, 1796 bytes: a big-endian cups_page_header2_t
//	then cupsHeight lines in the shared PackBits-style encoding (see
//	decodeRasterPage).
//
// Only the fields needed to rebuild the image are read; the offsets are
// those of cups_page_header2_t.
type pwgFormat struct{}

const (
	pwgPageHeaderLen = 1796

	pwgOffHWResolution  = 276 // [2]uint32, x then y
	pwgOffWidth         = 372 // cupsWidth
	pwgOffHeight        = 376 // cupsHeight
	pwgOffBitsPerColor  = 384 // cupsBitsPerColor
	pwgOffBitsPerPixel  = 388 // cupsBitsPerPixel
	pwgOffBytesPerLine  = 392 // cupsBytesPerLine
	pwgOffColorOrder    = 396 // cupsColorOrder, 0 = chunked
	pwgOffColorSpace    = 400 // cupsColorSpace
	pwgOffNumColors     = 420 // cupsNumColors
	pwgColorOrderChunky = 0
)

func (pwgFormat) fileHeader(br *bufio.Reader) error {
	var h [4]byte
	if _, err := io.ReadFull(br, h[:]); err != nil {
		return err
	}
	if string(h[:]) != "RaS2" {
		return fmt.Errorf("not a PWG raster stream (bad magic)")
	}
	return nil
}

func (pwgFormat) pageHeader(br *bufio.Reader) (*rasterPage, error) {
	var h [pwgPageHeaderLen]byte
	n, err := io.ReadFull(br, h[:])
	if err == io.EOF && n == 0 {
		return nil, io.EOF
	}
	if err != nil {
		return nil, io.ErrUnexpectedEOF
	}
	u := func(off int) int { return be32(h[off : off+4]) }
	pg := &rasterPage{
		width:        u(pwgOffWidth),
		height:       u(pwgOffHeight),
		dpiX:         u(pwgOffHWResolution),
		dpiY:         u(pwgOffHWResolution + 4),
		bitsPerColor: u(pwgOffBitsPerColor),
	}
	cs := u(pwgOffColorSpace)
	if !pg.colorModel(cs) {
		return nil, fmt.Errorf("unsupported color space %d", cs)
	}
	if order := u(pwgOffColorOrder); order != pwgColorOrderChunky {
		return nil, fmt.Errorf("unsupported color order %d", order)
	}
	if nc := u(pwgOffNumColors); nc != 0 && nc != pg.numColors {
		return nil, fmt.Errorf("color space %d with %d colors", cs, nc)
	}
	if bpp := u(pwgOffBitsPerPixel); bpp != pg.bitsPerPixel() {
		return nil, fmt.Errorf("unsupported %d bits per pixel with %d bits per color", bpp, pg.bitsPerColor)
	}
	// Check the dimensions before computing the line size, so it can't
	// overflow.
	if err := pg.validate(); err != nil {
		return nil, err
	}
	if bpl := u(pwgOffBytesPerLine); bpl != pg.bytesPerLine() {
		return nil, fmt.Errorf("bytes per line %d, expected %d", bpl, pg.bytesPerLine())
	}
	return pg, nil
}
