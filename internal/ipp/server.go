// Package ipp is the IPP/HTTP printer: it decodes requests, runs the
// operations of PRD F-I3 and hands documents to the conversion pipeline.
package ipp

import (
	"bufio"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"log"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/OpenPrinting/goipp"

	"github.com/rarugitu/air-hole/internal/capability"
	"github.com/rarugitu/air-hole/internal/convert"
	"github.com/rarugitu/air-hole/internal/jobs"
	"github.com/rarugitu/air-hole/internal/output"
	"github.com/rarugitu/air-hole/internal/web"
)

// DefaultMaxDocument is the largest document accepted (F-H6).
const DefaultMaxDocument = 1 << 30

// Config configures a Server.
type Config struct {
	Name        string // printer name (as registered via mDNS)
	UUID        string // bare UUID
	Paper       string // default media keyword
	Version     string // air-hole version
	Out         *output.Dir
	Jobs        *jobs.Manager
	DumpDir     string // --dump: also save raw requests and documents
	Verbose     bool
	Log         *log.Logger // console: one line per job
	MaxDocument int64
}

// Server is the IPP printer. It implements http.Handler.
type Server struct {
	cfg     Config
	started time.Time

	mu           sync.Mutex
	stateChange  time.Time
	shuttingDown bool
	tickets      map[int]ticket // job template values per job
}

// New returns a server.
func New(cfg Config) *Server {
	if cfg.MaxDocument <= 0 {
		cfg.MaxDocument = DefaultMaxDocument
	}
	if cfg.Log == nil {
		cfg.Log = log.New(io.Discard, "", 0)
	}
	if cfg.Paper == "" {
		cfg.Paper = capability.A4
	}
	now := time.Now()
	return &Server{cfg: cfg, started: now, stateChange: now}
}

// SetName updates the printer name, e.g. after the mDNS backend resolved a
// name conflict.
func (s *Server) SetName(name string) {
	s.mu.Lock()
	s.cfg.Name = name
	s.mu.Unlock()
}

// StopAccepting makes the printer refuse new jobs (first Ctrl+C).
func (s *Server) StopAccepting() {
	s.mu.Lock()
	s.shuttingDown = true
	s.mu.Unlock()
}

func (s *Server) accepting() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.shuttingDown
}

func (s *Server) upTimeAt(t time.Time) int { return int(t.Sub(s.started).Seconds()) + 1 }
func (s *Server) upTime() int              { return s.upTimeAt(time.Now()) }

func (s *Server) stateChanged() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stateChange
}

func (s *Server) markStateChange() {
	s.mu.Lock()
	s.stateChange = time.Now()
	s.mu.Unlock()
}

func (s *Server) verbosef(format string, args ...any) {
	if s.cfg.Verbose {
		s.cfg.Log.Printf(format, args...)
	}
}

// ServeHTTP routes IPP requests and the status page.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimSuffix(r.URL.Path, "/")
	switch {
	case r.Method == http.MethodPost && (path == capability.ResourcePath || path == ""):
		s.serveIPP(w, r)
	case r.Method == http.MethodGet || r.Method == http.MethodHead:
		s.serveStatus(w, r)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// request is one decoded IPP request plus its context.
type request struct {
	msg    *goipp.Message
	body   *bufio.Reader // document data after the IPP message
	host   string        // Host header
	client string        // client IP
	ver    goipp.Version
}

func (rq *request) op() goipp.Op { return goipp.Op(rq.msg.Code) }

// opAttr returns the first value of an operation attribute.
func (rq *request) opAttr(name string) (string, bool) {
	return firstValue(rq.msg.Operation, name)
}

func firstValue(attrs goipp.Attributes, name string) (string, bool) {
	for _, a := range attrs {
		if a.Name == name && len(a.Values) > 0 {
			return a.Values[0].V.String(), true
		}
	}
	return "", false
}

func allValues(attrs goipp.Attributes, name string) []string {
	for _, a := range attrs {
		if a.Name == name {
			out := make([]string, len(a.Values))
			for i, v := range a.Values {
				out[i] = v.V.String()
			}
			return out
		}
	}
	return nil
}

func (s *Server) serveIPP(w http.ResponseWriter, r *http.Request) {
	if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, goipp.ContentType) {
		http.Error(w, "expected "+goipp.ContentType, http.StatusBadRequest)
		return
	}
	var raw io.Reader = r.Body
	switch enc := strings.ToLower(r.Header.Get("Content-Encoding")); enc {
	case "", "identity":
	case "gzip", "x-gzip":
		// CUPS clients (ipptool, cupsd) send compression=gzip as an HTTP
		// content coding of the whole request body.
		zr, err := gzip.NewReader(r.Body)
		if err != nil {
			http.Error(w, "bad gzip body", http.StatusBadRequest)
			return
		}
		defer zr.Close()
		raw = zr
	default:
		http.Error(w, "unsupported Content-Encoding "+enc, http.StatusUnsupportedMediaType)
		return
	}
	body := bufio.NewReaderSize(raw, 64<<10)
	msg := &goipp.Message{}
	if err := msg.Decode(body); err != nil {
		s.verbosef("bad IPP request from %s: %v", r.RemoteAddr, err)
		http.Error(w, "malformed IPP request", http.StatusBadRequest)
		return
	}
	client, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		client = r.RemoteAddr
	}
	host := r.Host
	if host == "" {
		host = r.Context().Value(http.LocalAddrContextKey).(net.Addr).String()
	}
	rq := &request{msg: msg, body: body, host: host, client: client, ver: msg.Version}
	if rq.ver.Major() != 1 && rq.ver.Major() != 2 {
		rq.ver = goipp.MakeVersion(2, 0)
	}
	s.verbosef("← %s from %s (IPP %s, request %d)", rq.op(), client, msg.Version, msg.RequestID)
	if s.cfg.DumpDir != "" {
		s.dumpRequest(rq)
	}

	resp := s.handle(rq)
	s.verbosef("→ %s: %s", rq.op(), goipp.Status(resp.Code))
	data, err := resp.EncodeBytes()
	if err != nil {
		s.cfg.Log.Printf("error encoding IPP response: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	// Drain whatever document data is left, so the connection stays usable.
	io.Copy(io.Discard, io.LimitReader(body, 1<<20))
	w.Header().Set("Content-Type", goipp.ContentType)
	w.WriteHeader(http.StatusOK)
	w.Write(data)
}

// response starts a response with the mandatory operation attributes.
func (rq *request) response(status goipp.Status, message string) *goipp.Message {
	resp := goipp.NewResponse(rq.ver, status, rq.msg.RequestID)
	resp.Operation = goipp.Attributes{
		strs("attributes-charset", goipp.TagCharset, "utf-8"),
		strs("attributes-natural-language", goipp.TagLanguage, "en"),
	}
	if message != "" {
		resp.Operation.Add(strs("status-message", goipp.TagText, message))
	}
	return resp
}

func (s *Server) handle(rq *request) *goipp.Message {
	if v := rq.msg.Version.Major(); v != 1 && v != 2 {
		return rq.response(goipp.StatusErrorVersionNotSupported, "only IPP 1.1 and 2.x are supported")
	}
	if rq.msg.RequestID == 0 {
		return rq.response(goipp.StatusErrorBadRequest, "request-id must not be 0")
	}
	ops := rq.msg.Operation
	if len(ops) < 2 || ops[0].Name != "attributes-charset" || ops[1].Name != "attributes-natural-language" {
		return rq.response(goipp.StatusErrorBadRequest, "attributes-charset and attributes-natural-language must come first")
	}
	if cs, _ := rq.opAttr("attributes-charset"); !strings.EqualFold(cs, "utf-8") && !strings.EqualFold(cs, "us-ascii") {
		return rq.response(goipp.StatusErrorCharset, "unsupported charset "+cs)
	}
	_, hasPrinter := rq.opAttr("printer-uri")
	_, hasJob := rq.opAttr("job-uri")
	if !hasPrinter && !hasJob {
		return rq.response(goipp.StatusErrorBadRequest, "missing printer-uri or job-uri")
	}

	switch rq.op() {
	case goipp.OpGetPrinterAttributes:
		return s.getPrinterAttributes(rq)
	case goipp.OpValidateJob:
		return s.validateJob(rq)
	case goipp.OpPrintJob:
		return s.printJob(rq)
	case goipp.OpCreateJob:
		return s.createJob(rq)
	case goipp.OpSendDocument:
		return s.sendDocument(rq)
	case goipp.OpCancelJob:
		return s.cancelJob(rq)
	case goipp.OpCloseJob:
		return s.closeJob(rq)
	case goipp.OpCancelMyJobs:
		return s.cancelMyJobs(rq)
	case goipp.OpGetJobAttributes:
		return s.getJobAttributes(rq)
	case goipp.OpGetJobs:
		return s.getJobs(rq)
	case goipp.OpIdentifyPrinter:
		s.cfg.Log.Printf("🔔 identify requested by %s", rq.client)
		return rq.response(goipp.StatusOk, "")
	}
	return rq.response(goipp.StatusErrorOperationNotSupported, fmt.Sprintf("operation %s is not supported", rq.op()))
}

func (s *Server) state(host string) printerState {
	queued, processing := s.cfg.Jobs.Counts()
	return printerState{host: host, queued: queued, processing: processing, accepting: s.accepting()}
}

func (s *Server) getPrinterAttributes(rq *request) *goipp.Message {
	resp := rq.response(goipp.StatusOk, "")
	resp.Printer = filterAttrs(s.printerAttributes(s.state(rq.host)), allValues(rq.msg.Operation, "requested-attributes"))
	return resp
}

// checkJob validates the operation and job template attributes of a job
// creation request (Print-Job, Validate-Job, Create-Job). It returns an error
// response, or the unsupported attributes to report with a successful one.
func (s *Server) checkJob(rq *request, withFormat bool) (*goipp.Message, goipp.Attributes) {
	if !s.accepting() {
		return rq.response(goipp.StatusErrorNotAcceptingJobs, "the printer is shutting down"), nil
	}
	if withFormat {
		if f, ok := rq.opAttr("document-format"); ok && !supportedFormat(f) {
			resp := rq.response(goipp.StatusErrorDocumentFormatNotSupported, "unsupported document-format "+f)
			resp.Unsupported = goipp.Attributes{strs("document-format", goipp.TagMimeType, f)}
			return resp, nil
		}
		if c, ok := rq.opAttr("compression"); ok && c != "none" && c != "gzip" {
			resp := rq.response(goipp.StatusErrorCompressionNotSupported, "unsupported compression "+c)
			resp.Unsupported = goipp.Attributes{kw("compression", c)}
			return resp, nil
		}
	}
	unsupported := unsupportedJobAttrs(rq.msg.Job)
	if len(unsupported) > 0 {
		if fid, _ := rq.opAttr("ipp-attribute-fidelity"); fid == "true" {
			resp := rq.response(goipp.StatusErrorAttributesOrValues, "unsupported job attributes")
			resp.Unsupported = unsupported
			return resp, nil
		}
	}
	return nil, unsupported
}

func supportedFormat(f string) bool {
	for _, sf := range capability.DocumentFormats {
		if strings.EqualFold(f, sf) {
			return true
		}
	}
	return false
}

// unsupportedJobAttrs returns job template attributes whose values the
// printer can't honor. They're ignored (or rejected with fidelity).
func unsupportedJobAttrs(job goipp.Attributes) goipp.Attributes {
	var out goipp.Attributes
	check := func(a goipp.Attribute, ok func(string) bool) {
		for _, v := range a.Values {
			if !ok(v.V.String()) {
				out = append(out, a)
				return
			}
		}
	}
	oneOf := func(vals ...string) func(string) bool {
		return func(v string) bool {
			for _, x := range vals {
				if v == x {
					return true
				}
			}
			return false
		}
	}
	for _, a := range job {
		switch a.Name {
		case "copies":
			check(a, oneOf("1"))
		case "sides":
			check(a, oneOf("one-sided"))
		case "print-color-mode":
			check(a, oneOf("auto", "color", "monochrome"))
		case "print-quality":
			check(a, oneOf("3", "4", "5"))
		case "print-scaling":
			check(a, oneOf("auto", "auto-fit", "fill", "fit", "none"))
		case "media":
			check(a, func(v string) bool { _, ok := capability.LookupMedia(v); return ok })
		}
	}
	return out
}

func (s *Server) validateJob(rq *request) *goipp.Message {
	if resp, unsupported := s.checkJob(rq, true); resp != nil {
		return resp
	} else if len(unsupported) > 0 {
		resp := rq.response(goipp.StatusOkIgnoredOrSubstituted, "")
		resp.Unsupported = unsupported
		return resp
	}
	return rq.response(goipp.StatusOk, "")
}

func (rq *request) jobName() string {
	if n, ok := rq.opAttr("job-name"); ok && strings.TrimSpace(n) != "" {
		return n
	}
	if n, ok := rq.opAttr("document-name"); ok && strings.TrimSpace(n) != "" {
		return n
	}
	return "untitled"
}

func (rq *request) user() string {
	u, _ := rq.opAttr("requesting-user-name")
	return u
}

func (s *Server) createJob(rq *request) *goipp.Message {
	resp, unsupported := s.checkJob(rq, false)
	if resp != nil {
		return resp
	}
	j, err := s.cfg.Jobs.Create(rq.jobName(), rq.user(), rq.client)
	if err != nil {
		return rq.response(goipp.StatusErrorNotAcceptingJobs, err.Error())
	}
	s.setTicket(j.ID, parseTicket(rq.msg.Job))
	s.verbosef("job %d created for %q", j.ID, j.Name)
	return s.jobResponse(rq, j, unsupported, goipp.StatusOk)
}

func (s *Server) printJob(rq *request) *goipp.Message {
	resp, unsupported := s.checkJob(rq, true)
	if resp != nil {
		return resp
	}
	j, err := s.cfg.Jobs.Create(rq.jobName(), rq.user(), rq.client)
	if err != nil {
		return rq.response(goipp.StatusErrorNotAcceptingJobs, err.Error())
	}
	s.setTicket(j.ID, parseTicket(rq.msg.Job))
	return s.runDocument(rq, j.ID, unsupported)
}

func (s *Server) sendDocument(rq *request) *goipp.Message {
	id, resp := s.targetJob(rq)
	if resp != nil {
		return resp
	}
	last, ok := rq.opAttr("last-document")
	if !ok {
		return rq.response(goipp.StatusErrorBadRequest, "missing last-document")
	}
	j, err := s.cfg.Jobs.Get(id)
	if err != nil {
		return rq.response(goipp.StatusErrorNotFound, "no such job")
	}
	if f, ok := rq.opAttr("document-format"); ok && !supportedFormat(f) {
		resp := rq.response(goipp.StatusErrorDocumentFormatNotSupported, "unsupported document-format "+f)
		resp.Unsupported = goipp.Attributes{strs("document-format", goipp.TagMimeType, f)}
		return resp
	}
	if c, ok := rq.opAttr("compression"); ok && c != "none" && c != "gzip" {
		return rq.response(goipp.StatusErrorCompressionNotSupported, "unsupported compression "+c)
	}
	_, peekErr := rq.body.Peek(1)
	hasData := peekErr == nil
	switch {
	case j.State.Terminal():
		return rq.response(goipp.StatusErrorNotPossible, "job is "+j.State.String())
	case hasData && j.HasDoc:
		return rq.response(goipp.StatusErrorMultipleJobsNotSupported, "only one document per job is supported")
	case hasData:
		return s.runDocument(rq, id, nil)
	case last == "true":
		j, _ = s.cfg.Jobs.Close(id)
		return s.jobResponse(rq, j, nil, goipp.StatusOk)
	}
	return s.jobResponse(rq, j, nil, goipp.StatusOk)
}

// runDocument processes the request's document for job id and builds the
// response.
func (s *Server) runDocument(rq *request, id int, unsupported goipp.Attributes) *goipp.Message {
	declared, _ := rq.opAttr("document-format")
	compression, _ := rq.opAttr("compression")
	var outcome docOutcome
	j, err := s.cfg.Jobs.Process(id, func(ctx context.Context) jobs.Result {
		s.markStateChange()
		defer s.markStateChange()
		r, o := s.receive(ctx, id, rq, declared, compression)
		outcome = o
		return r
	})
	switch {
	case errors.Is(err, jobs.ErrNotFound):
		return rq.response(goipp.StatusErrorNotFound, "no such job")
	case errors.Is(err, jobs.ErrNotPossible):
		return rq.response(goipp.StatusErrorNotPossible, "job is "+j.State.String())
	case errors.Is(err, jobs.ErrClosed):
		return rq.response(goipp.StatusErrorNotAcceptingJobs, "the printer is shutting down")
	}
	s.logJob(j, outcome)
	status := goipp.StatusOk
	if len(unsupported) > 0 {
		status = goipp.StatusOkIgnoredOrSubstituted
	}
	if j.State == jobs.Aborted && outcome.status != 0 {
		status = outcome.status
	}
	return s.jobResponse(rq, j, unsupported, status)
}

// targetJob finds the job an operation addresses: job-id with printer-uri,
// or job-uri.
func (s *Server) targetJob(rq *request) (int, *goipp.Message) {
	if v, ok := rq.opAttr("job-id"); ok {
		id, err := strconv.Atoi(v)
		if err != nil {
			return 0, rq.response(goipp.StatusErrorBadRequest, "bad job-id")
		}
		return id, nil
	}
	if u, ok := rq.opAttr("job-uri"); ok {
		i := strings.LastIndexByte(u, '/')
		id, err := strconv.Atoi(u[i+1:])
		if err != nil {
			return 0, rq.response(goipp.StatusErrorNotFound, "bad job-uri")
		}
		return id, nil
	}
	return 0, rq.response(goipp.StatusErrorBadRequest, "missing job-id")
}

func (s *Server) cancelJob(rq *request) *goipp.Message {
	id, resp := s.targetJob(rq)
	if resp != nil {
		return resp
	}
	j, err := s.cfg.Jobs.Cancel(id)
	switch {
	case errors.Is(err, jobs.ErrNotFound):
		return rq.response(goipp.StatusErrorNotFound, "no such job")
	case errors.Is(err, jobs.ErrNotPossible):
		return rq.response(goipp.StatusErrorNotPossible, "job is already "+j.State.String())
	}
	s.cfg.Log.Printf("%s  job %d  canceled by %s", time.Now().Format("15:04:05"), id, rq.client)
	return rq.response(goipp.StatusOk, "")
}

func (s *Server) closeJob(rq *request) *goipp.Message {
	id, resp := s.targetJob(rq)
	if resp != nil {
		return resp
	}
	j, err := s.cfg.Jobs.Close(id)
	if err != nil {
		return rq.response(goipp.StatusErrorNotFound, "no such job")
	}
	return s.jobResponse(rq, j, nil, goipp.StatusOk)
}

func (s *Server) cancelMyJobs(rq *request) *goipp.Message {
	user := rq.user()
	for _, j := range s.cfg.Jobs.List("not-completed") {
		if j.User == user {
			s.cfg.Jobs.Cancel(j.ID)
		}
	}
	return rq.response(goipp.StatusOk, "")
}

func (s *Server) getJobAttributes(rq *request) *goipp.Message {
	id, resp := s.targetJob(rq)
	if resp != nil {
		return resp
	}
	j, err := s.cfg.Jobs.Get(id)
	if err != nil {
		return rq.response(goipp.StatusErrorNotFound, "no such job")
	}
	resp = rq.response(goipp.StatusOk, "")
	resp.Job = filterJobAttrs(s.jobAttributes(rq.host, j), allValues(rq.msg.Operation, "requested-attributes"))
	return resp
}

func (s *Server) getJobs(rq *request) *goipp.Message {
	which, _ := rq.opAttr("which-jobs")
	switch which {
	case "", "not-completed", "completed", "all":
	default:
		resp := rq.response(goipp.StatusErrorAttributesOrValues, "unsupported which-jobs "+which)
		resp.Unsupported = goipp.Attributes{kw("which-jobs", which)}
		return resp
	}
	list := s.cfg.Jobs.List(which)
	if my, _ := rq.opAttr("my-jobs"); my == "true" {
		user := rq.user()
		var mine []jobs.Job
		for _, j := range list {
			if j.User == user {
				mine = append(mine, j)
			}
		}
		list = mine
	}
	if l, ok := rq.opAttr("limit"); ok {
		if n, err := strconv.Atoi(l); err == nil && n > 0 && n < len(list) {
			list = list[:n]
		}
	}
	requested := allValues(rq.msg.Operation, "requested-attributes")
	if len(requested) == 0 {
		requested = []string{"job-id", "job-uri"}
	}
	resp := rq.response(goipp.StatusOk, "")
	resp.Groups = goipp.Groups{{Tag: goipp.TagOperationGroup, Attrs: resp.Operation}}
	for _, j := range list {
		resp.Groups = append(resp.Groups, goipp.Group{Tag: goipp.TagJobGroup, Attrs: filterJobAttrs(s.jobAttributes(rq.host, j), requested)})
	}
	return resp
}

func filterJobAttrs(all goipp.Attributes, requested []string) goipp.Attributes {
	if len(requested) == 0 {
		return all
	}
	for _, r := range requested {
		if r == "all" || r == "job-description" || r == "job-status" {
			return all
		}
	}
	want := map[string]bool{}
	for _, r := range requested {
		want[r] = true
	}
	var out goipp.Attributes
	for _, a := range all {
		if want[a.Name] {
			out = append(out, a)
		}
	}
	return out
}

// jobResponse is the response for job operations: job-id, job-uri, state.
func (s *Server) jobResponse(rq *request, j jobs.Job, unsupported goipp.Attributes, status goipp.Status) *goipp.Message {
	if status == goipp.StatusOk && len(unsupported) > 0 {
		status = goipp.StatusOkIgnoredOrSubstituted
	}
	resp := rq.response(status, j.Message)
	if len(unsupported) > 0 {
		resp.Unsupported = unsupported
	}
	resp.Job = filterJobAttrs(s.jobAttributes(rq.host, j),
		[]string{"job-id", "job-uri", "job-state", "job-state-reasons", "job-state-message"})
	return resp
}

func (s *Server) jobAttributes(host string, j jobs.Job) goipp.Attributes {
	printerURI := "ipp://" + host + capability.ResourcePath
	reasons := j.Reasons
	if len(reasons) == 0 {
		reasons = []string{"none"}
	}
	timeAttr := func(name string, t time.Time) goipp.Attribute {
		if t.IsZero() {
			return noValue(name)
		}
		return ints(name, goipp.TagInteger, s.upTimeAt(t))
	}
	dateAttr := func(name string, t time.Time) goipp.Attribute {
		if t.IsZero() {
			return noValue(name)
		}
		return dateTime(name, t)
	}
	msg := j.Message
	if msg == "" {
		msg = j.State.String()
	}
	attrs := goipp.Attributes{
		ints("job-id", goipp.TagInteger, j.ID),
		strs("job-uri", goipp.TagURI, fmt.Sprintf("%s/%d", printerURI, j.ID)),
		ints("job-state", goipp.TagEnum, int(j.State)),
		kw("job-state-reasons", reasons...),
		strs("job-state-message", goipp.TagText, msg),
		strs("job-name", goipp.TagName, j.Name),
		strs("job-originating-user-name", goipp.TagName, j.User),
		strs("job-printer-uri", goipp.TagURI, printerURI),
		ints("job-printer-up-time", goipp.TagInteger, s.upTime()),
		timeAttr("time-at-creation", j.Created),
		timeAttr("time-at-processing", j.Processing),
		timeAttr("time-at-completed", j.Completed),
		dateAttr("date-time-at-creation", j.Created),
		dateAttr("date-time-at-processing", j.Processing),
		dateAttr("date-time-at-completed", j.Completed),
		ints("job-impressions-completed", goipp.TagInteger, j.Pages),
		ints("job-k-octets", goipp.TagInteger, int((j.Size+1023)/1024)),
	}
	if j.Format != "" {
		attrs = append(attrs, strs("document-format-detected", goipp.TagMimeType, j.Format))
	}
	return attrs
}

// serveStatus is the read-only status page (F-I5) and the printer icons.
func (s *Server) serveStatus(w http.ResponseWriter, r *http.Request) {
	if web.ServeIcon(w, r, r.URL.Path) {
		return
	}
	if p := strings.TrimSuffix(r.URL.Path, "/"); p != "" && p != capability.ResourcePath {
		http.NotFound(w, r)
		return
	}
	s.mu.Lock()
	name := s.cfg.Name
	s.mu.Unlock()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	var b strings.Builder
	fmt.Fprintf(&b, "<!DOCTYPE html><html><head><meta charset=utf-8><meta name=viewport content='width=device-width'>"+
		"<title>%s</title><link rel=icon href=/icon-48.png><style>body{font:15px system-ui,sans-serif;margin:2em;max-width:50em}"+
		"td,th{padding:.25em .75em;text-align:left;border-bottom:1px solid #ddd}</style></head><body>",
		html.EscapeString(name))
	fmt.Fprintf(&b, "<h1>%s</h1><p>%s · saving to <code>%s</code></p>",
		html.EscapeString(name), capability.MakeAndModel, html.EscapeString(s.cfg.Out.Path()))
	b.WriteString("<table><tr><th>Job</th><th>Name</th><th>From</th><th>State</th><th>File</th></tr>")
	for _, j := range s.cfg.Jobs.List("all") {
		fmt.Fprintf(&b, "<tr><td>%d</td><td>%s</td><td>%s</td><td>%s</td><td>%s</td></tr>",
			j.ID, html.EscapeString(j.Name), html.EscapeString(j.ClientAddr), j.State,
			html.EscapeString(baseOrEmpty(j.File)))
	}
	b.WriteString("</table></body></html>")
	io.WriteString(w, b.String())
}

// convertShort is used by the job log.
var convertShort = convert.Short

func baseOrEmpty(p string) string {
	if p == "" {
		return ""
	}
	return filepath.Base(p)
}
