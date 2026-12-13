package ipp

import (
	"bytes"
	"compress/gzip"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/OpenPrinting/goipp"

	"github.com/rarugitu/air-hole/internal/capability"
	"github.com/rarugitu/air-hole/internal/jobs"
	"github.com/rarugitu/air-hole/internal/output"
)

type testPrinter struct {
	t   *testing.T
	srv *Server
	ts  *httptest.Server
	out string
	log *bytes.Buffer
	id  uint32
}

func newTestPrinter(t *testing.T) *testPrinter {
	t.Helper()
	dir := t.TempDir()
	out, err := output.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	logBuf := &bytes.Buffer{}
	srv := New(Config{
		Name:    "air-hole @ test",
		UUID:    capability.StableUUID("test", "air-hole @ test"),
		Paper:   capability.A4,
		Version: "test",
		Out:     out,
		Jobs:    jobs.NewManager(),
		Log:     logLogger(logBuf),
	})
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	return &testPrinter{t: t, srv: srv, ts: ts, out: dir, log: logBuf}
}

func (p *testPrinter) uri() string {
	return "ipp://" + strings.TrimPrefix(p.ts.URL, "http://") + capability.ResourcePath
}

// req builds a request with the mandatory operation attributes.
func (p *testPrinter) req(op goipp.Op, extra ...goipp.Attribute) *goipp.Message {
	p.id++
	m := goipp.NewRequest(goipp.DefaultVersion, op, p.id)
	m.Operation = goipp.Attributes{
		strs("attributes-charset", goipp.TagCharset, "utf-8"),
		strs("attributes-natural-language", goipp.TagLanguage, "en"),
		strs("printer-uri", goipp.TagURI, p.uri()),
		strs("requesting-user-name", goipp.TagName, "tester"),
	}
	m.Operation = append(m.Operation, extra...)
	return m
}

func (p *testPrinter) send(m *goipp.Message, doc []byte, header ...string) *goipp.Message {
	p.t.Helper()
	data, err := m.EncodeBytes()
	if err != nil {
		p.t.Fatal(err)
	}
	return p.sendRaw(append(data, doc...), header...)
}

func (p *testPrinter) sendRaw(body []byte, header ...string) *goipp.Message {
	p.t.Helper()
	hr, _ := http.NewRequest(http.MethodPost, p.ts.URL+capability.ResourcePath, bytes.NewReader(body))
	hr.Header.Set("Content-Type", goipp.ContentType)
	for i := 0; i+1 < len(header); i += 2 {
		hr.Header.Set(header[i], header[i+1])
	}
	resp, err := http.DefaultClient.Do(hr)
	if err != nil {
		p.t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		p.t.Fatalf("HTTP %d: %s", resp.StatusCode, b)
	}
	m := &goipp.Message{}
	if err := m.Decode(resp.Body); err != nil {
		p.t.Fatal(err)
	}
	return m
}

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "testdata", "pdf", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func status(m *goipp.Message) goipp.Status { return goipp.Status(m.Code) }

func jobAttr(m *goipp.Message, name string) string {
	v, _ := firstValue(m.Job, name)
	return v
}

func (p *testPrinter) files() []string {
	entries, _ := os.ReadDir(p.out)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestGetPrinterAttributes(t *testing.T) {
	p := newTestPrinter(t)
	resp := p.send(p.req(goipp.OpGetPrinterAttributes), nil)
	if status(resp) != goipp.StatusOk {
		t.Fatalf("status %v", status(resp))
	}
	for _, name := range []string{"printer-uri-supported", "document-format-supported", "urf-supported",
		"media-col-database", "printer-uuid", "operations-supported", "pwg-raster-document-type-supported"} {
		if _, ok := firstValue(resp.Printer, name); !ok {
			t.Errorf("missing %s", name)
		}
	}
	if v, _ := firstValue(resp.Printer, "printer-uri-supported"); v != p.uri() {
		t.Errorf("printer-uri-supported = %s, want %s", v, p.uri())
	}

	resp = p.send(p.req(goipp.OpGetPrinterAttributes,
		kw("requested-attributes", "printer-state", "media-default")), nil)
	if len(resp.Printer) != 2 {
		t.Errorf("requested 2 attributes, got %d", len(resp.Printer))
	}
	resp = p.send(p.req(goipp.OpGetPrinterAttributes, kw("requested-attributes", "job-template")), nil)
	for _, a := range resp.Printer {
		if !isTemplateAttr(a.Name) {
			t.Errorf("job-template group returned %s", a.Name)
		}
	}
	if len(resp.Printer) < 10 {
		t.Errorf("job-template group returned only %d attributes", len(resp.Printer))
	}
}

func TestPrintJobPDF(t *testing.T) {
	p := newTestPrinter(t)
	resp := p.send(p.req(goipp.OpPrintJob,
		strs("job-name", goipp.TagName, "Boarding pass.pdf"),
		strs("document-format", goipp.TagMimeType, "application/pdf")), fixture(t, "valid.pdf"))
	if status(resp) != goipp.StatusOk {
		t.Fatalf("status %v: %v", status(resp), resp.Operation)
	}
	if s := jobAttr(resp, "job-state"); s != "9" {
		t.Errorf("job-state = %s, want 9 (completed)", s)
	}
	files := p.files()
	if len(files) != 1 || !strings.HasSuffix(files[0], "_Boarding-pass.pdf") {
		t.Fatalf("files = %v", files)
	}
	got, _ := os.ReadFile(filepath.Join(p.out, files[0]))
	if !bytes.Equal(got, fixture(t, "valid.pdf")) {
		t.Error("saved PDF differs from the PDF sent")
	}
	if !strings.Contains(p.log.String(), "PDF 2p") {
		t.Errorf("log line missing page count: %s", p.log)
	}
}

func TestCreateJobSendDocument(t *testing.T) {
	p := newTestPrinter(t)
	resp := p.send(p.req(goipp.OpCreateJob, strs("job-name", goipp.TagName, "Receipt")), nil)
	if status(resp) != goipp.StatusOk || jobAttr(resp, "job-state") != "3" {
		t.Fatalf("create: %v, state %s", status(resp), jobAttr(resp, "job-state"))
	}
	id := jobAttr(resp, "job-id")
	jobID := ints("job-id", goipp.TagInteger, atoi(id))

	// Octet-stream: the format is sniffed.
	resp = p.send(p.req(goipp.OpSendDocument, jobID, boolean("last-document", true),
		strs("document-format", goipp.TagMimeType, "application/octet-stream")), fixture(t, "valid.pdf"))
	if status(resp) != goipp.StatusOk || jobAttr(resp, "job-state") != "9" {
		t.Fatalf("send: %v, state %s", status(resp), jobAttr(resp, "job-state"))
	}
	// A second document isn't supported.
	resp = p.send(p.req(goipp.OpSendDocument, jobID, boolean("last-document", true)), fixture(t, "valid.pdf"))
	if status(resp) == goipp.StatusOk {
		t.Error("second document accepted")
	}
	resp = p.send(p.req(goipp.OpGetJobAttributes, jobID), nil)
	if v, _ := firstValue(resp.Job, "job-impressions-completed"); v != "2" {
		t.Errorf("job-impressions-completed = %s", v)
	}
	if v, _ := firstValue(resp.Job, "document-format-detected"); v != "application/pdf" {
		t.Errorf("document-format-detected = %s", v)
	}
	if files := p.files(); len(files) != 1 || !strings.HasSuffix(files[0], "_Receipt.pdf") {
		t.Errorf("files = %v", files)
	}
}

func atoi(s string) int {
	n := 0
	for _, c := range s {
		n = n*10 + int(c-'0')
	}
	return n
}

func TestFailures(t *testing.T) {
	cases := []struct {
		name   string
		doc    []byte
		format string
		want   goipp.Status
	}{
		{"password", fixture(t, "user-password.pdf"), "application/pdf", goipp.StatusErrorDocumentPassword},
		{"garbage", fixture(t, "garbage.pdf"), "application/pdf", goipp.StatusErrorDocumentFormatError},
		{"truncated", fixture(t, "truncated.pdf"), "application/pdf", goipp.StatusErrorDocumentFormatError},
		{"broken-jpeg", []byte("\xff\xd8\xff\xe0\x00\x10JFIF\x00"), "image/jpeg", goipp.StatusErrorDocumentFormatError},
		{"broken-urf", []byte("UNIRAST\x00\x00\x00\x00\x01"), "image/urf", goipp.StatusErrorDocumentFormatError},
		{"unknown-data", []byte("GIF89a......"), "application/octet-stream", goipp.StatusErrorDocumentFormatError},
		{"unsupported-format", []byte("x"), "text/plain", goipp.StatusErrorDocumentFormatNotSupported},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := newTestPrinter(t)
			resp := p.send(p.req(goipp.OpPrintJob, strs("document-format", goipp.TagMimeType, c.format)), c.doc)
			if status(resp) != c.want {
				t.Errorf("status = %v, want %v", status(resp), c.want)
			}
			if files := p.files(); len(files) != 0 {
				t.Errorf("files left behind: %v", files)
			}
		})
	}
}

func TestOwnerPasswordOnlyIsSaved(t *testing.T) {
	p := newTestPrinter(t)
	resp := p.send(p.req(goipp.OpPrintJob), fixture(t, "owner-only.pdf"))
	if status(resp) != goipp.StatusOk || len(p.files()) != 1 {
		t.Errorf("status %v, files %v", status(resp), p.files())
	}
}

func TestGzip(t *testing.T) {
	var zdoc bytes.Buffer
	zw := gzip.NewWriter(&zdoc)
	zw.Write(fixture(t, "valid.pdf"))
	zw.Close()

	t.Run("compression attribute", func(t *testing.T) {
		p := newTestPrinter(t)
		resp := p.send(p.req(goipp.OpPrintJob, kw("compression", "gzip")), zdoc.Bytes())
		if status(resp) != goipp.StatusOk {
			t.Errorf("status %v", status(resp))
		}
	})
	t.Run("http content-encoding", func(t *testing.T) {
		p := newTestPrinter(t)
		m := p.req(goipp.OpPrintJob, kw("compression", "gzip"))
		data, _ := m.EncodeBytes()
		var body bytes.Buffer
		zw := gzip.NewWriter(&body)
		zw.Write(append(data, fixture(t, "valid.pdf")...))
		zw.Close()
		resp := p.sendRaw(body.Bytes(), "Content-Encoding", "gzip")
		if status(resp) != goipp.StatusOk {
			t.Errorf("status %v", status(resp))
		}
	})
	t.Run("unsupported compression", func(t *testing.T) {
		p := newTestPrinter(t)
		resp := p.send(p.req(goipp.OpPrintJob, kw("compression", "deflate")), []byte("x"))
		if status(resp) != goipp.StatusErrorCompressionNotSupported {
			t.Errorf("status %v", status(resp))
		}
	})
}

func TestProtocolErrors(t *testing.T) {
	p := newTestPrinter(t)
	m := p.req(goipp.OpGetPrinterAttributes)
	m.Version = goipp.MakeVersion(3, 0)
	if s := status(p.send(m, nil)); s != goipp.StatusErrorVersionNotSupported {
		t.Errorf("version 3.0: %v", s)
	}
	m = p.req(goipp.OpGetPrinterAttributes)
	m.Operation = m.Operation[1:]
	if s := status(p.send(m, nil)); s != goipp.StatusErrorBadRequest {
		t.Errorf("missing charset: %v", s)
	}
	m = p.req(goipp.OpGetPrinterAttributes)
	m.RequestID = 0
	if s := status(p.send(m, nil)); s != goipp.StatusErrorBadRequest {
		t.Errorf("request-id 0: %v", s)
	}
	if s := status(p.send(p.req(goipp.OpPausePrinter), nil)); s != goipp.StatusErrorOperationNotSupported {
		t.Errorf("Pause-Printer: %v", s)
	}
	resp := p.send(p.req(goipp.OpValidateJob, kw("ipp-attribute-fidelity", "true")), nil)
	if s := status(resp); s != goipp.StatusOk {
		t.Errorf("Validate-Job: %v", s)
	}
	m = p.req(goipp.OpValidateJob)
	m.Job = goipp.Attributes{kw("print-scaling", "auto-fit")} // sent by iOS
	if s := status(p.send(m, nil)); s != goipp.StatusOk {
		t.Errorf("Validate-Job print-scaling=auto-fit: %v", s)
	}
	m = p.req(goipp.OpValidateJob)
	m.Job = goipp.Attributes{ints("copies", goipp.TagInteger, 3)}
	if s := status(p.send(m, nil)); s != goipp.StatusOkIgnoredOrSubstituted {
		t.Errorf("Validate-Job copies=3: %v", s)
	}
	m = p.req(goipp.OpValidateJob, boolean("ipp-attribute-fidelity", true))
	m.Job = goipp.Attributes{kw("sides", "two-sided-long-edge")}
	if s := status(p.send(m, nil)); s != goipp.StatusErrorAttributesOrValues {
		t.Errorf("Validate-Job sides with fidelity: %v", s)
	}
}

func TestJobsListCancelAndShutdown(t *testing.T) {
	p := newTestPrinter(t)
	resp := p.send(p.req(goipp.OpCreateJob), nil)
	id := atoi(jobAttr(resp, "job-id"))
	p.send(p.req(goipp.OpPrintJob), fixture(t, "valid.pdf"))

	resp = p.send(p.req(goipp.OpGetJobs, kw("which-jobs", "all"), kw("requested-attributes", "job-id", "job-state")), nil)
	var groups int
	for _, g := range resp.Groups {
		if g.Tag == goipp.TagJobGroup {
			groups++
		}
	}
	if groups != 2 {
		t.Errorf("Get-Jobs all returned %d jobs, want 2", groups)
	}
	if s := status(p.send(p.req(goipp.OpCancelJob, ints("job-id", goipp.TagInteger, id)), nil)); s != goipp.StatusOk {
		t.Errorf("Cancel-Job: %v", s)
	}
	if s := status(p.send(p.req(goipp.OpCancelJob, ints("job-id", goipp.TagInteger, id)), nil)); s != goipp.StatusErrorNotPossible {
		t.Errorf("Cancel-Job twice: %v", s)
	}
	if s := status(p.send(p.req(goipp.OpGetJobAttributes, ints("job-id", goipp.TagInteger, 99)), nil)); s != goipp.StatusErrorNotFound {
		t.Errorf("Get-Job-Attributes unknown: %v", s)
	}

	p.srv.StopAccepting()
	if s := status(p.send(p.req(goipp.OpPrintJob), fixture(t, "valid.pdf"))); s != goipp.StatusErrorNotAcceptingJobs {
		t.Errorf("Print-Job while shutting down: %v", s)
	}
	resp = p.send(p.req(goipp.OpGetPrinterAttributes, kw("requested-attributes", "printer-is-accepting-jobs")), nil)
	if v, _ := firstValue(resp.Printer, "printer-is-accepting-jobs"); v != "false" {
		t.Errorf("printer-is-accepting-jobs = %s", v)
	}
}

func TestStatusPage(t *testing.T) {
	p := newTestPrinter(t)
	p.send(p.req(goipp.OpPrintJob, strs("job-name", goipp.TagName, "<script>")), fixture(t, "valid.pdf"))
	resp, err := http.Get(p.ts.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(b), "air-hole @ test") || strings.Contains(string(b), "<script>") {
		t.Errorf("status page: %s", b)
	}
	resp, _ = http.Get(p.ts.URL + "/nope")
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("/nope: %d", resp.StatusCode)
	}
}

func logLogger(w io.Writer) *log.Logger { return log.New(w, "", 0) }
