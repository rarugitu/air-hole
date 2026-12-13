package ipp

import (
	"bytes"
	"flag"
	"image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/OpenPrinting/goipp"

	"github.com/rarugitu/air-hole/internal/capability"
	"github.com/rarugitu/air-hole/internal/web"
)

var update = flag.Bool("update", false, "rewrite the golden files in testdata/golden")

// goldenHost is the Host header of golden requests, so that URIs in the
// response don't depend on the test server's port.
const goldenHost = "localhost:8631"

// timeVarying are printer attributes whose values change from run to run;
// the golden test masks them.
var timeVarying = map[string]bool{
	"printer-config-change-date-time": true,
	"printer-current-time":            true,
	"printer-state-change-date-time":  true,
	"printer-state-change-time":       true,
	"printer-up-time":                 true,
}

func maskTimeVarying(attrs goipp.Attributes) {
	epoch := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	for i, a := range attrs {
		if !timeVarying[a.Name] {
			continue
		}
		for j, v := range a.Values {
			switch v.T {
			case goipp.TagDateTime:
				attrs[i].Values[j].V = goipp.Time{Time: epoch}
			case goipp.TagInteger:
				attrs[i].Values[j].V = goipp.Integer(0)
			}
		}
	}
}

func TestGoldenGetPrinterAttributes(t *testing.T) {
	for _, tc := range []struct {
		golden    string
		requested []string
	}{
		{"get-printer-attributes.txt", nil},
		{"get-printer-attributes-job-template.txt", []string{"job-template"}},
	} {
		t.Run(tc.golden, func(t *testing.T) {
			p := newTestPrinter(t)
			var extra []goipp.Attribute
			if tc.requested != nil {
				extra = append(extra, kw("requested-attributes", tc.requested...))
			}
			req := p.req(goipp.OpGetPrinterAttributes, extra...)
			req.Operation[2] = strs("printer-uri", goipp.TagURI, "ipp://"+goldenHost+capability.ResourcePath)
			resp := p.sendHost(req, goldenHost)
			maskTimeVarying(resp.Printer)
			f := goipp.NewFormatter()
			f.FmtResponse(resp)
			got := f.Bytes()

			path := filepath.Join("testdata", "golden", tc.golden)
			if *update {
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, got, 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("%v (run go test ./internal/ipp/ -update to create it)", err)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("Get-Printer-Attributes response differs from %s; if the change is intended, run go test ./internal/ipp/ -update\n%s",
					path, lineDiff(string(want), string(got)))
			}
		})
	}
}

// sendHost sends m with the given HTTP Host header.
func (p *testPrinter) sendHost(m *goipp.Message, host string) *goipp.Message {
	p.t.Helper()
	data, err := m.EncodeBytes()
	if err != nil {
		p.t.Fatal(err)
	}
	hr, _ := http.NewRequest(http.MethodPost, p.ts.URL+capability.ResourcePath, bytes.NewReader(data))
	hr.Host = host
	hr.Header.Set("Content-Type", goipp.ContentType)
	resp, err := http.DefaultClient.Do(hr)
	if err != nil {
		p.t.Fatal(err)
	}
	defer resp.Body.Close()
	out := &goipp.Message{}
	if err := out.Decode(resp.Body); err != nil {
		p.t.Fatal(err)
	}
	return out
}

// lineDiff lists the lines only in want (-) and only in got (+).
func lineDiff(want, got string) string {
	count := map[string]int{}
	for _, l := range bytes.Split([]byte(want), []byte("\n")) {
		count[string(l)]++
	}
	var b bytes.Buffer
	for _, l := range bytes.Split([]byte(got), []byte("\n")) {
		if count[string(l)] > 0 {
			count[string(l)]--
		} else {
			b.WriteString("+ " + string(l) + "\n")
		}
	}
	for _, l := range bytes.Split([]byte(want), []byte("\n")) {
		if count[string(l)] > 0 {
			count[string(l)]--
			b.WriteString("- " + string(l) + "\n")
		}
	}
	return b.String()
}

func TestPrinterIcons(t *testing.T) {
	p := newTestPrinter(t)
	resp := p.send(p.req(goipp.OpGetPrinterAttributes, kw("requested-attributes", "printer-icons")), nil)
	uris := allValues(resp.Printer, "printer-icons")
	if len(uris) != len(web.IconSizes) {
		t.Fatalf("printer-icons = %v", uris)
	}
	for i, n := range web.IconSizes {
		r, err := http.Get(p.ts.URL + web.IconPath(n))
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(r.Body)
		r.Body.Close()
		if r.StatusCode != http.StatusOK || r.Header.Get("Content-Type") != "image/png" {
			t.Fatalf("%s: HTTP %d %s", uris[i], r.StatusCode, r.Header.Get("Content-Type"))
		}
		cfg, err := png.DecodeConfig(bytes.NewReader(body))
		if err != nil || cfg.Width != n || cfg.Height != n {
			t.Errorf("%s: %dx%d, %v", uris[i], cfg.Width, cfg.Height, err)
		}
	}
}

func TestPageRangesAccepted(t *testing.T) {
	p := newTestPrinter(t)
	req := p.req(goipp.OpValidateJob, boolean("ipp-attribute-fidelity", true))
	req.Job = goipp.Attributes{rng("page-ranges", 1, 2)}
	if s := status(p.send(req, nil)); s != goipp.StatusOk {
		t.Errorf("Validate-Job with page-ranges: %s", s)
	}
}
