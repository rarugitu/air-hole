# air-hole

An AirPrint printer you start from the terminal. While it runs, iPhones, iPads, Macs and Android devices on your network see it in their print dialog, and every job they send is saved as a PDF in the current folder. Ctrl+C takes it off the network.

```
$ cd ~/Desktop/receipts && air-hole
air-hole 0.1.0 · AirPrint → PDF
  printer  "air-hole @ mbp"               advertised via mDNSResponder (dns-sd)
  url      ipp://mbp.local:8631/ipp/print
  saving   /Users/me/Desktop/receipts
  paper    iso_a4_210x297mm
  accepts  PDF (Apple raster, PWG raster and JPEG are coming in a later version)
Ready. Print from any iPhone, iPad, Mac or Android device on this network. Ctrl+C to stop.

20:38:12  job 1  192.168.1.23  "Boarding pass"  PDF 2p  184 KB  → 2026-12-13_203812_Boarding-pass.pdf
^C
Withdrawn from network. 1 job saved.
```

No daemon, no install step, no root. The product requirements are in [prd/PRD.md](prd/PRD.md).

## Status

Milestones M0 and M1 of the PRD are done:

- AirPrint / IPP Everywhere discovery through the system mDNS service (`dns-sd` on macOS, Avahi on Linux).
- PDF jobs are saved byte-for-byte after a check that standard PDF viewers can open them. Password-protected, corrupt and truncated PDFs fail the job, so the sending device shows an error.
- Jobs in other formats (Apple raster, PWG raster, JPEG) are accepted but fail with "can't be saved yet" until milestone M2 adds conversion.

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
      --mdns string             mDNS backend: auto, dns-sd, avahi or none (testing: no advertising) (default "auto")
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

## License

MIT, see [LICENSE](LICENSE).
