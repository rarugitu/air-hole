package ipp

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/OpenPrinting/goipp"
)

// FuzzServeIPP feeds arbitrary request bodies to the printer: malformed
// input must produce an error response, never a panic (PRD N6).
func FuzzServeIPP(f *testing.F) {
	p := newTestPrinter(&testing.T{})
	seed := func(m *goipp.Message, doc []byte) {
		data, _ := m.EncodeBytes()
		f.Add(append(data, doc...))
	}
	seed(p.req(goipp.OpGetPrinterAttributes), nil)
	seed(p.req(goipp.OpPrintJob), []byte("%PDF-1.7\n%%EOF"))
	seed(p.req(goipp.OpCreateJob), nil)
	seed(p.req(goipp.OpSendDocument, ints("job-id", goipp.TagInteger, 1), boolean("last-document", true)), []byte("UNIRAST"))
	f.Add([]byte{0x02, 0x00, 0x00, 0x0b, 0, 0, 0, 1, 0x03})
	f.Fuzz(func(t *testing.T, body []byte) {
		req := httptest.NewRequest(http.MethodPost, "/ipp/print", bytes.NewReader(body))
		req.Header.Set("Content-Type", goipp.ContentType)
		p.srv.ServeHTTP(httptest.NewRecorder(), req)
	})
}
