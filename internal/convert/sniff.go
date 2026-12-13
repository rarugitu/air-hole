// Package convert turns received documents into viewable PDFs (PRD §6.3).
package convert

import "bytes"

// Document formats air-hole accepts.
const (
	PDF         = "application/pdf"
	URF         = "image/urf"
	PWGRaster   = "image/pwg-raster"
	JPEG        = "image/jpeg"
	OctetStream = "application/octet-stream"
)

// SniffLen is how many leading bytes Sniff needs to recognize any format.
const SniffLen = 1024

// Sniff detects the format from the first bytes of a document (F-H1). It
// returns "" if the format isn't one air-hole accepts.
func Sniff(head []byte) string {
	switch {
	case bytes.HasPrefix(head, []byte("UNIRAST")):
		return URF
	case bytes.HasPrefix(head, []byte("RaS2")):
		return PWGRaster
	case bytes.HasPrefix(head, []byte{0xFF, 0xD8, 0xFF}):
		return JPEG
	}
	// PDF readers accept the header anywhere in the first 1024 bytes.
	if len(head) > SniffLen {
		head = head[:SniffLen]
	}
	if bytes.Contains(head, []byte("%PDF-")) {
		return PDF
	}
	return ""
}

// Ext is the file extension used for a format in --dump captures.
func Ext(format string) string {
	switch format {
	case PDF:
		return "pdf"
	case URF:
		return "urf"
	case PWGRaster:
		return "pwg"
	case JPEG:
		return "jpg"
	}
	return "bin"
}

// Short is the format name shown in the console log.
func Short(format string) string {
	switch format {
	case PDF:
		return "PDF"
	case URF:
		return "URF"
	case PWGRaster:
		return "PWG"
	case JPEG:
		return "JPEG"
	}
	return format
}
