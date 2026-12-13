package convert

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"

	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"
)

// PageRange is one IPP page-ranges value (1-based, inclusive).
type PageRange struct{ Lower, Upper int }

// ErrNoPagesSelected means page-ranges selected none of the document's pages.
var ErrNoPagesSelected = errors.New("page-ranges select no pages of the document")

// SelectPages writes a PDF with only the pages in ranges (IPP page-ranges),
// clamped to the document's total pages. It returns the resulting page count.
func SelectPages(ctx context.Context, rs io.ReadSeeker, w io.Writer, total int, ranges []PageRange) (pages int, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("selecting pages: %v", r)
		}
	}()
	var sel []string
	keep := map[int]bool{}
	for _, r := range ranges {
		lo, hi := max(r.Lower, 1), min(r.Upper, total)
		if lo > hi {
			continue
		}
		sel = append(sel, strconv.Itoa(lo)+"-"+strconv.Itoa(hi))
		for p := lo; p <= hi; p++ {
			keep[p] = true
		}
	}
	if len(keep) == 0 {
		return 0, ErrNoPagesSelected
	}
	conf := model.NewStatelessConfiguration()
	conf.ValidationMode = model.ValidationRelaxed
	if err := api.Trim(ctx, rs, w, sel, conf); err != nil {
		return 0, fmt.Errorf("selecting pages: %w", err)
	}
	return len(keep), nil
}
