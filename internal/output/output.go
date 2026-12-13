// Package output owns the output directory: file naming, atomic writes and
// clean-up of partial files (PRD §6.4).
package output

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// TimeLayout is the timestamp prefix of every saved file (local time).
const TimeLayout = "2006-01-02_150405"

// maxNameBytes caps the sanitized job name (F-O2).
const maxNameBytes = 80

// partPrefix marks the hidden files that hold jobs still being received.
const partPrefix = ".air-hole-"

// knownExt are extensions stripped from the end of a job name, so
// "Invoice.pdf" becomes "Invoice" rather than "Invoice.pdf.pdf".
var knownExt = map[string]bool{
	"pdf": true, "jpg": true, "jpeg": true, "png": true, "heic": true, "heif": true,
	"gif": true, "tif": true, "tiff": true, "bmp": true, "webp": true, "txt": true,
	"rtf": true, "doc": true, "docx": true, "xls": true, "xlsx": true, "ppt": true,
	"pptx": true, "pages": true, "bin": true, "numbers": true, "key": true, "htm": true,
	"html": true, "urf": true, "pwg": true, "odt": true, "ods": true, "odp": true,
}

// SanitizeJobName turns a client-supplied job-name into a safe file name stem.
func SanitizeJobName(name string) string {
	if i := strings.LastIndexByte(name, '.'); i > 0 && knownExt[strings.ToLower(name[i+1:])] {
		name = name[:i]
	}
	var b strings.Builder
	pendingDash := false
	for _, r := range name {
		unsafe := r < 0x20 || r == 0x7f || strings.ContainsRune(`/\:*?"<>|`, r) ||
			r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == ' ' || r == utf8.RuneError
		if unsafe {
			pendingDash = true
			continue
		}
		if pendingDash {
			b.WriteByte('-')
			pendingDash = false
		}
		b.WriteRune(r)
	}
	s := strings.TrimLeft(b.String(), ".-")
	if len(s) > maxNameBytes {
		cut := maxNameBytes
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		s = s[:cut]
	}
	s = strings.TrimRight(s, ".-")
	if s == "" {
		return "untitled"
	}
	return s
}

// FileName is the base name a job gets when it completes at t (without a
// collision suffix).
func FileName(t time.Time, jobName string) string {
	return t.Format(TimeLayout) + "_" + SanitizeJobName(jobName) + ".pdf"
}

// Dir is the output directory.
type Dir struct {
	path string

	mu     sync.Mutex
	active map[string]struct{} // .part files currently open
}

// Open makes sure path exists and is writable (F-O1).
func Open(path string) (*Dir, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(abs, 0o755); err != nil {
		return nil, fmt.Errorf("output directory: %w", err)
	}
	probe, err := os.CreateTemp(abs, partPrefix+"probe-*")
	if err != nil {
		return nil, fmt.Errorf("output directory %s is not writable: %w", abs, err)
	}
	probe.Close()
	os.Remove(probe.Name())
	return &Dir{path: abs, active: map[string]struct{}{}}, nil
}

// Path is the absolute directory path.
func (d *Dir) Path() string { return d.path }

// Part is a document being received. It's a hidden file in the output
// directory until Commit renames it, or Abort deletes it.
type Part struct {
	*os.File
	dir  *Dir
	done bool
}

// Create starts a new partial file for job id.
func (d *Dir) Create(jobID int) (*Part, error) {
	var rnd [4]byte
	rand.Read(rnd[:])
	name := filepath.Join(d.path, fmt.Sprintf("%sjob%d-%s.part", partPrefix, jobID, hex.EncodeToString(rnd[:])))
	f, err := os.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return nil, err
	}
	d.mu.Lock()
	d.active[name] = struct{}{}
	d.mu.Unlock()
	return &Part{File: f, dir: d}, nil
}

func (p *Part) forget() {
	p.dir.mu.Lock()
	delete(p.dir.active, p.Name())
	p.dir.mu.Unlock()
}

// Commit syncs the file and renames it to its final name for a job that
// completed at t. It never overwrites: on a collision it appends _2, _3, …
// It returns the final absolute path.
func (p *Part) Commit(t time.Time, jobName string) (string, error) {
	if p.done {
		return "", errors.New("part already finished")
	}
	p.done = true
	defer p.forget()
	if err := p.Sync(); err != nil {
		p.Close()
		os.Remove(p.Name())
		return "", err
	}
	if err := p.Close(); err != nil {
		os.Remove(p.Name())
		return "", err
	}
	base := strings.TrimSuffix(FileName(t, jobName), ".pdf")
	p.dir.mu.Lock()
	defer p.dir.mu.Unlock()
	for n := 1; n < 10000; n++ {
		cand := base + ".pdf"
		if n > 1 {
			cand = fmt.Sprintf("%s_%d.pdf", base, n)
		}
		final := filepath.Join(p.dir.path, cand)
		err := os.Link(p.Name(), final)
		if err == nil {
			os.Remove(p.Name())
			return final, nil
		}
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		// Hard links unsupported (some network or FAT file systems): fall
		// back to check-then-rename, safe enough under our own lock.
		if _, statErr := os.Lstat(final); statErr == nil {
			continue
		}
		if err := os.Rename(p.Name(), final); err != nil {
			os.Remove(p.Name())
			return "", err
		}
		return final, nil
	}
	os.Remove(p.Name())
	return "", errors.New("too many files with the same name")
}

// Abort closes and deletes the partial file. Safe to call more than once and
// after Commit.
func (p *Part) Abort() {
	if p.done {
		return
	}
	p.done = true
	p.Close()
	os.Remove(p.Name())
	p.forget()
}

// RemoveActive deletes every partial file that is still open. It is used on a
// forced exit (second Ctrl+C).
func (d *Dir) RemoveActive() {
	d.mu.Lock()
	defer d.mu.Unlock()
	for name := range d.active {
		os.Remove(name)
		delete(d.active, name)
	}
}
