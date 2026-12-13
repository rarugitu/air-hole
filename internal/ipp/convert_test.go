package ipp

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/OpenPrinting/goipp"
)

// pwgRaster builds a one-page white sRGB PWG raster of w×h pixels at 300 dpi.
func pwgRaster(w, h int) []byte {
	hdr := make([]byte, 1796)
	be := binary.BigEndian
	be.PutUint32(hdr[276:], 300)
	be.PutUint32(hdr[280:], 300)
	be.PutUint32(hdr[372:], uint32(w))
	be.PutUint32(hdr[376:], uint32(h))
	be.PutUint32(hdr[384:], 8)
	be.PutUint32(hdr[388:], 24)
	be.PutUint32(hdr[392:], uint32(w*3))
	be.PutUint32(hdr[400:], 19)
	be.PutUint32(hdr[420:], 3)
	var b bytes.Buffer
	b.WriteString("RaS2")
	b.Write(hdr)
	for y := 0; y < h; y++ { // one line per row: w identical white pixels
		b.WriteByte(0)
		for x := w; x > 0; x -= 128 {
			n := min(x, 128)
			b.Write([]byte{byte(n - 1), 0xff, 0x80, 0x20})
		}
	}
	return b.Bytes()
}

func testJPEG(t *testing.T) []byte {
	img := image.NewRGBA(image.Rect(0, 0, 60, 40))
	for y := 0; y < 40; y++ {
		for x := 0; x < 60; x++ {
			img.Set(x, y, color.RGBA{200, 30, 30, 255})
		}
	}
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, nil); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func pdfPageSize(t *testing.T, path string) string {
	out, err := exec.Command("pdfinfo", path).Output()
	if err != nil {
		t.Skip("pdfinfo not available")
	}
	for _, l := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(l, "Page size:") {
			return strings.TrimSpace(strings.TrimPrefix(l, "Page size:"))
		}
	}
	return ""
}

func TestJPEGPrintedOnJobMedia(t *testing.T) {
	p := newTestPrinter(t)
	m := p.req(goipp.OpPrintJob, strs("job-name", goipp.TagName, "photo.jpg"),
		strs("document-format", goipp.TagMimeType, "image/jpeg"))
	m.Job = goipp.Attributes{kw("media", "na_letter_8.5x11in"), kw("print-scaling", "fit")}
	resp := p.send(m, testJPEG(t))
	if status(resp) != goipp.StatusOk || jobAttr(resp, "job-state") != "9" {
		t.Fatalf("status %v state %s", status(resp), jobAttr(resp, "job-state"))
	}
	files := p.files()
	if len(files) != 1 || !strings.HasSuffix(files[0], "_photo.pdf") {
		t.Fatalf("files %v", files)
	}
	if got := pdfPageSize(t, filepath.Join(p.out, files[0])); !strings.HasPrefix(got, "612 x 792") {
		t.Errorf("page size = %q, want Letter", got)
	}
}

func TestJPEGCreateJobTicket(t *testing.T) {
	p := newTestPrinter(t)
	m := p.req(goipp.OpCreateJob)
	m.Job = goipp.Attributes{collections("media-col", goipp.Collection{
		collections("media-size", goipp.Collection{
			ints("x-dimension", goipp.TagInteger, 10160), ints("y-dimension", goipp.TagInteger, 15240),
		}),
	})}
	id := atoi(jobAttr(p.send(m, nil), "job-id"))
	resp := p.send(p.req(goipp.OpSendDocument, ints("job-id", goipp.TagInteger, id), boolean("last-document", true)), testJPEG(t))
	if status(resp) != goipp.StatusOk {
		t.Fatalf("status %v", status(resp))
	}
	if got := pdfPageSize(t, filepath.Join(p.out, p.files()[0])); !strings.HasPrefix(got, "288 x 432") {
		t.Errorf("page size = %q, want 4x6 in", got)
	}
}

func TestPWGRaster(t *testing.T) {
	p := newTestPrinter(t)
	resp := p.send(p.req(goipp.OpPrintJob, strs("document-format", goipp.TagMimeType, "image/pwg-raster")), pwgRaster(300, 600))
	if status(resp) != goipp.StatusOk {
		t.Fatalf("status %v: %v", status(resp), resp.Operation)
	}
	if got := pdfPageSize(t, filepath.Join(p.out, p.files()[0])); !strings.HasPrefix(got, "72 x 144") {
		t.Errorf("page size = %q, want 72 x 144 (1x2 in at 300 dpi)", got)
	}
	if !strings.Contains(p.log.String(), "PWG 1p") {
		t.Errorf("log: %s", p.log)
	}
}

func TestBrokenPDFIsRepaired(t *testing.T) {
	p := newTestPrinter(t)
	resp := p.send(p.req(goipp.OpPrintJob), fixture(t, "broken-bad-content.pdf"))
	if status(resp) != goipp.StatusOk || len(p.files()) != 1 {
		t.Fatalf("status %v files %v", status(resp), p.files())
	}
	if !strings.Contains(p.log.String(), "1 unreadable page left out") {
		t.Errorf("log: %s", p.log)
	}
	if _, err := exec.LookPath("pdftoppm"); err == nil {
		out, err := exec.Command("pdftoppm", "-r", "10", filepath.Join(p.out, p.files()[0]), filepath.Join(t.TempDir(), "x")).CombinedOutput()
		if err != nil || len(out) > 0 {
			t.Errorf("repaired PDF doesn't render cleanly: %v %s", err, out)
		}
	}
}

func TestPageRanges(t *testing.T) {
	p := newTestPrinter(t)
	m := p.req(goipp.OpPrintJob)
	m.Job = goipp.Attributes{goipp.MakeAttr("page-ranges", goipp.TagRange, goipp.Range{Lower: 2, Upper: 2})}
	resp := p.send(m, fixture(t, "valid.pdf"))
	if status(resp) != goipp.StatusOk {
		t.Fatalf("status %v", status(resp))
	}
	if !strings.Contains(p.log.String(), "PDF 1p") {
		t.Errorf("expected 1 page saved: %s", p.log)
	}
	m = p.req(goipp.OpPrintJob)
	m.Job = goipp.Attributes{goipp.MakeAttr("page-ranges", goipp.TagRange, goipp.Range{Lower: 5, Upper: 9})}
	if s := status(p.send(m, fixture(t, "valid.pdf"))); s != goipp.StatusErrorAttributesOrValues {
		t.Errorf("out-of-range page-ranges: %v", s)
	}
	if n := len(p.files()); n != 1 {
		t.Errorf("files = %d", n)
	}
}
