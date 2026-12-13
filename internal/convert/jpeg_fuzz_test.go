package convert

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
)

func FuzzConvertJPEG(f *testing.F) {
	good := encodeJPEG(f, jpegTStoredImage(1, 24, 16))
	f.Add(good)
	f.Add(jpegTWithSegments(good, jfifSegment(1, 72, 72), exifSegment(6, true, 0, 0)))
	f.Add(jpegTWithSegments(good, exifSegment(5, false, 300, 2)))
	f.Add(cmykJPEG(f, jpegTStoredImage(1, 16, 16)))
	f.Add(good[:len(good)/2])
	f.Add([]byte{0xFF, 0xD8, 0xFF})
	f.Fuzz(func(t *testing.T, data []byte) {
		// Bound the work per input: huge declared sizes are rejected by
		// the decode limit, but keep fuzzing fast.
		info, err := parseJPEG(data)
		if err == nil && int64(info.width)*int64(info.height) > 1<<22 {
			t.Skip()
		}
		for _, opt := range []JPEGOptions{{}, {PageWidth: 595, PageHeight: 842, Scaling: "fill"}} {
			n, err := ConvertJPEG(context.Background(), bytes.NewReader(data), io.Discard, opt)
			if err != nil {
				if !errors.Is(err, ErrNotViewable) {
					t.Fatalf("unexpected error kind: %v", err)
				}
				continue
			}
			if n != 1 {
				t.Fatalf("pages = %d", n)
			}
		}
	})
}
