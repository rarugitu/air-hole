package convert

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"
)

// Errors returned by CheckPDF.
var (
	// ErrPasswordProtected means the PDF needs a password to open. Such
	// jobs fail straight away (PRD F-H2).
	ErrPasswordProtected = errors.New("PDF is password-protected")
	// ErrNotViewable means the PDF can't be opened by a PDF reader.
	ErrNotViewable = errors.New("PDF is not viewable")
)

// CheckTimeout bounds how long the viewability check may run.
var CheckTimeout = 60 * time.Second

// PDFCheck is the outcome of a successful viewability check.
type PDFCheck struct {
	Pages int
	// Warning is set when the PDF opens but doesn't fully conform to the
	// spec. Viewers generally tolerate this; the job still completes.
	Warning string
}

// CheckPDF runs the viewability check of F-H2: the structure parses (header,
// xref, trailer, catalog, page tree), there is at least one page, and it
// doesn't need a password to open. A PDF with only an owner password opens
// without a prompt, so it passes.
func CheckPDF(ctx context.Context, rs io.ReadSeeker) (res PDFCheck, err error) {
	ctx, cancel := context.WithTimeout(ctx, CheckTimeout)
	defer cancel()
	defer func() {
		// The PDF comes from the network: never let a parser bug take the
		// printer down.
		if r := recover(); r != nil {
			err = fmt.Errorf("%w: parser failure: %v", ErrNotViewable, r)
		}
	}()

	if err := checkTrailer(rs); err != nil {
		return res, err
	}
	if _, err := rs.Seek(0, io.SeekStart); err != nil {
		return res, err
	}
	conf := model.NewStatelessConfiguration()
	conf.ValidationMode = model.ValidationRelaxed
	pctx, err := api.ReadContext(ctx, rs, conf)
	if err != nil {
		if isPasswordError(err) {
			return res, ErrPasswordProtected
		}
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		return res, fmt.Errorf("%w: %v", ErrNotViewable, err)
	}
	if err := pctx.EnsurePageCount(); err != nil {
		return res, fmt.Errorf("%w: page tree: %v", ErrNotViewable, err)
	}
	if pctx.PageCount < 1 {
		return res, fmt.Errorf("%w: no pages", ErrNotViewable)
	}
	res.Pages = pctx.PageCount
	if err := api.ValidateContext(ctx, pctx); err != nil {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		res.Warning = firstLine(err.Error())
	}
	return res, nil
}

// checkTrailer rejects files that end before the trailer: a truncated
// upload. pdfcpu can rebuild such a file, but common viewers (poppler,
// Preview) refuse to open it.
func checkTrailer(rs io.ReadSeeker) error {
	size, err := rs.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	tail := int64(2048)
	if size < tail {
		tail = size
	}
	if _, err := rs.Seek(size-tail, io.SeekStart); err != nil {
		return err
	}
	buf := make([]byte, tail)
	if _, err := io.ReadFull(rs, buf); err != nil {
		return err
	}
	if !bytes.Contains(buf, []byte("%%EOF")) || !bytes.Contains(buf, []byte("startxref")) {
		return fmt.Errorf("%w: file ends before the trailer (truncated?)", ErrNotViewable)
	}
	return nil
}

func isPasswordError(err error) bool {
	if errors.Is(err, pdfcpu.ErrWrongPassword) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "password")
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(s, "\n")
	if len(s) > 160 {
		s = s[:160] + "…"
	}
	return s
}
