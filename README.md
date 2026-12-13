# air-hole

An AirPrint printer you start from the terminal. While it runs, iPhones, iPads, Macs and Android devices on your network see it in their print dialog, and every job they send is saved as a PDF in the current folder. Ctrl+C takes it off the network.

```
$ cd ~/Desktop/receipts && air-hole
air-hole 0.1.0 · AirPrint → PDF
  printer  "air-hole @ mbp"               advertised via mDNSResponder (dns-sd)
  url      ipp://mbp.local:8631/ipp/print
  saving   /Users/me/Desktop/receipts
  paper    iso_a4_210x297mm
  accepts  PDF (kept as sent) · Apple raster · PWG raster · JPEG
Ready. Print from any iPhone, iPad, Mac or Android device on this network. Ctrl+C to stop.

20:38:12  job 1  192.168.1.23  "Boarding pass"  PDF 2p  184 KB  → 2026-12-13_203812_Boarding-pass.pdf
^C
Withdrawn from network. 1 job saved.
```

No daemon, no install step, no root. The product requirements are in [prd/PRD.md](prd/PRD.md).

## Status

Milestones M0–M3 of the PRD are implemented:

- AirPrint / IPP Everywhere discovery: `dns-sd` on macOS, Avahi on Linux, or a built-in mDNS responder when Avahi isn't running.
- Every job becomes a PDF that standard viewers open:
  - PDFs are kept byte-for-byte; damaged ones are repaired (unreadable pages are left out and the console says so). Password-protected PDFs and data that can't be made viewable fail the job, so the sending device shows an error.
  - JPEGs are printed as a page on the job's paper size (`print-scaling` fit/fill/none, EXIF orientation applied).
  - Apple raster (URF) and PWG raster pages become PDF pages at their printed size.
  - `page-ranges` is honored for PDF documents.
- The CUPS `ipptool` IPP 1.1, 2.0 and IPP Everywhere suites pass with no exceptions ([docs/conformance.md](docs/conformance.md)), and every saved file passes a viewability gate in qpdf, poppler, MuPDF and pdf.js (`scripts/viewcheck.sh`).
- Not yet verified on real iPhone/iPad, Mac and Android clients.

## Download

Prebuilt binaries for macOS and Linux (Intel and ARM) are on the [GitHub Releases](https://github.com/rarugitu/air-hole/releases) page, as `air-hole_<version>_<os>_<arch>.tar.gz` plus a `SHA256SUMS` file:

```sh
curl -LO https://github.com/rarugitu/air-hole/releases/download/v0.1.0/air-hole_0.1.0_darwin_arm64.tar.gz
curl -LO https://github.com/rarugitu/air-hole/releases/download/v0.1.0/SHA256SUMS
grep darwin_arm64 SHA256SUMS | shasum -a 256 -c
tar xzf air-hole_0.1.0_darwin_arm64.tar.gz
./air-hole
```

The macOS binaries aren't signed or notarized. A binary downloaded with a browser is quarantined by Gatekeeper and won't start; clear that with `xattr -d com.apple.quarantine ./air-hole`. Downloads made with `curl` aren't quarantined.

With Go installed, `go install github.com/rarugitu/air-hole/cmd/air-hole@latest` also works.

## Run

Build it (Go 1.26 or later):

```sh
make build          # bin/air-hole for this machine
make dist           # dist/air-hole-{darwin,linux}-{arm64,amd64}
```

Then run it in the folder where the PDFs should go:

```sh
./bin/air-hole                    # saves into the current directory
./bin/air-hole -o ~/Documents/scans
```

On macOS, a binary downloaded with a browser is quarantined by Gatekeeper. Clear that with `xattr -d com.apple.quarantine ./air-hole`. If the macOS firewall is on, allow incoming connections the first time it asks.

On Linux, `avahi-daemon` must be running. If `ufw` or `firewalld` is active, air-hole prints the commands that open UDP 5353 (mDNS) and its TCP port.

## Flags

```
  -o, --output string           where PDFs are written (default ".")
  -n, --name string             printer name shown to clients (default "air-hole @ <hostname>")
  -p, --port int                IPP/HTTP port (falls back to a free port if busy and not set) (default 8631)
      --paper string            default paper size: a4 or letter (default: from locale)
  -i, --interface stringArray   bind and advertise only on this interface (repeatable)
      --mdns string             mDNS backend: auto, dns-sd, avahi, builtin or none (testing: no advertising) (default "auto")
  -v, --verbose                 log every IPP operation
      --dump DIR                also save raw IPP requests and documents to DIR (troubleshooting)
      --version                 print the version and exit
  -h, --help                    show this help
```

Files are named `<YYYY-MM-DD_HHMMSS>_<job name>.pdf`. They're written to a hidden `.part` file first and renamed when complete, so a half-received job never shows up as a PDF.

## Develop

```sh
make test     # go vet + go test -race
make fuzz     # fuzz the IPP request handling and file naming
make smoke    # end-to-end with CUPS ipptool (apt install cups-ipp-utils qpdf)
```

`make smoke` includes the IPP Everywhere conformance suite (`ipp-everywhere.test`). The results and the known exceptions are in [docs/conformance.md](docs/conformance.md). `go test ./internal/ipp/ -update` rewrites the golden Get-Printer-Attributes responses after an intended change.

### Releasing

Push a `v*` tag (for example `git tag v0.1.0 && git push origin v0.1.0`). The release workflow runs [goreleaser](https://goreleaser.com) with `.goreleaser.yaml`, which builds the four archives and `SHA256SUMS` and publishes them as a GitHub Release. Check the configuration locally with `go run github.com/goreleaser/goreleaser/v2@latest check`.

## License

MIT, see [LICENSE](LICENSE).
