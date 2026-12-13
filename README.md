# air-hole

**Print from your phone straight into a PDF on your computer.**

air-hole is a small program you start from the terminal on a Mac or Linux machine. While it runs, it shows up as a printer on your local network: iPhones, iPads, Macs and Android phones see it in their normal print dialog, with no setup on the device. Everything "printed" to it is saved as a PDF in the folder you started it in. Press Ctrl+C and the printer disappears again.

Good for keeping a web page, a receipt, a boarding pass, an invoice or a photo as a clean PDF, without emailing it to yourself.

No installation, no background service, no administrator rights: it's a single file you run when you need it.

## Quick start

**1. Download** the binary for your computer:

| Computer | Download |
|---|---|
| Mac with Apple Silicon (M1 and later) | [air-hole-darwin-arm64](https://github.com/rarugitu/air-hole/releases/latest/download/air-hole-darwin-arm64) |
| Mac with Intel | [air-hole-darwin-amd64](https://github.com/rarugitu/air-hole/releases/latest/download/air-hole-darwin-amd64) |
| Linux, ARM64 | [air-hole-linux-arm64](https://github.com/rarugitu/air-hole/releases/latest/download/air-hole-linux-arm64) |
| Linux, x86-64 | [air-hole-linux-amd64](https://github.com/rarugitu/air-hole/releases/latest/download/air-hole-linux-amd64) |

For example, on an Apple Silicon Mac:

```sh
curl -LO https://github.com/rarugitu/air-hole/releases/latest/download/air-hole-darwin-arm64
chmod +x air-hole-darwin-arm64
```

**2. Start it** in the folder where the PDFs should go:

```sh
cd ~/Desktop
./air-hole-darwin-arm64
```

```
air-hole 0.1.0 · AirPrint → PDF
  printer  "air-hole @ mbp"               advertised via mDNSResponder (dns-sd)
  url      ipp://mbp.local:8631/ipp/print
  saving   /Users/me/Desktop
  paper    iso_a4_210x297mm
  accepts  PDF (kept as sent) · Apple raster · PWG raster · JPEG
Ready. Print from any iPhone, iPad, Mac or Android device on this network. Ctrl+C to stop.
```

**3. Print** from any device on the same Wi-Fi: open the share or print menu, choose **Print**, pick **air-hole @ &lt;your computer&gt;** and tap Print. A line appears for each job:

```
20:38:12  job 1  192.168.1.23  "Boarding pass"  PDF 2p  184 KB  → 2026-12-13_203812_Boarding-pass.pdf
```

Press **Ctrl+C** when you're done. The printer is removed from the network right away.

## What you get

- One PDF per print job, named `<date>_<time>_<document title>.pdf`, e.g. `2026-12-13_203812_Boarding-pass.pdf`. Existing files are never overwritten.
- Whatever the device sends ends up as a PDF that opens in any PDF viewer:
  - PDFs (what most apps send) are saved exactly as they were sent.
  - Photos (JPEG) are placed on a page of the chosen paper size, the right way up.
  - Apps that print as images (Apple and PWG raster) get one PDF page per printed page.
  - Damaged PDFs are repaired; if a page can't be recovered it's left out, and the terminal says so.
- If something can't be turned into a viewable PDF (for example a password-protected PDF), the job fails and the device shows a print error, so nothing broken lands in your folder.

## If the printer doesn't show up

- The device and the computer have to be on the **same network** (same Wi-Fi, no guest network, no VPN in between).
- **macOS:** if the firewall is on, click *Allow* when macOS asks whether air-hole may accept incoming connections. A binary downloaded with a browser (instead of `curl`) is blocked by Gatekeeper; clear that with `xattr -d com.apple.quarantine ./air-hole-darwin-arm64`. The binaries aren't signed by Apple.
- **Linux:** air-hole uses Avahi when it's running and its own built-in responder otherwise. If `ufw` or `firewalld` is active, air-hole prints the command that opens the ports it needs (UDP 5353 and its TCP port).
- Several network interfaces (VPN, Docker)? Pick the right one with `-i en0` (macOS) or `-i wlan0` (Linux).
- Still nothing? Run with `-v` to see every request from the devices. Add `--dump /tmp/air-hole-dump` to keep exactly what they send, which helps with bug reports.

## Options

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

Examples:

```sh
air-hole -o ~/Documents/receipts            # save somewhere else
air-hole -n "Office PDF" --paper letter     # different name and default paper
```

## Other ways to install

- **Archives and checksums:** every [release](https://github.com/rarugitu/air-hole/releases) also has `air-hole_<version>_<os>_<arch>.tar.gz` archives (binary, README, LICENSE) and a `SHA256SUMS` file: `shasum -a 256 -c SHA256SUMS --ignore-missing`.
- **With Go:** `go install github.com/rarugitu/air-hole/cmd/air-hole@latest`.
- **From source** (Go 1.26 or later): `make build` produces `bin/air-hole`, and `make dist` cross-compiles all four binaries into `dist/`.

## Development

The product requirements are in [prd/PRD.md](prd/PRD.md).

```sh
make test     # go vet + go test -race
make fuzz     # fuzz IPP requests, file naming, and the raster, JPEG and PDF repair code
make smoke    # end-to-end with CUPS ipptool plus the viewability gate
              # (apt install cups-ipp-utils qpdf poppler-utils mupdf-tools)
```

- **Conformance:** `make smoke` runs the CUPS `ipptool` IPP 1.1, 2.0 and IPP Everywhere suites; they pass with no exceptions ([docs/conformance.md](docs/conformance.md)).
- **Viewability gate:** every PDF saved during the smoke test must open cleanly in qpdf, poppler, MuPDF and pdf.js (`scripts/viewcheck.sh`).
- **Golden files:** `go test ./internal/ipp/ -update` rewrites the golden Get-Printer-Attributes responses after an intended change.

### Releasing

Releases are automatic. After a PR is merged and CI passes on `main`, the Release workflow tags the commit and publishes the binaries with [goreleaser](https://goreleaser.com) (`.goreleaser.yaml`).

The version comes from the commit messages since the last release ([Conventional Commits](https://www.conventionalcommits.org)):
- `feat:` bumps the minor version.
- A breaking change (`feat!:` or `BREAKING CHANGE`) bumps the major version, or the minor one before 1.0.
- Anything else bumps the patch version.

The first release is `v0.1.0`, and `scripts/next-version.sh` prints the next one. You can also release by pushing a `v*` tag by hand, or with Actions → Release → Run workflow.

## License

MIT, see [LICENSE](LICENSE).
