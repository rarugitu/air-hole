package convert

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func readFixture(t testing.TB, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "testdata", "pdf", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestRepairPDF(t *testing.T) {
	cases := []struct {
		file    string
		pages   int // wanted page count on success
		dropped int // wanted dropped pages on success
		wantErr error
	}{
		// Content intact, xref/trailer missing: rebuilt in full.
		{"broken-no-xref.pdf", 2, 0, nil},
		// Every xref offset wrong: rebuilt in full.
		{"broken-bad-xref.pdf", 2, 0, nil},
		// Only %%EOF missing.
		{"broken-no-eof.pdf", 2, 0, nil},
		// Page 2's content stream is corrupt and the trailer is gone: page
		// 1 is salvaged.
		{"broken-bad-content.pdf", 1, 1, nil},
		{"broken-garbage.pdf", 0, 0, ErrNotViewable},
		{"garbage.pdf", 0, 0, ErrNotViewable},
		// The first 400 bytes of valid.pdf: the page objects are cut off.
		{"truncated.pdf", 0, 0, ErrNotViewable},
		// Needs a password: no repair attempt.
		{"user-password.pdf", 0, 0, ErrPasswordProtected},
	}
	for _, c := range cases {
		t.Run(c.file, func(t *testing.T) {
			in := readFixture(t, c.file)
			if c.wantErr == nil {
				// The fixture must actually be broken.
				if _, err := CheckPDF(context.Background(), bytes.NewReader(in)); !errors.Is(err, ErrNotViewable) {
					t.Fatalf("CheckPDF on input: err = %v, want ErrNotViewable", err)
				}
			}
			var out bytes.Buffer
			res, err := RepairPDF(context.Background(), bytes.NewReader(in), &out)
			if c.wantErr != nil {
				if !errors.Is(err, c.wantErr) {
					t.Fatalf("err = %v, want %v", err, c.wantErr)
				}
				if out.Len() != 0 {
					t.Errorf("wrote %d bytes on failure", out.Len())
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			wantMethod := RepairRewritten
			if c.dropped > 0 {
				wantMethod = RepairSalvaged
			}
			want := RepairResult{Pages: c.pages, Dropped: c.dropped, Method: wantMethod}
			if res != want {
				t.Errorf("result = %+v, want %+v", res, want)
			}
			assertViewable(t, out.Bytes(), c.pages)
		})
	}
}

// assertViewable checks a repaired PDF with CheckPDF, qpdf and poppler.
func assertViewable(t *testing.T, pdf []byte, pages int) {
	t.Helper()
	res, err := CheckPDF(context.Background(), bytes.NewReader(pdf))
	if err != nil {
		t.Fatalf("CheckPDF on output: %v", err)
	}
	if res.Pages != pages {
		t.Errorf("CheckPDF pages = %d, want %d", res.Pages, pages)
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "out.pdf")
	if err := os.WriteFile(path, pdf, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := exec.LookPath("qpdf"); err != nil {
		t.Log("qpdf not installed; skipping qpdf --check")
	} else if out, err := exec.Command("qpdf", "--check", path).CombinedOutput(); err != nil {
		t.Errorf("qpdf --check: %v\n%s", err, out)
	}
	if _, err := exec.LookPath("pdftoppm"); err != nil {
		t.Log("pdftoppm not installed; skipping render check")
		return
	}
	cmd := exec.Command("pdftoppm", "-r", "10", path, filepath.Join(dir, "page"))
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil || stderr.Len() > 0 {
		t.Errorf("pdftoppm: err = %v, stderr = %q", err, stderr.String())
	}
	rendered, _ := filepath.Glob(filepath.Join(dir, "page*"))
	if len(rendered) != pages {
		t.Errorf("pdftoppm rendered %d pages, want %d", len(rendered), pages)
	}
}

func TestRepairPDFCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var out bytes.Buffer
	_, err := RepairPDF(ctx, bytes.NewReader(readFixture(t, "broken-no-xref.pdf")), &out)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
	if out.Len() != 0 {
		t.Errorf("wrote %d bytes after cancel", out.Len())
	}
}

func FuzzRepairPDF(f *testing.F) {
	for _, name := range []string{
		"valid.pdf", "owner-only.pdf", "user-password.pdf", "garbage.pdf", "truncated.pdf",
		"broken-no-xref.pdf", "broken-bad-xref.pdf", "broken-no-eof.pdf",
		"broken-bad-content.pdf", "broken-garbage.pdf",
	} {
		f.Add(readFixture(f, name))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var out bytes.Buffer
		res, err := RepairPDF(ctx, bytes.NewReader(data), &out)
		if err != nil {
			if out.Len() != 0 {
				t.Fatalf("wrote %d bytes on error %v", out.Len(), err)
			}
			return
		}
		if res.Pages < 1 || res.Dropped < 0 {
			t.Fatalf("success with %+v", res)
		}
		if (res.Dropped > 0) != (res.Method == RepairSalvaged) {
			t.Fatalf("method %q with %d dropped", res.Method, res.Dropped)
		}
		if _, err := CheckPDF(ctx, bytes.NewReader(out.Bytes())); err != nil && ctx.Err() == nil {
			t.Fatalf("output fails CheckPDF: %v", err)
		}
	})
}

func TestXrefMasker(t *testing.T) {
	// Keywords at the start, straddling the 1 MiB scan chunk, and at the end.
	data := bytes.Repeat([]byte{'.'}, 3<<20)
	offs := []int{0, 1<<20 - 4, 2<<20 + 7, len(data) - len(startxref)}
	for _, o := range offs {
		copy(data[o:], startxref)
	}
	m, err := newXrefMasker(context.Background(), bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if len(m.hits) != len(offs) {
		t.Fatalf("found %d keywords, want %d", len(m.hits), len(offs))
	}
	// Read in odd-sized pieces, with a seek in between.
	var got bytes.Buffer
	piece := make([]byte, 4093)
	for {
		n, err := m.Read(piece)
		got.Write(piece[:n])
		if err != nil {
			break
		}
	}
	want := bytes.ReplaceAll(data, startxref, []byte("startxrex"))
	if !bytes.Equal(got.Bytes(), want) {
		t.Error("masked read differs from the expected bytes")
	}
	if _, err := m.Seek(int64(offs[2]), io.SeekStart); err != nil {
		t.Fatal(err)
	}
	if n, _ := io.ReadFull(m, piece[:len(startxref)]); string(piece[:n]) != "startxrex" {
		t.Errorf("after seek read %q", piece[:n])
	}
}
