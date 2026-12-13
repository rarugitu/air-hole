package convert

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func checkFixture(t *testing.T, name string) (PDFCheck, error) {
	t.Helper()
	f, err := os.Open(filepath.Join("..", "..", "testdata", "pdf", name))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	return CheckPDF(context.Background(), f)
}

func TestCheckPDF(t *testing.T) {
	cases := []struct {
		file    string
		pages   int
		wantErr error
	}{
		{"valid.pdf", 2, nil},
		{"owner-only.pdf", 2, nil}, // opens without a prompt: viewable
		{"user-password.pdf", 0, ErrPasswordProtected},
		{"garbage.pdf", 0, ErrNotViewable},
	}
	for _, c := range cases {
		res, err := checkFixture(t, c.file)
		if c.wantErr != nil {
			if !errors.Is(err, c.wantErr) {
				t.Errorf("%s: err = %v, want %v", c.file, err, c.wantErr)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: unexpected error %v", c.file, err)
			continue
		}
		if res.Pages != c.pages {
			t.Errorf("%s: pages = %d, want %d", c.file, res.Pages, c.pages)
		}
	}
}

func TestCheckTruncatedPDF(t *testing.T) {
	// pdfcpu can rebuild a truncated file, but viewers such as poppler
	// can't open it, so it must fail the check.
	if _, err := checkFixture(t, "truncated.pdf"); !errors.Is(err, ErrNotViewable) {
		t.Errorf("err = %v, want ErrNotViewable", err)
	}
}
