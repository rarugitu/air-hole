package convert

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"sort"

	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"
)

// Repair methods reported in RepairResult.Method.
const (
	// RepairRewritten: the structure was rebuilt and every page kept.
	RepairRewritten = "rewritten"
	// RepairSalvaged: unreadable pages were dropped.
	RepairSalvaged = "salvaged"
)

// RepairResult describes a successful RepairPDF.
type RepairResult struct {
	Pages   int    // pages in the repaired file
	Dropped int    // unreadable pages left out
	Method  string // RepairRewritten or RepairSalvaged
}

// RepairPDF tries to turn a PDF that failed CheckPDF into a viewable one, writing it to w.
// It reports the page count of the repaired file and how it was repaired. Password-protected input returns ErrPasswordProtected.
// If repair is impossible it returns an error wrapping ErrNotViewable.
//
// Repair (PRD F-H2) reads the file leniently, which rebuilds a broken or
// missing xref table, and rewrites it with a fresh xref, trailer and %%EOF.
// Pages whose page dictionary or content stream can't be read are dropped
// (salvage). The result must pass CheckPDF before anything is written to w,
// so w receives either a complete viewable PDF or nothing.
//
// The output is built in memory; the caller bounds the run time through ctx.
func RepairPDF(ctx context.Context, rs io.ReadSeeker, w io.Writer) (RepairResult, error) {
	if err := ctx.Err(); err != nil {
		return RepairResult{}, err
	}
	out, err := repair(ctx, rs)
	if err != nil {
		return RepairResult{}, err
	}
	if _, err := w.Write(out.pdf); err != nil {
		return RepairResult{}, err
	}
	res := RepairResult{Pages: out.pages, Dropped: out.dropped, Method: RepairRewritten}
	if out.dropped > 0 {
		res.Method = RepairSalvaged
	}
	return res, nil
}

func repair(ctx context.Context, rs io.ReadSeeker) (repaired, error) {
	// First pass: use the file's own xref where it's usable; pdfcpu
	// rebuilds it when it's missing or unreadable.
	out, err := repairPass(ctx, rs)
	if errors.Is(err, ErrPasswordProtected) {
		return out, err
	}
	if cerr := ctx.Err(); cerr != nil {
		return repaired{}, cerr
	}
	if err == nil && out.dropped == 0 {
		return out, nil
	}

	// Second pass: hide every startxref so pdfcpu rebuilds the xref from
	// the objects in the file. This catches xref tables that parse but
	// point at the wrong offsets, which can also make pages look broken.
	masked, merr := newXrefMasker(ctx, rs)
	if merr != nil {
		if cerr := ctx.Err(); cerr != nil {
			return repaired{}, cerr
		}
		return out, err // nothing to mask: the first pass already rebuilt
	}
	out2, err2 := repairPass(ctx, masked)
	if errors.Is(err2, ErrPasswordProtected) {
		return out2, err2
	}
	if cerr := ctx.Err(); cerr != nil {
		return repaired{}, cerr
	}
	if err2 == nil && (err != nil || out2.pages > out.pages) {
		return out2, nil
	}
	return out, err // the first pass's result, or its reason for failing
}

type repaired struct {
	pdf     []byte
	pages   int
	dropped int
}

// repairPass reads rs leniently, drops unreadable pages, rewrites the
// document and checks the result.
func repairPass(ctx context.Context, rs io.ReadSeeker) (res repaired, err error) {
	defer func() {
		// The PDF comes from the network: never let a parser bug take the
		// printer down.
		if r := recover(); r != nil {
			res, err = repaired{}, fmt.Errorf("%w: repair failure: %v", ErrNotViewable, r)
		}
	}()
	if _, err := rs.Seek(0, io.SeekStart); err != nil {
		return res, err
	}

	conf := model.NewStatelessConfiguration()
	conf.ValidationMode = model.ValidationRelaxed
	pctx, err := api.ReadContext(ctx, rs, conf)
	if err != nil {
		return res, readError(ctx, err)
	}
	if err := pctx.EnsurePageCount(); err != nil {
		return res, fmt.Errorf("%w: page tree: %v", ErrNotViewable, err)
	}
	if pctx.PageCount < 1 {
		return res, fmt.Errorf("%w: no pages", ErrNotViewable)
	}

	good, err := readablePages(ctx, pctx)
	if err != nil {
		return res, err
	}
	if len(good) == 0 {
		return res, fmt.Errorf("%w: no readable pages", ErrNotViewable)
	}

	out := pctx
	if len(good) < pctx.PageCount {
		// Salvage: copy only the pages that can still be read into a new
		// document.
		out, err = pdfcpu.ExtractPages(ctx, pctx, good, false)
		if err != nil {
			if ctx.Err() != nil {
				return res, ctx.Err()
			}
			return res, fmt.Errorf("%w: salvage pages: %v", ErrNotViewable, err)
		}
	}

	var buf bytes.Buffer
	if err := api.WriteContext(ctx, out, &buf); err != nil {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		return res, fmt.Errorf("%w: rewrite: %v", ErrNotViewable, err)
	}

	check, err := CheckPDF(ctx, bytes.NewReader(buf.Bytes()))
	if err != nil {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		if !errors.Is(err, ErrNotViewable) {
			err = fmt.Errorf("%w: %v", ErrNotViewable, err)
		}
		return res, fmt.Errorf("repaired file fails the check: %w", err)
	}
	// Count what the reader actually loses, as the output tells it.
	dropped := max(pctx.PageCount-check.Pages, 0)
	return repaired{pdf: buf.Bytes(), pages: check.Pages, dropped: dropped}, nil
}

// readError maps a pdfcpu read error to the errors of CheckPDF.
func readError(ctx context.Context, err error) error {
	if isPasswordError(err) {
		return ErrPasswordProtected
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return fmt.Errorf("%w: %v", ErrNotViewable, err)
}

// readablePages returns the numbers of the pages whose page dictionary
// resolves and whose content stream decodes.
func readablePages(ctx context.Context, pctx *model.Context) ([]int, error) {
	var good []int
	for nr := 1; nr <= pctx.PageCount; nr++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if pageReadable(ctx, pctx, nr) {
			good = append(good, nr)
		}
	}
	return good, nil
}

func pageReadable(ctx context.Context, pctx *model.Context, nr int) (ok bool) {
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	_, err := pdfcpu.ExtractPageContent(ctx, pctx, nr)
	return err == nil
}

// xrefMasker reads like the underlying file, except that every "startxref"
// keyword reads as "startxrex". Without it pdfcpu can't find the xref and
// rebuilds it by scanning the objects.
type xrefMasker struct {
	rs   io.ReadSeeker
	pos  int64
	hits []int64 // offsets of the masked byte ('f' of each startxref)
}

var startxref = []byte("startxref")

func newXrefMasker(ctx context.Context, rs io.ReadSeeker) (*xrefMasker, error) {
	if _, err := rs.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	m := &xrefMasker{rs: rs}
	// A real file has one startxref per revision; past this many the
	// input is not worth the scan.
	const maxHits = 4096
	const chunk = 1 << 20
	keep := len(startxref) - 1
	buf := make([]byte, keep+chunk)
	n := 0         // bytes in buf
	var base int64 // file offset of buf[0]
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		r, err := io.ReadFull(rs, buf[n:])
		n += r
		for i := 0; ; {
			j := bytes.Index(buf[i:n], startxref)
			if j < 0 {
				break
			}
			if len(m.hits) == maxHits {
				return nil, errors.New("too many startxref keywords")
			}
			m.hits = append(m.hits, base+int64(i+j+len(startxref)-1))
			i += j + len(startxref)
		}
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			break
		}
		if err != nil {
			return nil, err
		}
		// Keep the tail so a keyword split across chunks is still found;
		// it is too short to hold a whole keyword, so nothing is counted
		// twice.
		copy(buf, buf[n-keep:n])
		base += int64(n - keep)
		n = keep
	}
	if len(m.hits) == 0 {
		return nil, errors.New("no startxref to mask")
	}
	if _, err := rs.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	return m, nil
}

func (m *xrefMasker) Read(p []byte) (int, error) {
	n, err := m.rs.Read(p)
	end := m.pos + int64(n)
	// hits is sorted: start at the first one at or after pos.
	for i := sort.Search(len(m.hits), func(i int) bool { return m.hits[i] >= m.pos }); i < len(m.hits) && m.hits[i] < end; i++ {
		p[m.hits[i]-m.pos] = 'x'
	}
	m.pos += int64(n)
	return n, err
}

func (m *xrefMasker) Seek(offset int64, whence int) (int64, error) {
	pos, err := m.rs.Seek(offset, whence)
	if err == nil {
		m.pos = pos
	}
	return pos, err
}
