package output

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSanitizeJobName(t *testing.T) {
	cases := map[string]string{
		"Boarding pass":               "Boarding-pass",
		"Invoice.pdf":                 "Invoice",
		"photo.JPEG":                  "photo",
		"downloadfile.bin":            "downloadfile",
		"report.v2":                   "report.v2",
		"":                            "untitled",
		"   ":                         "untitled",
		"../../etc/passwd":            "etc-passwd",
		".hidden":                     "hidden",
		"a / b":                       "a-b",
		`x:y*z?"<>|`:                  "x-y-z",
		"tab\tand\nnewline":           "tab-and-newline",
		"https://example.com/page":    "https-example.com-page",
		"Zażółć gęślą jaźń":           "Zażółć-gęślą-jaźń",
		"---lead":                     "lead",
		"trail...":                    "trail",
		"ctrl\x00\x1fchars":           "ctrl-chars",
		strings.Repeat("ab", 60):      strings.Repeat("ab", 40),
		strings.Repeat("ż", 50):       strings.Repeat("ż", 40),
		"a" + strings.Repeat("ż", 50): "a" + strings.Repeat("ż", 39),
	}
	for in, want := range cases {
		if got := SanitizeJobName(in); got != want {
			t.Errorf("SanitizeJobName(%q) = %q, want %q", in, got, want)
		}
		if got := SanitizeJobName(in); len(got) > maxNameBytes {
			t.Errorf("SanitizeJobName(%q) is %d bytes", in, len(got))
		}
	}
}

func TestFileName(t *testing.T) {
	ts := time.Date(2026, 12, 13, 20, 38, 12, 0, time.Local)
	if got, want := FileName(ts, "Boarding pass"), "2026-12-13_203812_Boarding-pass.pdf"; got != want {
		t.Errorf("FileName = %q, want %q", got, want)
	}
}

func TestCommitCollisionAndAbort(t *testing.T) {
	dir, err := Open(filepath.Join(t.TempDir(), "out"))
	if err != nil {
		t.Fatal(err)
	}
	ts := time.Date(2026, 12, 13, 20, 38, 12, 0, time.Local)
	var got []string
	for i := 1; i <= 3; i++ {
		p, err := dir.Create(i)
		if err != nil {
			t.Fatal(err)
		}
		p.WriteString("%PDF-1.7 job")
		final, err := p.Commit(ts, "Same name")
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, filepath.Base(final))
	}
	want := []string{
		"2026-12-13_203812_Same-name.pdf",
		"2026-12-13_203812_Same-name_2.pdf",
		"2026-12-13_203812_Same-name_3.pdf",
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("file %d = %q, want %q", i, got[i], want[i])
		}
	}

	p, _ := dir.Create(9)
	p.WriteString("partial")
	p.Abort()
	p.Abort()
	entries, _ := os.ReadDir(dir.Path())
	if len(entries) != 3 {
		t.Errorf("expected 3 files after abort, got %d", len(entries))
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			t.Errorf("leftover hidden file %s", e.Name())
		}
	}
}

func TestRemoveActive(t *testing.T) {
	dir, _ := Open(t.TempDir())
	p, _ := dir.Create(1)
	p.WriteString("x")
	dir.RemoveActive()
	if _, err := os.Stat(p.Name()); !os.IsNotExist(err) {
		t.Errorf("part file still exists: %v", err)
	}
}

func TestOpenUnwritable(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write anywhere")
	}
	d := t.TempDir()
	os.Chmod(d, 0o555)
	defer os.Chmod(d, 0o755)
	if _, err := Open(d); err == nil {
		t.Error("expected error for read-only directory")
	}
}
