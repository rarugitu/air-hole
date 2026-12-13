package convert

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
)

// URF (Apple raster) stream layout, as read by CUPS (cups/raster-stream.c):
//
//	file header: "UNIRAST\0", page count (BE uint32)
//	page header, 32 bytes:
//	  0      bits per pixel (8 = W8 gray, 24 = sRGB/RGB, 32 = CMYK, 16/48/64 = 16-bit)
//	  1      color space: 0 sGray, 1 sRGB, 2 CIELab, 3 AdobeRGB, 4 W (gray), 5 RGB, 6 CMYK
//	  2      duplex: 1 simplex, 2 long edge, 3 short edge (tumble)
//	  3      print quality: 3 draft, 4 normal, 5 high
//	  4..11  reserved (media position/type in some writers; ignored)
//	  12..15 width in pixels (BE uint32)
//	  16..19 height in pixels (BE uint32)
//	  20..23 resolution in dpi, same for x and y (BE uint32)
//	  24..31 reserved
//	then height lines in the shared PackBits-style encoding (see
//	decodeRasterPage).
//
// The page count in the file header is not trusted: pages are read until the
// stream ends, as CUPS does.
type urfFormat struct{}

const urfPageHeaderLen = 32

// urfColorSpaces maps the URF color space byte to a CUPS color space.
var urfColorSpaces = [...]int{
	0: 18, // sGray -> CUPS_CSPACE_SW
	1: 19, // sRGB -> CUPS_CSPACE_SRGB
	2: -1, // CIELab: unsupported
	3: 20, // AdobeRGB -> CUPS_CSPACE_ADOBERGB
	4: 0,  // W -> CUPS_CSPACE_W
	5: 1,  // RGB -> CUPS_CSPACE_RGB
	6: 6,  // CMYK -> CUPS_CSPACE_CMYK
}

func (urfFormat) fileHeader(br *bufio.Reader) error {
	var h [12]byte
	if _, err := io.ReadFull(br, h[:]); err != nil {
		return err
	}
	// Writers put a NUL after "UNIRAST"; only the name is checked.
	if !bytes.HasPrefix(h[:], []byte("UNIRAST")) {
		return fmt.Errorf("not a URF stream (bad magic)")
	}
	return nil
}

func (urfFormat) pageHeader(br *bufio.Reader) (*rasterPage, error) {
	var h [urfPageHeaderLen]byte
	n, err := io.ReadFull(br, h[:])
	if err == io.EOF && n == 0 {
		return nil, io.EOF
	}
	if err != nil {
		return nil, io.ErrUnexpectedEOF
	}
	bpp, cs := int(h[0]), int(h[1])
	if cs >= len(urfColorSpaces) || urfColorSpaces[cs] < 0 {
		return nil, fmt.Errorf("unsupported color space %d", cs)
	}
	pg := &rasterPage{
		width:  be32(h[12:16]),
		height: be32(h[16:20]),
		dpiX:   be32(h[20:24]),
	}
	pg.dpiY = pg.dpiX
	pg.colorModel(urfColorSpaces[cs])
	if bpp == 0 || bpp%pg.numColors != 0 {
		return nil, fmt.Errorf("unsupported %d bits per pixel for color space %d", bpp, cs)
	}
	pg.bitsPerColor = bpp / pg.numColors
	return pg, nil
}
