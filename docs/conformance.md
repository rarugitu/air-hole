# IPP Everywhere conformance

air-hole is checked against the IPP Everywhere test suite that ships with
CUPS `ipptool` (`ipp-everywhere.test`, which includes `ipp-2.0.test` and
`ipp-1.1.test`). PRD §10 requires every test to pass except the known
exceptions listed below. `make smoke` runs the three suites (CI job
"ipptool end-to-end") and fails on any failure not listed here.

## Running it

```sh
make smoke      # needs ipptool (apt install cups-ipp-utils qpdf; ships with macOS)
```

To run the suite by hand:

```sh
make build
./bin/air-hole --mdns none --port 18631 -o /tmp/conf-out &
mkdir -p /tmp/conf
go run ./scripts/ippfixtures -pdf testdata/pdf/valid.pdf -o /tmp/conf \
  /usr/share/cups/ipptool/ipp-1.1.test /usr/share/cups/ipptool/ipp-2.0.test \
  /usr/share/cups/ipptool/ipp-everywhere.test
ipptool -I -t -f testdata/pdf/valid.pdf ipp://localhost:18631/ipp/print /tmp/conf/ipp-everywhere.test
```

### Why the suites run from a copy

`ipptool` 2.4 stops parsing a test file as soon as a `FILE` it names can't
be read, even when the test would be skipped (`SKIP-IF-MISSING`,
`SKIP-IF-NOT-DEFINED`). The CUPS packages don't ship the documents the suites
print (`document-a4.pdf`, `color.jpg`, the PWG raster samples), so run from
`/usr/share/cups/ipptool` the suites stop partway and silently skip every
later test. `scripts/ippfixtures` copies the test files and creates every
document they name next to them:

- `*.pdf`: a copy of `testdata/pdf/valid.pdf`.
- `color.jpg`, `gray.jpg`: generated JPEGs.
- `pwg-raster-samples-300dpi/{srgb-8,sgray-8}/*.pwg`: generated PWG raster
  documents (one or two pages, A4, Letter or 4×6 in, matching the sample
  names), for the resolution and types air-hole advertises. The official PWG
  sample files are a separate download; these stand in for them.
- Everything else (PostScript, PWG samples at other resolutions or types):
  empty placeholders. Their tests are skipped at run time because air-hole
  doesn't advertise those formats, resolutions or types.

## Result

With the current build, against `ipptool` 2.4.10:

| Suite | Passed | Skipped | Known exceptions |
|---|---|---|---|
| `ipp-1.1.test` | 32 | 34 | 0 |
| `ipp-2.0.test` | 33 | 34 | 0 |
| `ipp-everywhere.test` (includes the two above) | 56 | 444 | 0 |

"PWG 5100.14 section 5.1/5.2 - Required Operations and Attributes" passes,
so the printer attribute set is complete. Skipped tests cover optional
features air-hole doesn't advertise: copies > 1, duplex, 2-up, job sheets,
Hold-Job, Print-URI/Send-URI, PostScript, `deflate` compression, and PWG
raster resolutions and types other than 300 dpi `srgb_8`/`sgray_8`.

## Known exceptions

None. `KNOWN_FAILURES` in `scripts/smoke.sh` is empty: every test that runs
passes, including the JPEG and PWG raster print tests.

## Notes on advertised attributes

The suite requires some attributes that a PDF printer can only partly back:

- `page-ranges-supported` is `true` and `page-ranges` is accepted on
  job creation (it's no longer returned as unsupported). The suite requires
  `true` for PDF printers. For PDF documents the saved file contains only the
  selected pages; ranges that select no page fail the job. Raster and JPEG
  clients send only the pages they print.
- `overrides-supported` is `document-number`, `document-numbers`, `pages`.
  `document-numbers` is the PWG 5100.6 keyword; the suite (and
  `ippeveprinter`) check for `document-number`, so both are listed. The
  `overrides` job attribute is accepted and ignored.
- `printer-supply` / `printer-supply-description` describe one virtual
  supply, "Disk space", always at 100 %; `printer-supply-info-uri` is the
  status page.
- `printer-icons` are PNGs at 48, 128 and 512 px served at `/icon-48.png`,
  `/icon-128.png` and `/icon-512.png` (`internal/web`, regenerate with
  `go generate ./internal/web/`).

The full Get-Printer-Attributes response is pinned by golden files in
`internal/ipp/testdata/golden/` (time-varying values masked);
`go test ./internal/ipp/ -update` rewrites them after an intended change.
