package convert

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
)

// fuzzRaster runs ConvertRaster on arbitrary input. It must never panic,
// and must either produce a PDF with at least one page or return an error.
func fuzzRaster(t *testing.T, format string, data []byte) {
	// Keep each run fast: the decoder is linear in the page size, and the
	// fuzzer quickly finds headers describing large pages.
	defer func(px int) { maxRasterPagePixels = px }(maxRasterPagePixels)
	maxRasterPagePixels = 1 << 16
	n, err := ConvertRaster(context.Background(), format, bytes.NewReader(data), io.Discard, "fuzz")
	if err != nil {
		if !errors.Is(err, ErrNotViewable) {
			t.Fatalf("error doesn't wrap ErrNotViewable: %v", err)
		}
		return
	}
	if n < 1 {
		t.Fatalf("no error but %d pages", n)
	}
}

func FuzzConvertURF(f *testing.F) {
	f.Add(encodeTestURF(makeRasterPage("rgb8", 40, 30, 72, 72, 0), makeRasterPage("gray8", 40, 30, 72, 72, 1)))
	f.Add(encodeTestURF(makeRasterPage("rgb16", 20, 20, 72, 72, 0)))
	f.Add(encodeTestURF(makeRasterPage("cmyk8", 20, 20, 72, 72, 0)))
	f.Add([]byte("UNIRAST\x00\x00\x00\x00\x00"))
	f.Fuzz(func(t *testing.T, data []byte) { fuzzRaster(t, URF, data) })
}

func FuzzConvertPWG(f *testing.F) {
	f.Add(encodeTestPWG(makeRasterPage("rgb8", 40, 30, 72, 72, 0), makeRasterPage("gray8", 40, 30, 72, 72, 1)))
	f.Add(encodeTestPWG(makeRasterPage("black1", 37, 30, 72, 72, 0)))
	f.Add(encodeTestPWG(makeRasterPage("black8", 20, 20, 72, 72, 0)))
	f.Add(encodeTestPWG(makeRasterPage("rgb16", 20, 20, 72, 72, 0)))
	f.Add([]byte("RaS2"))
	f.Fuzz(func(t *testing.T, data []byte) { fuzzRaster(t, PWGRaster, data) })
}
