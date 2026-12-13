// Package capability is the single source of truth for what the printer
// supports: media, formats and resolutions. Both the IPP printer attributes
// and the DNS-SD TXT record are generated from it, so they can't drift apart
// (PRD F-D2, F-I4).
package capability

import (
	"crypto/sha1"
	"fmt"
	"os"
	"strings"
)

// Media is one paper size, in hundredths of millimeters (IPP units).
type Media struct {
	Keyword string // PWG 5101.1 self-describing name
	Width   int
	Height  int
}

// MediaSupported lists the paper sizes offered to clients (F-I4).
var MediaSupported = []Media{
	{"iso_a4_210x297mm", 21000, 29700},
	{"iso_a5_148x210mm", 14800, 21000},
	{"iso_a3_297x420mm", 29700, 42000},
	{"na_letter_8.5x11in", 21590, 27940},
	{"na_legal_8.5x14in", 21590, 35560},
	{"na_ledger_11x17in", 27940, 43180},
	{"na_index-4x6_4x6in", 10160, 15240},
	{"na_5x7_5x7in", 12700, 17780},
	{"om_small-photo_100x150mm", 10000, 15000},
}

// Margins are the supported values for every edge, in hundredths of mm.
// 0 (borderless) is the default, so clients don't shrink content to fit
// margins a file doesn't have.
var Margins = []int{0, 423}

// Paper defaults selectable with --paper.
const (
	A4     = "iso_a4_210x297mm"
	Letter = "na_letter_8.5x11in"
)

// DocumentFormats lists the accepted formats, in advertising order.
var DocumentFormats = []string{
	"application/pdf",
	"image/urf",
	"image/pwg-raster",
	"image/jpeg",
	"application/octet-stream",
}

// Resolution is the only raster resolution offered (dpi).
const Resolution = 300

// URF lists the Apple raster capabilities (urf-supported and the TXT URF key).
var URF = []string{"V1.4", "W8", "SRGB24", "CP1", "RS300", "IS1", "MT1"}

// PWGRasterTypes lists pwg-raster-document-type-supported.
var PWGRasterTypes = []string{"srgb_8", "sgray_8"}

// MakeAndModel is printer-make-and-model and the TXT ty key.
const MakeAndModel = "air-hole PDF Printer"

// ResourcePath is the IPP endpoint (TXT rp key without the leading slash).
const ResourcePath = "/ipp/print"

// LookupMedia finds a media size by keyword.
func LookupMedia(keyword string) (Media, bool) {
	for _, m := range MediaSupported {
		if m.Keyword == keyword {
			return m, true
		}
	}
	return Media{}, false
}

// letterRegions use US Letter as the default paper size.
var letterRegions = map[string]bool{
	"US": true, "CA": true, "MX": true, "PH": true, "CL": true, "CO": true,
	"VE": true, "CR": true, "GT": true, "PR": true, "SV": true, "PA": true,
}

// DefaultPaper picks A4 or Letter from the locale environment
// (LC_ALL, LC_PAPER, LANG), falling back to A4.
func DefaultPaper(getenv func(string) string) string {
	if getenv == nil {
		getenv = os.Getenv
	}
	for _, k := range []string{"LC_ALL", "LC_PAPER", "LANG"} {
		v := getenv(k)
		if v == "" {
			continue
		}
		// e.g. en_US.UTF-8, pl_PL@euro
		v, _, _ = strings.Cut(v, ".")
		v, _, _ = strings.Cut(v, "@")
		if _, region, ok := strings.Cut(v, "_"); ok {
			if letterRegions[strings.ToUpper(region)] {
				return Letter
			}
			return A4
		}
	}
	return A4
}

// StableUUID derives a UUIDv5 from the host name and printer name, so the
// printer keeps its identity across restarts (F-D4). It returns the bare
// form, e.g. 2f1c3c2e-…; printer-uuid prefixes it with "urn:uuid:".
func StableUUID(hostname, printerName string) string {
	// Namespace: the RFC 4122 URL namespace.
	ns := []byte{0x6b, 0xa7, 0xb8, 0x11, 0x9d, 0xad, 0x11, 0xd1, 0x80, 0xb4, 0x00, 0xc0, 0x4f, 0xd4, 0x30, 0xc8}
	h := sha1.New()
	h.Write(ns)
	h.Write([]byte("air-hole:" + strings.ToLower(hostname) + ":" + printerName))
	s := h.Sum(nil)[:16]
	s[6] = (s[6] & 0x0f) | 0x50
	s[8] = (s[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", s[0:4], s[4:6], s[6:8], s[8:10], s[10:16])
}

// TXTParams are the per-run values that go into the TXT record.
type TXTParams struct {
	Hostname string // shown as "note"
	AdminURL string // http://host.local:port/
	UUID     string // bare UUID
}

// TXT builds the DNS-SD TXT record for _ipp._tcp (F-D2) as key=value pairs.
func TXT(p TXTParams) []string {
	pdl := make([]string, 0, len(DocumentFormats))
	for _, f := range DocumentFormats {
		if f != "application/octet-stream" {
			pdl = append(pdl, f)
		}
	}
	return []string{
		"txtvers=1",
		"qtotal=1",
		"rp=" + strings.TrimPrefix(ResourcePath, "/"),
		"ty=" + MakeAndModel,
		"product=(air-hole)",
		"note=" + p.Hostname,
		"adminurl=" + p.AdminURL,
		"pdl=" + strings.Join(pdl, ","),
		"URF=" + strings.Join(URF, ","),
		"Color=T",
		"Duplex=F",
		"kind=document,photo",
		"PaperMax=tabloid-A3",
		"UUID=" + p.UUID,
		"Transparent=T",
		"Binary=T",
		"air=none",
	}
}
