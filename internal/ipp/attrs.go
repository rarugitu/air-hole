package ipp

import (
	"strings"
	"time"

	"github.com/OpenPrinting/goipp"

	"github.com/rarugitu/air-hole/internal/capability"
	"github.com/rarugitu/air-hole/internal/web"
)

// Attribute helpers.

func kw(name string, vals ...string) goipp.Attribute { return strs(name, goipp.TagKeyword, vals...) }

func strs(name string, tag goipp.Tag, vals ...string) goipp.Attribute {
	a := goipp.Attribute{Name: name}
	for _, v := range vals {
		a.Values.Add(tag, goipp.String(v))
	}
	return a
}

func ints(name string, tag goipp.Tag, vals ...int) goipp.Attribute {
	a := goipp.Attribute{Name: name}
	for _, v := range vals {
		a.Values.Add(tag, goipp.Integer(v))
	}
	return a
}

func boolean(name string, v bool) goipp.Attribute {
	return goipp.MakeAttr(name, goipp.TagBoolean, goipp.Boolean(v))
}

func rng(name string, lo, hi int) goipp.Attribute {
	return goipp.MakeAttr(name, goipp.TagRange, goipp.Range{Lower: lo, Upper: hi})
}

func res(name string, dpi int) goipp.Attribute {
	return goipp.MakeAttr(name, goipp.TagResolution, goipp.Resolution{Xres: dpi, Yres: dpi, Units: goipp.UnitsDpi})
}

func octets(name string, vals ...string) goipp.Attribute {
	a := goipp.Attribute{Name: name}
	for _, v := range vals {
		a.Values.Add(goipp.TagString, goipp.Binary(v))
	}
	return a
}

func dateTime(name string, t time.Time) goipp.Attribute {
	return goipp.MakeAttr(name, goipp.TagDateTime, goipp.Time{Time: t})
}

func noValue(name string) goipp.Attribute {
	return goipp.MakeAttr(name, goipp.TagNoValue, goipp.Void{})
}

func collections(name string, cols ...goipp.Collection) goipp.Attribute {
	a := goipp.Attribute{Name: name}
	for _, c := range cols {
		a.Values.Add(goipp.TagBeginCollection, c)
	}
	return a
}

func mediaSize(m capability.Media) goipp.Collection {
	return goipp.Collection{
		ints("x-dimension", goipp.TagInteger, m.Width),
		ints("y-dimension", goipp.TagInteger, m.Height),
	}
}

func mediaCol(m capability.Media, margin int) goipp.Collection {
	return goipp.Collection{
		collections("media-size", mediaSize(m)),
		ints("media-bottom-margin", goipp.TagInteger, margin),
		ints("media-left-margin", goipp.TagInteger, margin),
		ints("media-right-margin", goipp.TagInteger, margin),
		ints("media-top-margin", goipp.TagInteger, margin),
		kw("media-source", "auto"),
		kw("media-type", "stationery"),
	}
}

// Supported operations (operations-supported).
var operations = []goipp.Op{
	goipp.OpPrintJob,
	goipp.OpValidateJob,
	goipp.OpCreateJob,
	goipp.OpSendDocument,
	goipp.OpCancelJob,
	goipp.OpGetJobAttributes,
	goipp.OpGetJobs,
	goipp.OpGetPrinterAttributes,
	goipp.OpCancelMyJobs,
	goipp.OpCloseJob,
	goipp.OpIdentifyPrinter,
}

// templateAttrs are the job template attributes; their -default,
// -supported and -ready printer attributes form the "job-template" group.
var templateAttrs = []string{
	"copies", "media", "media-col", "sides", "print-color-mode", "print-quality",
	"printer-resolution", "print-scaling", "orientation-requested", "output-bin",
	"print-content-optimize", "page-ranges", "multiple-document-handling", "finishings",
}

func isTemplateAttr(name string) bool {
	for _, t := range templateAttrs {
		if strings.HasPrefix(name, t+"-") {
			rest := strings.TrimPrefix(name, t+"-")
			if rest == "default" || rest == "supported" || rest == "ready" || rest == "database" {
				return true
			}
		}
	}
	return false
}

// printerState holds the per-request values that go into the printer
// attributes.
type printerState struct {
	host       string // host[:port] the client used
	queued     int
	processing bool
	accepting  bool
}

// printerAttributes builds the full printer attribute set (F-I4).
func (s *Server) printerAttributes(st printerState) goipp.Attributes {
	cfg := s.cfg
	paper, _ := capability.LookupMedia(cfg.Paper)
	printerURI := "ipp://" + st.host + capability.ResourcePath
	moreInfo := "http://" + st.host + "/"

	var mediaKw []string
	var sizes, db []goipp.Collection
	for _, m := range capability.MediaSupported {
		mediaKw = append(mediaKw, m.Keyword)
		sizes = append(sizes, mediaSize(m))
		for _, mg := range capability.Margins {
			db = append(db, mediaCol(m, mg))
		}
	}
	opInts := make([]int, len(operations))
	for i, op := range operations {
		opInts[i] = int(op)
	}
	state := 3 // idle
	if st.processing {
		state = 4
	}
	upSince := s.started
	maxKB := int(s.cfg.MaxDocument / 1024)
	var icons []string
	for _, n := range web.IconSizes {
		icons = append(icons, "http://"+st.host+web.IconPath(n))
	}

	return goipp.Attributes{
		strs("charset-configured", goipp.TagCharset, "utf-8"),
		strs("charset-supported", goipp.TagCharset, "utf-8"),
		boolean("color-supported", true),
		ints("finishings-default", goipp.TagEnum, 3),
		ints("finishings-supported", goipp.TagEnum, 3),
		kw("compression-supported", "none", "gzip"),
		ints("copies-default", goipp.TagInteger, 1),
		rng("copies-supported", 1, 1),
		strs("document-format-default", goipp.TagMimeType, "application/octet-stream"),
		strs("document-format-supported", goipp.TagMimeType, capability.DocumentFormats...),
		strs("generated-natural-language-supported", goipp.TagLanguage, "en"),
		kw("identify-actions-default", "display"),
		kw("identify-actions-supported", "display"),
		kw("ipp-features-supported", "ipp-everywhere"),
		kw("ipp-versions-supported", "1.1", "2.0"),
		kw("job-creation-attributes-supported",
			"copies", "document-format", "job-name", "media", "media-col",
			"orientation-requested", "output-bin", "print-color-mode",
			"page-ranges", "print-content-optimize", "print-quality", "print-scaling",
			"printer-resolution", "sides"),
		boolean("job-ids-supported", true),
		rng("jpeg-k-octets-supported", 0, maxKB),
		rng("jpeg-x-dimension-supported", 0, 16384),
		rng("jpeg-y-dimension-supported", 1, 16384),
		ints("media-bottom-margin-supported", goipp.TagInteger, capability.Margins...),
		ints("media-left-margin-supported", goipp.TagInteger, capability.Margins...),
		ints("media-right-margin-supported", goipp.TagInteger, capability.Margins...),
		ints("media-top-margin-supported", goipp.TagInteger, capability.Margins...),
		collections("media-col-database", db...),
		collections("media-col-default", mediaCol(paper, 0)),
		collections("media-col-ready", mediaCol(paper, 0), mediaCol(paper, 423)),
		kw("media-col-supported", "media-bottom-margin", "media-left-margin",
			"media-right-margin", "media-size", "media-source", "media-top-margin", "media-type"),
		kw("media-default", paper.Keyword),
		kw("media-ready", paper.Keyword),
		collections("media-size-supported", sizes...),
		kw("media-source-supported", "auto"),
		kw("media-supported", mediaKw...),
		kw("media-type-supported", "stationery"),
		kw("multiple-document-handling-supported", "separate-documents-uncollated-copies"),
		boolean("multiple-document-jobs-supported", false),
		ints("multiple-operation-time-out", goipp.TagInteger, 60),
		kw("multiple-operation-time-out-action", "abort-job"),
		strs("natural-language-configured", goipp.TagLanguage, "en"),
		ints("operations-supported", goipp.TagEnum, opInts...),
		noValue("orientation-requested-default"),
		ints("orientation-requested-supported", goipp.TagEnum, 3, 4, 5, 6),
		kw("output-bin-default", "face-up"),
		kw("output-bin-supported", "face-up"),
		// "document-numbers" is the PWG 5100.6 keyword; ipptool's
		// ipp-everywhere.test and ippeveprinter use "document-number".
		kw("overrides-supported", "document-number", "document-numbers", "pages"),
		boolean("page-ranges-supported", true),
		ints("pages-per-minute", goipp.TagInteger, 60),
		ints("pages-per-minute-color", goipp.TagInteger, 60),
		rng("pdf-k-octets-supported", 0, maxKB),
		kw("pdf-versions-supported", "adobe-1.3", "adobe-1.4", "adobe-1.5", "adobe-1.6", "adobe-1.7", "iso-32000-1_2008"),
		kw("pdl-override-supported", "attempted"),
		boolean("preferred-attributes-supported", false),
		kw("print-color-mode-default", "auto"),
		kw("print-color-mode-supported", "auto", "color", "monochrome"),
		kw("print-content-optimize-default", "auto"),
		kw("print-content-optimize-supported", "auto", "graphic", "photo", "text", "text-and-graphic"),
		ints("print-quality-default", goipp.TagEnum, 4),
		ints("print-quality-supported", goipp.TagEnum, 3, 4, 5),
		kw("print-rendering-intent-default", "auto"),
		kw("print-rendering-intent-supported", "auto"),
		kw("print-scaling-default", "auto"),
		kw("print-scaling-supported", "auto", "auto-fit", "fill", "fit", "none"),
		dateTime("printer-config-change-date-time", upSince),
		ints("printer-config-change-time", goipp.TagInteger, 1),
		dateTime("printer-current-time", time.Now()),
		strs("printer-device-id", goipp.TagText, "MFG:air-hole;MDL:PDF Printer;CMD:PDF,URF,PWGRaster,JPEG;"),
		strs("printer-dns-sd-name", goipp.TagName, cfg.Name),
		strs("printer-firmware-name", goipp.TagName, "air-hole"),
		strs("printer-firmware-string-version", goipp.TagText, cfg.Version),
		octets("printer-firmware-version", cfg.Version),
		goipp.MakeAttr("printer-geo-location", goipp.TagUnknown, goipp.Void{}),
		kw("printer-get-attributes-supported", "document-format"),
		strs("printer-icons", goipp.TagURI, icons...),
		strs("printer-info", goipp.TagText, cfg.Name),
		octets("printer-input-tray", "type=other;mediafeed=0;mediaxfeed=0;maxcapacity=-2;level=-2;status=0;name=auto;"),
		boolean("printer-is-accepting-jobs", st.accepting),
		kw("printer-kind", "document", "photo"),
		strs("printer-location", goipp.TagText, ""),
		strs("printer-make-and-model", goipp.TagText, capability.MakeAndModel),
		strs("printer-more-info", goipp.TagURI, moreInfo),
		strs("printer-name", goipp.TagName, cfg.Name),
		strs("printer-organization", goipp.TagText, ""),
		strs("printer-organizational-unit", goipp.TagText, ""),
		octets("printer-output-tray", "type=unRemovableBin;maxcapacity=-2;remaining=-2;status=0;name=face-up;stackingorder=firstToLast;pagedelivery=faceUp;"),
		res("printer-resolution-default", capability.Resolution),
		res("printer-resolution-supported", capability.Resolution),
		ints("printer-state", goipp.TagEnum, state),
		dateTime("printer-state-change-date-time", s.stateChanged()),
		ints("printer-state-change-time", goipp.TagInteger, s.upTimeAt(s.stateChanged())),
		strs("printer-state-message", goipp.TagText, stateMessage(st)),
		kw("printer-state-reasons", "none"),
		// The supply is the virtual "paper" of a PDF printer: disk space.
		octets("printer-supply", "index=1;class=unknown;type=other;unit=percent;level=100;colorantname=unknown;"),
		strs("printer-supply-description", goipp.TagText, "Disk space"),
		strs("printer-supply-info-uri", goipp.TagURI, moreInfo),
		ints("printer-up-time", goipp.TagInteger, s.upTime()),
		strs("printer-uri-supported", goipp.TagURI, printerURI),
		strs("printer-uuid", goipp.TagURI, "urn:uuid:"+cfg.UUID),
		res("pwg-raster-document-resolution-supported", capability.Resolution),
		kw("pwg-raster-document-sheet-back", "normal"),
		kw("pwg-raster-document-type-supported", capability.PWGRasterTypes...),
		ints("queued-job-count", goipp.TagInteger, st.queued),
		kw("sides-default", "one-sided"),
		kw("sides-supported", "one-sided"),
		kw("uri-authentication-supported", "none"),
		kw("uri-security-supported", "none"),
		kw("urf-supported", capability.URF...),
		kw("which-jobs-supported", "completed", "not-completed", "all"),
	}
}

func stateMessage(st printerState) string {
	switch {
	case !st.accepting:
		return "Shutting down"
	case st.processing:
		return "Saving a job as PDF"
	}
	return "Ready to save jobs as PDF"
}

// filterAttrs applies requested-attributes (RFC 8011 §4.2.5.1).
func filterAttrs(all goipp.Attributes, requested []string) goipp.Attributes {
	if len(requested) == 0 {
		return all
	}
	want := map[string]bool{}
	var allGroup, description, template bool
	for _, r := range requested {
		switch r {
		case "all":
			allGroup = true
		case "printer-description":
			description = true
		case "job-template":
			template = true
		default:
			want[r] = true
		}
	}
	if allGroup {
		return all
	}
	var out goipp.Attributes
	for _, a := range all {
		isTpl := isTemplateAttr(a.Name)
		if want[a.Name] || (template && isTpl) || (description && !isTpl) {
			out = append(out, a)
		}
	}
	return out
}
