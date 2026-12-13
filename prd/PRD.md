# air-hole — PRD

**AirPrint-compatible virtual printer that saves every print job as a PDF.**

| | |
|---|---|
| Status | Draft v1 |
| Date | 2026-12-13 |
| Owner | rarugitu |
| Target platforms (host) | macOS 14+ (arm64, amd64), Linux (arm64, amd64) |
| Target clients | iOS / iPadOS, macOS, Android |

---

## 1. Problem

Phones and tablets can "print" to any AirPrint printer on the LAN, but there's no simple, cross-platform way to *print to a file on your computer*. Today you'd need one of the following:

- a full CUPS setup with a PDF backend (`cups-pdf`): system-wide install, root, a permanent daemon, Linux only;
- a macOS-only GUI app (paid or unmaintained);
- a share sheet / AirDrop flow, which isn't available from every app and doesn't give you the *print-rendered* layout (e.g. web pages, boarding passes, receipts, invoices).

## 2. Solution summary

`air-hole` is a single binary you run **on demand from a terminal** on macOS or Linux. While it runs, it advertises itself on the local network as an AirPrint / IPP Everywhere printer. Every job it receives is written as a PDF into the current directory, and the file path is logged. The client sends whatever format it chooses (PDF, Apple raster, PWG raster or JPEG). The result is always a PDF that standard apps open and display: a PDF stays as it is, a JPEG is printed as a page, and raster pages become PDF pages. Ctrl+C withdraws the printer from the network and exits. There's no daemon, no install step and no root.

```
$ cd ~/Desktop/receipts && air-hole
air-hole 0.1.0 · AirPrint → PDF
  printer  "air-hole @ mbp"            advertised via mDNSResponder
  url      ipp://mbp.local:8631/ipp/print
  saving   /Users/me/Desktop/receipts
  accepts  PDF (vector) · Apple raster · PWG raster · JPEG
Ready. Print from any iPhone, iPad, Mac or Android device on this network. Ctrl+C to stop.

20:38:12  job 1  192.168.1.23  "Boarding pass"  PDF 2p  184 KB  → 2026-12-13_203812_Boarding-pass.pdf
20:41:05  job 2  192.168.1.40  "IMG_4411"       JPEG 1p 2.1 MB  → 2026-12-13_204105_IMG_4411.pdf
^C
Withdrawn from network. 2 jobs saved.
```

## 3. Goals and non-goals

### Goals (v1)

1. **Zero-setup discovery.** The printer appears in the iOS/iPadOS/macOS print dialog within about 5 s of starting `air-hole`, with no pairing or configuration on the client.
2. **Every job becomes a viewable PDF.** Whatever the client sent, the saved file opens in standard PDF apps (Preview, Acrobat Reader, browser viewers, Evince/Okular) and shows what was printed. The client picks the format. air-hole converts, re-encodes or re-renders whenever that's needed for the PDF to be viewable, and keeps a client's PDF unchanged when it already is.
3. **On-demand console UX.** It runs in the foreground, logs one line per job and exits cleanly on Ctrl+C. Nothing is left behind (no services, no config files, no stale printer entries on the LAN).
4. **One static binary** for darwin/linux × amd64/arm64 with no runtime dependencies beyond what the OS ships.
5. **Standards-compliant enough** to pass the IPP Everywhere `ipptool` test suite, which also makes it work from Android (Mopria / Default Print Service).

### Non-goals (v1)

- Running as a background daemon / launchd / systemd service.
- Windows as a host.
- Forwarding jobs to a physical printer, or integrating with the host's CUPS queues.
- Authentication, TLS (`ipps`), and access control beyond "who's on the LAN" (see §9).
- Post-processing: merging, OCR, compression, cloud upload. Opening or acting on the file after save is deferred (see §13).
- Discovery across subnets (wide-area Bonjour / DNS-SD over unicast DNS).
- A GUI or tray icon.

## 4. Users and use cases

| # | User story |
|---|---|
| U1 | As an iPhone user I want to "print" a web page, receipt or boarding pass straight into a folder on my laptop, so I get a clean PDF without emailing it to myself. |
| U2 | As a Mac user I want a printer I can pick from any app's print dialog, beyond the built-in "Save as PDF", so it works the same from my phone, tablet and other machines on the LAN. |
| U3 | As a Linux user I want an AirPrint target that needs no CUPS configuration or root, and that I start only when I need it. |
| U4 | As an Android user I want the same printer to show up in the system print dialog. |
| U5 | As a developer testing printing from an iOS/Android app I want a printer that captures exactly what the app sends, with verbose logs of the IPP exchange. |

## 5. Decisions (Q&A)

Decisions made with the product owner while writing this PRD:

| Question | Decision | Rationale / consequence |
|---|---|---|
| Implementation stack? | **Go, single static binary** | Cross-compiles to all four targets with `CGO_ENABLED=0`. Mature IPP wire library (`OpenPrinting/goipp`). Pure-Go D-Bus for Avahi. |
| Default output location? | **Current working directory**, overridable with `-o DIR` | Fits run-on-demand use: `cd` where you want the files, then run. |
| Extra stop modes (`--once`, `--idle-timeout`, `--jobs N`)? | **None in v1.** Ctrl+C only. | Keeps v1 small. Listed as candidates in §13. |
| Access control? | **Open on the LAN, no auth** | It only runs while you're watching the console, and every job is logged with its source IP. `--interface` limits exposure (§8). |
| Distribution? | **GitHub Releases only** (prebuilt binaries + checksums) | No Homebrew tap. `go install` works but isn't documented as the primary path. macOS quarantine has to be handled in the docs (§11). |
| File naming? | **`<YYYY-MM-DD_HHMMSS>_<job-name>.pdf`** | Sorts chronologically, keeps the document title, can't collide except within the same second (then gets a `_2` suffix). |
| Post-save actions (`--open`, `--exec`, notification)? | **None in v1.** Log the path only. | Candidates in §13. |
| Which format do clients send, and what's in the saved file? | **Whatever they choose; the output is always a PDF that standard apps can open and display.** | No format is preferred (no `document-format-preferred`). Viewability is the hard requirement, and converting or re-rendering is allowed whenever it's needed. PDF stays the same, JPEG is printed as a page, raster pages become PDF pages (F-H0). |
| What if an incoming PDF won't open in standard apps? | **Make it viewable (repair or re-render). If that's impossible, or the PDF needs a password to open, fail the job.** | The client shows a print error and can retry. Nothing unviewable is written to the output dir (F-H2). |
| Client verification targets? | **iOS/iPadOS, macOS, Android** | Linux CUPS desktops and Windows aren't verified in v1, but should work because they follow the same standard. |

## 6. Functional requirements

### 6.1 Discovery (DNS-SD / mDNS)

- **F-D1** Register service type `_ipp._tcp` with subtype `_universal._sub._ipp._tcp` (iOS AirPrint browses this subtype). Instance name defaults to `air-hole @ <short-hostname>` and can be overridden with `--name`. Name conflicts are resolved by the mDNS backend (e.g. `air-hole @ mbp (2)`).
- **F-D2** Publish this TXT record (values are derived from the same capability table as the IPP attributes, so they never drift apart):

  | Key | Value (illustrative) |
  |---|---|
  | `txtvers` | `1` |
  | `qtotal` | `1` |
  | `rp` | `ipp/print` |
  | `ty` | `air-hole PDF Printer` |
  | `product` | `(air-hole)` |
  | `note` | `<hostname>` |
  | `adminurl` | `http://<host>.local:<port>/` |
  | `pdl` | `application/pdf,image/urf,image/pwg-raster,image/jpeg` |
  | `URF` | `V1.4,W8,SRGB24,CP1,RS300,IS1,MT1` (generated from `urf-supported`) |
  | `Color` | `T` |
  | `Duplex` | `F` |
  | `kind` | `document,photo` |
  | `PaperMax` | `tabloid-A3` (A3 and Tabloid are the largest sizes offered) |
  | `UUID` | stable UUID (F-D4) |
  | `Transparent` / `Binary` | `T` / `T` |
  | `air` | `none` (no authentication) |

- **F-D3** Withdraw the registration on shutdown, so clients drop the printer immediately instead of waiting for the record to expire.
- **F-D4** `printer-uuid` / `UUID` is a **stable UUIDv5** derived from hostname + printer name. Restarting `air-hole` therefore shows up as the same printer and doesn't litter clients' recent-printer lists.
- **F-D5** Choosing an mDNS backend (`--mdns auto|dns-sd|avahi|builtin|none`, default `auto`; `none` advertises nothing and is for tests and CI):

  | Host | `auto` picks | Mechanism |
  |---|---|---|
  | macOS | `dns-sd` | Spawn `/usr/bin/dns-sd -R <name> _ipp._tcp,_universal local <port> <txt…>` as a child process, so the system mDNSResponder owns the registration. Kill the child to withdraw. No cgo needed. |
  | Linux with `avahi-daemon` running (D-Bus name `org.freedesktop.Avahi` present) | `avahi` | Register an EntryGroup over D-Bus (pure Go `godbus`), including the subtype. Free the group to withdraw. |
  | Linux without Avahi | `builtin` | Embedded Go mDNS responder bound to UDP 5353 on the selected interfaces. |

  The startup banner states which backend is in use.

### 6.2 IPP server

- **F-I1** HTTP/1.1 server on TCP port **8631** by default (unprivileged, and doesn't clash with CUPS on 631). If 8631 is busy and `--port` wasn't given, fall back to a random free port with a warning (mDNS advertises whatever port is actually used). An explicit `--port` that's busy is a fatal error.
- **F-I2** IPP/1.1 and IPP/2.0 over `POST /ipp/print` with `Content-Type: application/ipp`. Request bodies are streamed, both chunked and with Content-Length; `Expect: 100-continue` is supported.
- **F-I3** Supported operations:

  | Operation | Notes |
  |---|---|
  | Get-Printer-Attributes | Full attribute set (F-I4). Honors `requested-attributes` and the `all` / `job-template` / `printer-description` / `media-col-database` groups. |
  | Validate-Job | Checks the format and job attributes without creating a job. |
  | Print-Job | Single-document job in one request. |
  | Create-Job + Send-Document | What iOS/macOS normally use. One document per job (`multiple-document-jobs-supported=false`). Handles `last-document=true` with an empty document. |
  | Cancel-Job | Removes the partial file. |
  | Get-Job-Attributes, Get-Jobs | Answered from an in-memory history of the last 100 jobs (`which-jobs` = `completed` / `not-completed`). |
  | Identify-Printer | Logs "🔔 identify requested by <ip>" to the console. |

- **F-I4** Printer attributes. The base set is the one required by **PWG 5100.14 (IPP Everywhere)** plus the AirPrint additions; `ippeveprinter`'s attribute set is the reference. Key values:

  | Attribute | Value |
  |---|---|
  | `document-format-supported` | `application/pdf`, `image/urf`, `image/pwg-raster`, `image/jpeg`, `application/octet-stream` |
  | `document-format-default` | `application/octet-stream` (auto-detect) |
  | `printer-make-and-model` | `air-hole PDF Printer` |
  | `printer-device-id` | `MFG:air-hole;MDL:PDF Printer;CMD:PDF,URF,PWGRaster,JPEG;` |
  | `media-supported` / `media-col-database` | A4, A5, A3, Letter, Legal, Tabloid, 4×6 in, 5×7 in, 10×15 cm |
  | `media-default` | From the host locale (US/CA/MX/PH → Letter, otherwise A4); `--paper` overrides |
  | `media-*-margin-supported` | `0` (borderless) **and** `423`. Default `0`, so the client doesn't shrink content into margins that a file doesn't have. |
  | `print-color-mode-supported` | `auto`, `color`, `monochrome` (default `auto`) |
  | `sides-supported` | `one-sided` |
  | `copies-supported` | `1-1` (a PDF has no copies; this avoids silently dropping a request) |
| `print-scaling-supported` | `auto`, `fit`, `fill`, `none` (default `auto`) |
  | `printer-resolution-supported` | 300 dpi (raster paths only) |
  | `pwg-raster-document-type-supported` | `srgb_8`, `sgray_8` |
  | `pwg-raster-document-resolution-supported` | 300 dpi |
  | `urf-supported` | `V1.4`, `W8`, `SRGB24`, `CP1`, `RS300`, `IS1`, `MT1-2-3-5-12` |
  | `compression-supported` | `none`, `gzip` |
  | `printer-icons` | `http://<host>:<port>/icon.png` (128 px and 512 px PNGs embedded in the binary) |
  | `printer-more-info` | `http://<host>:<port>/` |

- **F-I5** `GET /` serves a minimal read-only HTML status page (printer name, output directory, jobs in this session). It's the `adminurl` / `printer-more-info` target. There are no controls and nothing on it can be changed.
- **F-I6** Printer state: `idle` when no job is in flight, `processing` while one is being received. Jobs are processed one at a time; later jobs queue (`pending`).

### 6.3 Document handling

- **F-H0** **Output principle.** The destination is always one PDF per job, and its contents must be viewable by the user in standard PDF apps (F-H8). The client decides which advertised format to send; air-hole has no preference. Viewability is the hard requirement: air-hole converts, re-encodes or re-renders whenever needed. A client's PDF is kept unchanged when it's already viewable. The log line shows the format received and whether it was converted or repaired.

  | Received | Saved as |
  |---|---|
  | `application/pdf` | The same PDF, unchanged. Repaired or re-rendered only if it isn't viewable (F-H2). |
  | `image/urf`, `image/pwg-raster` | One PDF page per raster page, at the page size in the raster header (F-H3). |
  | `image/jpeg` | Printed as a page: placed on the job's media size and scaled according to `print-scaling` (F-H4). |

- **F-H1** The format comes from `document-format`. If that's `application/octet-stream` or absent, it's detected from magic bytes: `%PDF-` → PDF, `UNIRAST` → URF, `RaS2` → PWG raster, `FF D8 FF` → JPEG. Anything else is rejected with `client-error-document-format-not-supported`.
- **F-H2** **PDF.** The body streams to the `.part` file, then goes through a **viewability check**: the structure parses (header, xref/trailer, catalog, page tree), there's at least one page, and there's no encryption that requires a user password to open.
  - Check passes → the file is saved byte-for-byte.
  - Check fails → the PDF is repaired (xref rebuilt, broken objects dropped, rewritten) and checked again. If repair isn't enough, pages that can still be read are re-rendered into a new PDF.
  - Password-protected (needs a password to open) → the job fails straight away, with no repair attempt. A PDF with only an owner password (permission restrictions) opens without a prompt, so it counts as viewable and is saved.
  - Still not viewable after repair → the job ends `aborted` with `document-format-error`, so the client shows a print error. Nothing is written to the output dir; the raw data is kept only with `--dump`.
  - The log line shows the page count, plus `repaired` / `re-rendered` when that happened.
- **F-H3** **URF (Apple raster) → PDF** and **PWG raster → PDF.** Pages are decoded one at a time (PackBits-style line compression) and each page becomes one PDF page filled by a full-page image (Flate, `DeviceRGB` for sRGB and `DeviceGray` for gray). The page size comes from the raster header (pixels ÷ dpi), so the page has the physical size the client printed at. Memory is bounded to about one decoded page.
- **F-H4** **JPEG → printed as a page.** As a physical printer would, air-hole places the image on a page of the job's media size (`media` / `media-col`, otherwise the printer default):
  - `print-scaling`: `auto` (default) and `fit` keep the aspect ratio and center the image on the page; `fill` fills the page and crops the overflow; `none` places it at its own size (from its dpi, 300 dpi if unknown), centered.
  - The EXIF orientation is applied, so the image appears upright (PDF viewers ignore EXIF).
  - The JPEG is embedded as is (`DCTDecode`, with the color space and the Adobe CMYK inversion set correctly) when standard viewers can display it. Otherwise (e.g. 12-bit or arithmetic-coded JPEG), it's decoded and re-encoded.
- **F-H5** `compression=gzip` documents are decompressed while streaming.
- **F-H6** Maximum document size is **1 GiB** (`client-error-request-entity-too-large` beyond that), so a misbehaving client can't fill the disk.
- **F-H7** PDFs that air-hole creates (raster and JPEG paths) come from a minimal in-house PDF 1.7 writer: catalog, pages, image XObjects, and a document info dictionary with `Title` = job name and `Producer` = `air-hole <version>`. Checking and repairing incoming PDFs (F-H2) uses a PDF library (§8).
- **F-H8** **Viewer compatibility.** Every saved file opens without errors, warnings or password prompts, and displays every page upright at the right physical size, in: macOS Preview; Adobe Acrobat Reader; the built-in viewers in Chrome, Firefox (pdf.js) and Safari; and Evince/Okular (poppler). The page count matches what the client sent (raster/PDF) or one page per JPEG.

### 6.4 Output files

- **F-O1** Output directory: current working directory, or `-o/--output DIR` (created if missing). On startup, `air-hole` verifies the directory is writable and refuses to start if it isn't.
- **F-O2** Filename: `<YYYY-MM-DD_HHMMSS>_<job-name>.pdf` in local time, where the timestamp is when the job **completed**.
  - `job-name` sanitization: strip a trailing `.pdf`/`.jpg`/… extension; replace `/ \ : * ? " < > |`, control characters and runs of whitespace with `-`; strip leading dots and dashes; trim to 80 bytes on a UTF-8 boundary; keep other Unicode as is.
  - If the job name is empty or missing, use `untitled`.
  - If the name collides (same second, same name), append `_2`, `_3`, ….
- **F-O3** Writes are atomic. Data streams into a hidden `.air-hole-job<id>-<random>.part` file in the output directory (the final name depends on the completion time, so it isn't known yet), which is fsynced and renamed on success. On cancel, abort or Ctrl+C it's deleted. A crash can leave a `.part` file behind; a later run never reads, overwrites or deletes it.
- **F-O4** File mode is `0644`, subject to umask. Ownership is the user running `air-hole`.

### 6.5 CLI

```
air-hole [flags]

  -o, --output DIR        where PDFs are written            (default: current directory)
  -n, --name NAME         printer name shown to clients     (default: "air-hole @ <hostname>")
  -p, --port PORT         IPP/HTTP port                     (default: 8631, auto-fallback)
      --paper SIZE        default media: a4 | letter        (default: from locale)
  -i, --interface IFACE   bind + advertise only on IFACE    (repeatable; default: all non-loopback, up)
      --mdns BACKEND      auto | dns-sd | avahi | builtin | none   (default: auto)
  -v, --verbose           log every IPP operation and attribute summary
      --dump DIR          also save raw IPP requests/documents to DIR (troubleshooting)
      --version
  -h, --help
```

- **F-C1** Output format: the banner shown in §2, then one line per job (time, job id, client IP, job name, format, page count, size, output file). Errors go to stderr. Color is used only on a TTY, and `NO_COLOR` is respected.
- **F-C2** Shutdown: the **first Ctrl+C** (SIGINT/SIGTERM) withdraws the mDNS registration, stops accepting new jobs, lets an in-flight job finish for up to 10 s, then exits 0. A **second Ctrl+C** exits immediately and removes the partial file.
- **F-C3** Exit codes: `0` normal, `1` runtime/startup error (port busy with explicit `--port`, unwritable dir, no mDNS backend usable), `2` bad usage.
- **F-C4** No config file and no environment-variable configuration in v1. Flags only.
- **F-C5** Startup hints: if no usable non-loopback interface is up, say so. On Linux, if `firewalld`/`ufw` is active, print a one-line hint about allowing UDP 5353 and TCP `<port>`.

## 7. Non-functional requirements

| ID | Requirement |
|---|---|
| N1 | **Startup**: under 1 s to "Ready". Visible on an iPhone on the same Wi-Fi within 5 s (p90). |
| N2 | **Throughput**: PDF passthrough is limited by disk/network only. A 20-page URF job at 300 dpi converts in under 10 s on an M1 / 4-core x86. |
| N3 | **Memory**: under 50 MB RSS idle, under 200 MB while converting a raster job (one page buffered). |
| N4 | **Binary**: static (`CGO_ENABLED=0`), under 15 MB, for darwin/linux × amd64/arm64. |
| N5 | **No privileges**: never needs root. Never binds ports below 1024. Writes nothing outside the output dir (and `--dump`). |
| N6 | **Robustness**: raster decoders and the IPP parser are fuzzed (`go test -fuzz`). Malformed input yields an IPP error, never a panic or an out-of-bounds read. |
| N7 | **Portability**: macOS 14+ and current LTS distros (Ubuntu 24.04, Debian 12/13, Fedora 41+), both with and without `avahi-daemon`. |

## 8. Architecture

```mermaid
flowchart LR
  subgraph Client["iPhone / Mac / Android"]
    PD[Print dialog]
  end
  subgraph air-hole
    CLI[cmd/air-hole<br/>flags, banner, signals]
    ADV[mdns<br/>Advertiser iface]
    IPP[ipp<br/>HTTP handler + ops]
    JOBS[jobs<br/>queue + state + history]
    CONV[convert<br/>sniff · pdf passthrough<br/>urf/pwg/jpeg → pdf]
    OUT[output<br/>naming · atomic write]
  end
  MDNS[(mDNSResponder /<br/>Avahi / builtin)]
  FS[(output dir)]

  CLI --> ADV --> MDNS
  PD -- "browse _universal._sub._ipp._tcp" --> MDNS
  PD -- "IPP over HTTP :8631" --> IPP --> JOBS --> CONV --> OUT --> FS
  CLI --> IPP
```

### Repository layout

```
cmd/air-hole/         main: flag parsing, banner, signal handling, wiring
internal/capability/  single source of truth for media, formats and resolutions → IPP attrs + TXT
internal/ipp/         HTTP handler, request decode/encode (goipp), operation dispatch, attributes
internal/jobs/        job model (RFC 8011 states), serial worker, in-memory history (100)
internal/convert/     sniffing, pdf passthrough, urf + pwg decoders, jpeg wrap, minimal pdf writer
internal/output/      filename sanitization, collision handling, .part + rename
internal/mdns/        Advertiser interface; dnssd (exec), avahi (D-Bus), builtin
internal/web/         status page, icons (embed.FS)
testdata/             raster/jpeg/pdf fixtures, golden IPP responses
prd/                  product requirement documents (this PRD)
docs/                 design notes, conformance exceptions
scripts/smoke.sh      end-to-end test with CUPS ipptool (also run in CI)
Makefile              build, test, fuzz, dist (cross-compile), smoke
```

### Dependencies (candidates, confirmed in M0)

| Purpose | Library | Licence |
|---|---|---|
| IPP message encoding | `github.com/OpenPrinting/goipp` | BSD-2 |
| Avahi over D-Bus | `github.com/godbus/dbus/v5` | BSD-2 |
| Embedded mDNS responder | `github.com/brutella/dnssd` or `github.com/grandcat/zeroconf` (pick on subtype support + goodbye packets) | MIT |
| PDF check, repair and re-render of incoming PDFs (F-H2) | `github.com/pdfcpu/pdfcpu` (pure Go; M0 confirms it repairs the broken-PDF fixtures) | Apache-2.0 |
| CLI flags | stdlib `flag` or `github.com/spf13/pflag` | BSD-3 |

The PDF writer for raster/JPEG output, the raster decoders, HTTP server, gzip and logging use the standard library and in-house code only.

## 9. Security and privacy

- **Exposure model**: open to anyone on the same L2 network, and **only while the process runs**. The banner says so, and each job logs the client IP. `--interface` limits binding/advertising (for example, to the home Wi-Fi rather than a VPN or Docker bridge).
- **No content execution**: nothing in a document is executed. PDFs are only parsed for the viewability check and repair (F-H2), and JavaScript, actions and embedded files are never run. The PDF checker, raster decoders and JPEG handling are bounds-checked and fuzzed (N6), and repair runs under a time and memory limit.
- **Path safety**: the filename is built only from the sanitized job name (F-O2), so `..`, separators and leading dots can't get through. Writes go only into the output dir.
- **Resource limits**: 1 GiB per document, one job processed at a time, at most 16 concurrent HTTP connections (phones keep idle connections open), and a 30 s idle timeout.
- **No telemetry**, no outbound network connections.
- **Later**: optional `--password` (IPP Basic auth) and `ipps` with a self-signed certificate (§13).

## 10. Testing and acceptance

### Automated (CI on Linux and macOS runners)

1. Unit tests: filename sanitization, sniffing, the capability → attribute/TXT generation, the job state machine, and the PDF writer (output validated with `qpdf --check` in CI).
2. Golden tests: Get-Printer-Attributes responses compared against checked-in golden files.
3. Decoder fixtures: URF and PWG raster samples (generated once with CUPS tools, checked in) → PDF → rasterized with `pdftoppm` and pixel-compared with the source.
4. **Viewability gate (F-H8)**: every output in the fixture corpus must pass `qpdf --check` with no warnings and render every page with no errors or warnings in poppler (`pdftoppm`), MuPDF (`mutool draw`) and pdf.js (`pdfjs-dist` under Node). The corpus includes vector PDFs from iOS/macOS/Android (captured in M0), URF, PWG raster, baseline/progressive/CMYK/EXIF-rotated/12-bit JPEGs, and broken PDFs (truncated, bad xref, encrypted).
5. Fuzz targets: IPP request parsing, URF decoder, PWG decoder, the sniffer.
6. Conformance: `ipptool -tf <fixture> ipp://localhost:<port>/ipp/print ipp-everywhere.test` (from `cups-ipp-utils`) against a running `air-hole` with `--mdns none`. **v1 must pass all tests** except those listed as known exceptions in `docs/conformance.md`.

### Manual verification matrix (per release)

| Client | Path exercised | Pass criteria |
|---|---|---|
| iOS / iPadOS (current and previous major) | Safari page, Photos image, Wallet pass | Printer appears ≤ 5 s; the saved PDF opens in Preview and Acrobat Reader and shows exactly what was printed |
| macOS 14 / 15 / current | Print dialog from Preview, Safari, TextEdit | Same as above; no "printer is not responding" |
| Android 12+ (Default Print Service, and Mopria if installed) | Chrome page, Photos image | Printer appears; the saved PDF opens and shows what was printed |
| Host: macOS arm64 + amd64 | `dns-sd` backend | Banner correct; Ctrl+C withdraws within 1 s (printer disappears on the client) |
| Host: Linux with Avahi | `avahi` backend | Same |
| Host: Linux without Avahi | `builtin` backend | Same |

### Definition of done for v1

All F-* requirements implemented. CI green, including the viewability gate and the ipptool conformance run. Manual matrix passed, including a spot check of outputs in every viewer listed in F-H8. A GitHub Release with four binaries + `SHA256SUMS`, and a README covering quick start, flags, firewall notes and macOS quarantine.

## 11. Release and distribution

- **GitHub Releases only, published automatically.** After every merge to `main` that passes CI, the Release workflow picks the next version from the commit messages (Conventional Commits), tags the commit and runs `goreleaser`. It publishes ready-to-run binaries with stable names (`air-hole-{darwin,linux}-{amd64,arm64}`, so `releases/latest/download/…` links always point to the newest), `air-hole_<ver>_<os>_<arch>.tar.gz` archives and `SHA256SUMS`. A hand-pushed `v*` tag or a manual run also releases.
- Versioning: SemVer, injected via `-ldflags`. `air-hole --version` prints the version, commit and build date.
- **macOS Gatekeeper**: release binaries are unsigned in v1, so a browser-downloaded binary is quarantined. The README documents `xattr -d com.apple.quarantine ./air-hole` (not needed when downloaded with `curl`). Signing and notarization are a later candidate (§13).
- **macOS application firewall**: if it's on, the first run triggers an "accept incoming connections" prompt. The README explains this.
- `go install github.com/rarugitu/air-hole/cmd/air-hole@latest` works but is secondary.

## 12. Milestones

| Milestone | Scope | Exit criteria |
|---|---|---|
| **M0 Spike** (de-risk) | Get-Printer-Attributes + Create-Job/Send-Document + `dns-sd` registration on macOS; dump whatever arrives | iPhone and Mac list the printer. The formats each client sends are recorded and captured with `--dump` as test fixtures for M2. Library choices confirmed. |
| **M1 MVP** | PDF end to end with the viewability check (repair comes in M2), output naming, atomic writes, CLI/banner, Ctrl+C, `dns-sd` + `avahi` backends, `--dump`. Other formats are accepted on the wire but the job fails with `document-unprintable-error` until M2 | U1–U3 work for PDF-sending clients on macOS and Linux-with-Avahi hosts |
| **M2 Formats & viewability** | URF, PWG raster, JPEG printed as pages (`print-scaling`, EXIF); PDF repair/re-render; gzip; `builtin` mDNS backend | Android (U4) works; viewability gate, decoder fixtures and fuzzing in CI |
| **M3 Hardening & release** | ipptool conformance, golden tests, status page + icons, `--verbose`/`--dump`, goreleaser, README | Definition of done (§10) |

## 13. Future candidates (explicitly out of v1)

- Stop modes: `--once` (exit after the first job), `--idle-timeout DUR`, `--jobs N`.
- Post-save actions: `--open` (open/xdg-open), `--exec CMD {}`, desktop notifications.
- Access: `--password` (IPP Basic), `ipps` with a self-signed certificate, IP allowlist.
- Homebrew tap and macOS signing/notarization.
- Multi-document jobs merged into one PDF; `copies` support by page duplication.
- Verified support for Linux CUPS desktops and Windows 10/11 IPP clients.
- A QR code in the banner for manually adding the printer by `ipp://` URL on networks where mDNS is blocked.

## 14. Risks and assumptions

| ID | Risk / assumption | Impact | Mitigation |
|---|---|---|---|
| R1 | iOS silently ignores printers whose attributes don't match what it expects (strict AirPrint checks). | Printer not shown | Mirror `ippeveprinter`'s attribute set; ipptool conformance in CI; `--verbose` to see what the client asks for. |
| R2 | mDNS conflicts on Linux: Avahi is absent while `systemd-resolved` has `MulticastDNS=yes`, or another responder holds 5353. | Not discoverable | Backend auto-detection + `--mdns` override; clear error and hint at startup. |
| R3 | Host firewalls (macOS application firewall, firewalld, ufw) block 5353/UDP or the IPP port. | Not discoverable / not reachable | Startup hints (F-C5); README section. |
| R4 | Multiple interfaces (VPN, Docker bridges, Tailscale) get advertised, so clients connect to an unreachable address. | Flaky connections | Advertise only up, non-loopback, multicast-capable interfaces; skip known virtual bridges by default; `--interface` override. |
| R5 | Unsigned macOS binaries are blocked by Gatekeeper. | First-run friction | README instructions; notarization is a later candidate. |
| R6 | Raster jobs produce large PDFs (about 1–5 MB per page at 300 dpi). | Disk use | Advertise 300 dpi only; lossless Flate compression. Size follows from what the client chose to send. |
| R7 | A PDF that opens in one viewer fails or looks different in another (Preview, pdf.js and poppler differ in strictness), or an unusual JPEG variant doesn't display. | Output not viewable for some users | Viewability gate in CI across three renderers; edge-case fixtures; repair/re-encode fallbacks (F-H2, F-H4); manual viewer spot check per release. |

## 15. Glossary

- **AirPrint**: Apple's driverless printing: IPP over HTTP, discovered via DNS-SD/mDNS, with Apple-specific attributes and URF raster.
- **IPP Everywhere**: PWG's driverless printing standard (PWG 5100.14). Android's Default Print Service and Mopria build on it.
- **URF**: Apple raster format (`image/urf`, header `UNIRAST`).
- **PWG raster**: PWG's raster format (`image/pwg-raster`, header `RaS2`, PWG 5102.4).
- **DNS-SD / mDNS**: zero-configuration service discovery on the local link (RFC 6763 / RFC 6762).
