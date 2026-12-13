package convert

import (
	"bytes"
	"compress/zlib"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func flateRGB(t *testing.T, w, h int) []byte {
	t.Helper()
	raw := make([]byte, w*h*3)
	for i := range raw {
		raw[i] = byte(i * 7)
	}
	var buf bytes.Buffer
	zw := zlib.NewWriter(&buf)
	zw.Write(raw)
	zw.Close()
	return buf.Bytes()
}

func TestPDFWriter(t *testing.T) {
	var buf bytes.Buffer
	pw := NewPDFWriter(&buf, "Zażółć – test")
	img := Image{Width: 40, Height: 30, ColorSpace: "DeviceRGB", Filter: "FlateDecode", Data: flateRGB(t, 40, 30)}
	for _, rot := range []int{0, 90, 180, 270} {
		if err := pw.AddImagePage(595, 842, img, Placement{X: 10, Y: 20, W: 300, H: 200, Rotate: rot}); err != nil {
			t.Fatal(err)
		}
	}
	if err := pw.Close(); err != nil {
		t.Fatal(err)
	}
	res, err := CheckPDF(context.Background(), bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatalf("written PDF fails the viewability check: %v", err)
	}
	if res.Pages != 4 || res.Warning != "" {
		t.Errorf("pages = %d, warning = %q", res.Pages, res.Warning)
	}
	// External validators, when installed.
	path := filepath.Join(t.TempDir(), "out.pdf")
	os.WriteFile(path, buf.Bytes(), 0o644)
	if _, err := exec.LookPath("qpdf"); err == nil {
		if out, err := exec.Command("qpdf", "--check", path).CombinedOutput(); err != nil {
			t.Errorf("qpdf --check: %v\n%s", err, out)
		}
	}
	if _, err := exec.LookPath("pdftoppm"); err == nil {
		out, err := exec.Command("pdftoppm", "-r", "10", "-png", path, filepath.Join(t.TempDir(), "p")).CombinedOutput()
		if err != nil || len(out) > 0 {
			t.Errorf("pdftoppm: %v\n%s", err, out)
		}
	}
}

func TestPDFWriterNoPages(t *testing.T) {
	if err := NewPDFWriter(&bytes.Buffer{}, "x").Close(); err == nil {
		t.Error("Close with no pages must fail")
	}
}

func TestPDFString(t *testing.T) {
	if got := pdfString(`a(b)\c`); got != `(a\(b\)\\c)` {
		t.Errorf("ascii: %s", got)
	}
	if got := pdfString("ż"); got != "<FEFF017C>" {
		t.Errorf("utf16: %s", got)
	}
}
