package ipp

import (
	"bufio"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/OpenPrinting/goipp"

	"github.com/rarugitu/air-hole/internal/convert"
	"github.com/rarugitu/air-hole/internal/jobs"
)

// docOutcome carries details of document processing for the log line and
// the IPP response status.
type docOutcome struct {
	status  goipp.Status // error status for a failed job, 0 otherwise
	warning string
	note    string // e.g. "repaired", shown after the file name
	failure string // short reason shown in the console
}

var errTooLarge = errors.New("document too large")

// ctxReader stops reading once the job is canceled.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// limitedReader fails with errTooLarge past max bytes and counts the bytes.
type limitedReader struct {
	r   io.Reader
	max int64
	n   int64
}

func (l *limitedReader) Read(p []byte) (int, error) {
	n, err := l.r.Read(p)
	l.n += int64(n)
	if l.n > l.max {
		return n, errTooLarge
	}
	return n, err
}

func aborted(reason, msg string) jobs.Result {
	return jobs.Result{State: jobs.Aborted, Reasons: []string{reason}, Message: msg}
}

// receive reads the document of job id from the request and turns it into
// a saved PDF (PRD §6.3). It runs inside jobs.Manager.Process.
func (s *Server) receive(ctx context.Context, id int, rq *request, declared, compression string) (jobs.Result, docOutcome) {
	var src io.Reader = rq.body
	// compression=gzip: the document is gzip data, unless the HTTP layer
	// already decoded it (Content-Encoding).
	if magic, _ := rq.body.Peek(2); compression == "gzip" && len(magic) == 2 && magic[0] == 0x1f && magic[1] == 0x8b {
		zr, err := gzip.NewReader(rq.body)
		if err != nil {
			return aborted("compression-error", "gzip data is corrupt"),
				docOutcome{status: goipp.StatusErrorCompressionError, failure: "corrupt gzip data"}
		}
		defer zr.Close()
		src = zr
	}
	lim := &limitedReader{r: ctxReader{ctx, src}, max: s.cfg.MaxDocument}
	br := bufio.NewReaderSize(lim, 64<<10)
	head, _ := br.Peek(convert.SniffLen)
	format := convert.Sniff(head)
	if format == "" {
		// Not a format we know: keep it in --dump for analysis, then fail.
		s.dumpDocument(id, "bin", br)
		msg := "unrecognized document data"
		if declared != "" && declared != convert.OctetStream {
			msg = "data doesn't match document-format " + declared
		}
		return aborted("document-format-error", msg),
			docOutcome{status: goipp.StatusErrorDocumentFormatError, failure: msg}
	}
	if declared != "" && declared != convert.OctetStream && !strings.EqualFold(declared, format) {
		s.verbosef("job %d: declared %s but the data is %s; using %s", id, declared, format, format)
	}
	s.cfg.Jobs.SetFormat(id, format)

	var dump io.WriteCloser
	if s.cfg.DumpDir != "" {
		dump = s.dumpFile(id, convert.Ext(format))
	}
	if dump != nil {
		defer dump.Close()
	}
	var in io.Reader = br
	if dump != nil {
		in = io.TeeReader(br, dump)
	}

	j, _ := s.cfg.Jobs.Get(id)
	t := s.takeTicket(id)
	t = mergeTicket(t, parseTicket(rq.msg.Job, rq.msg.Operation))

	part, err := s.cfg.Out.Create(id)
	if err != nil {
		io.Copy(io.Discard, in)
		r := aborted("aborted-by-system", "can't write to the output directory")
		r.Format = format
		return r, docOutcome{status: goipp.StatusErrorInternal, failure: err.Error()}
	}
	cr := &countingReader{r: in}
	var convErr error
	switch format {
	case convert.PDF:
		_, convErr = io.Copy(part, cr)
	case convert.URF, convert.PWGRaster:
		_, convErr = convert.ConvertRaster(ctx, format, cr, part, j.Name)
	case convert.JPEG:
		w, h := t.pageSizePoints(s.cfg.Paper)
		_, convErr = convert.ConvertJPEG(ctx, cr, part, convert.JPEGOptions{
			PageWidth: w, PageHeight: h, Scaling: t.Scaling, Title: j.Name,
		})
	}
	// Converters may stop early; read the rest so --dump has it all and
	// the connection can be reused.
	if convErr == nil || format != convert.PDF {
		io.Copy(io.Discard, cr)
	}
	n := cr.n
	result := func(state jobs.State, reason, msg string) jobs.Result {
		return jobs.Result{State: state, Reasons: []string{reason}, Message: msg, Format: format, Size: n}
	}
	fail := func(reason, msg string, status goipp.Status) (jobs.Result, docOutcome) {
		part.Abort()
		return result(jobs.Aborted, reason, msg), docOutcome{status: status, failure: msg}
	}
	switch {
	case ctx.Err() != nil:
		part.Abort()
		return result(jobs.Canceled, "job-canceled-by-user", "canceled"), docOutcome{failure: "canceled"}
	case lim.n > lim.max:
		return fail("aborted-by-system", fmt.Sprintf("document larger than %d MiB", s.cfg.MaxDocument>>20), goipp.StatusErrorRequestEntity)
	case errors.Is(convErr, convert.ErrNotViewable):
		s.verbosef("job %d: %v", id, convErr)
		return fail("document-format-error",
			fmt.Sprintf("the %s data can't be turned into a viewable PDF", convert.Short(format)), goipp.StatusErrorDocumentFormatError)
	case convErr != nil:
		return fail("aborted-by-system", "receiving the document failed: "+convErr.Error(), goipp.StatusErrorDocumentAccess)
	}

	// Viewability check (F-H2, F-H8); a PDF from the client gets repaired
	// when it fails.
	out := docOutcome{}
	if _, err := part.Seek(0, io.SeekStart); err != nil {
		return fail("aborted-by-system", err.Error(), goipp.StatusErrorInternal)
	}
	check, err := convert.CheckPDF(ctx, part.File)
	if errors.Is(err, convert.ErrNotViewable) && format == convert.PDF {
		s.verbosef("job %d: %v; repairing", id, err)
		fixed, ferr := s.cfg.Out.Create(id)
		if ferr != nil {
			return fail("aborted-by-system", ferr.Error(), goipp.StatusErrorInternal)
		}
		part.Seek(0, io.SeekStart)
		rep, rerr := convert.RepairPDF(ctx, part.File, fixed)
		part.Abort()
		part = fixed
		if rerr != nil {
			err = rerr
		} else {
			part.Seek(0, io.SeekStart)
			check, err = convert.CheckPDF(ctx, part.File)
			out.note = "repaired"
			if rep.Dropped > 0 {
				out.note = fmt.Sprintf("repaired; %d unreadable %s left out", rep.Dropped, plural(rep.Dropped, "page", "pages"))
			}
		}
	}
	switch {
	case ctx.Err() != nil:
		part.Abort()
		return result(jobs.Canceled, "job-canceled-by-user", "canceled"), docOutcome{failure: "canceled"}
	case errors.Is(err, convert.ErrPasswordProtected):
		return fail("document-password-error", "the PDF is password-protected", goipp.StatusErrorDocumentPassword)
	case err != nil:
		s.verbosef("job %d: %v", id, err)
		return fail("document-format-error", "the PDF can't be opened by PDF viewers", goipp.StatusErrorDocumentFormatError)
	}
	pages := check.Pages
	out.warning = check.Warning

	// page-ranges (PDF documents; raster and JPEG clients send only the
	// pages they print).
	if len(t.PageRanges) > 0 && format == convert.PDF {
		sel, serr := s.cfg.Out.Create(id)
		if serr != nil {
			return fail("aborted-by-system", serr.Error(), goipp.StatusErrorInternal)
		}
		part.Seek(0, io.SeekStart)
		np, perr := convert.SelectPages(ctx, part.File, sel, pages, t.PageRanges)
		switch {
		case errors.Is(perr, convert.ErrNoPagesSelected):
			sel.Abort()
			return fail("document-format-error", "page-ranges select none of the document's pages", goipp.StatusErrorAttributesOrValues)
		case perr != nil:
			sel.Abort()
			out.warning = "page-ranges ignored: " + perr.Error()
		default:
			part.Abort()
			part = sel
			pages = np
		}
	}

	final, err := part.Commit(time.Now(), j.Name)
	if err != nil {
		msg := "saving the PDF failed: " + err.Error()
		return result(jobs.Aborted, "aborted-by-system", msg), docOutcome{status: goipp.StatusErrorInternal, failure: msg}
	}
	r := result(jobs.Completed, "job-completed-successfully", "saved as "+filepath.Base(final))
	r.Pages, r.File = pages, final
	if out.warning != "" {
		r.Reasons = append(r.Reasons, "job-completed-with-warnings")
	}
	return r, out
}

// mergeTicket lets values given with the document override the job's.
func mergeTicket(base, over ticket) ticket {
	if over.Width > 0 {
		base.Width, base.Height = over.Width, over.Height
	}
	if over.Scaling != "" {
		base.Scaling = over.Scaling
	}
	if len(over.PageRanges) > 0 {
		base.PageRanges = over.PageRanges
	}
	return base
}

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// logJob prints the console line for a finished job (F-C1).
func (s *Server) logJob(j jobs.Job, o docOutcome) {
	ts := time.Now().Format("15:04:05")
	format := "?"
	if j.Format != "" {
		format = convertShort(j.Format)
	}
	head := fmt.Sprintf("%s  job %d  %s  %q  %s", ts, j.ID, j.ClientAddr, j.Name, format)
	switch j.State {
	case jobs.Completed:
		pages := "?p"
		if j.Pages > 0 {
			pages = fmt.Sprintf("%dp", j.Pages)
		}
		note := ""
		if o.note != "" {
			note = "  (" + o.note + ")"
		}
		s.cfg.Log.Printf("%s %s  %s  → %s%s", head, pages, humanSize(j.Size), filepath.Base(j.File), note)
		if o.warning != "" {
			s.cfg.Log.Printf("          warning: %s", o.warning)
		}
	case jobs.Canceled:
		s.cfg.Log.Printf("%s  canceled", head)
	default:
		s.cfg.Log.Printf("%s  ✗ failed: %s", head, o.failure)
	}
}

func humanSize(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%d KB", (n+512)>>10)
	}
	return fmt.Sprintf("%d B", n)
}

// --dump support: raw requests and documents for troubleshooting (M0).

func (s *Server) dumpBase(id int) string {
	return filepath.Join(s.cfg.DumpDir, fmt.Sprintf("%s_job%d", time.Now().Format("20060102-150405.000"), id))
}

func (s *Server) dumpRequest(rq *request) {
	if err := os.MkdirAll(s.cfg.DumpDir, 0o755); err != nil {
		return
	}
	f := goipp.NewFormatter()
	f.FmtRequest(rq.msg)
	name := filepath.Join(s.cfg.DumpDir, fmt.Sprintf("%s_req%d_%s.txt",
		time.Now().Format("20060102-150405.000"), rq.msg.RequestID, rq.op()))
	os.WriteFile(name, []byte(fmt.Sprintf("client: %s\nhost: %s\n\n%s", rq.client, rq.host, f.String())), 0o644)
}

func (s *Server) dumpFile(id int, ext string) io.WriteCloser {
	if err := os.MkdirAll(s.cfg.DumpDir, 0o755); err != nil {
		return nil
	}
	f, err := os.Create(s.dumpBase(id) + "." + ext)
	if err != nil {
		return nil
	}
	return f
}

// dumpDocument saves (or with no --dump, discards) the rest of a document.
func (s *Server) dumpDocument(id int, ext string, r io.Reader) {
	var w io.Writer = io.Discard
	if s.cfg.DumpDir != "" {
		if f := s.dumpFile(id, ext); f != nil {
			defer f.Close()
			w = f
		}
	}
	io.Copy(w, r)
}
