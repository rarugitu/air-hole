#!/bin/sh
# End-to-end smoke test: runs air-hole without mDNS and drives it with CUPS
# ipptool like a real client, including the IPP Everywhere conformance suite
# (PRD §10). Usage: scripts/smoke.sh path/to/air-hole
# The working folder is a fresh mktemp directory; it is left in place for
# inspection.
set -eu
BIN=$(cd "$(dirname "$1")" && pwd)/$(basename "$1")
ROOT=$(cd "$(dirname "$0")/.." && pwd)
WORK=$(mktemp -d)
PORT=${PORT:-18631}
URI=ipp://localhost:$PORT/ipp/print
PDF=$ROOT/testdata/pdf

# ipptool's own test files. ipptool 2.4 refuses to parse a test file when a
# document it names is missing (even for tests that would be skipped), so the
# suites run from a copy next to generated documents.
TESTS=${IPPTOOL_TESTS:-}
for d in /usr/share/cups/ipptool /usr/local/share/cups/ipptool /opt/homebrew/share/cups/ipptool; do
	if [ -z "$TESTS" ] && [ -f "$d/ipp-everywhere.test" ]; then TESTS=$d; fi
done
[ -n "$TESTS" ] || { echo "ipptool test files not found; set IPPTOOL_TESTS"; exit 1; }
SUITE=$WORK/ipptool
mkdir -p "$SUITE"
(cd "$ROOT" && go run ./scripts/ippfixtures -pdf "$PDF/valid.pdf" -o "$SUITE" \
	"$TESTS/ipp-1.1.test" "$TESTS/ipp-2.0.test" "$TESTS/ipp-everywhere.test")

# Known exceptions: ipptool tests expected to fail, one shell pattern per
# line. Keep in sync with docs/conformance.md.
KNOWN_FAILURES=''

"$BIN" --mdns none --port "$PORT" -o "$WORK/out" >"$WORK/log" 2>&1 &
PID=$!
trap 'kill $PID 2>/dev/null || true' EXIT
for _ in 1 2 3 4 5 6 7 8 9 10; do
	grep -q '^Ready' "$WORK/log" 2>/dev/null && break
	sleep 0.5
done
cat "$WORK/log"

fail=0
run() { # name, expect PASS|FAIL, ipptool args...
	name=$1
	expect=$2
	shift 2
	if ipptool -t "$@" >"$WORK/ipptool.out" 2>&1; then got=PASS; else got=FAIL; fi
	if [ "$got" = "$expect" ]; then
		echo "ok   $name"
	else
		echo "FAIL $name (ipptool: $got, expected $expect)"
		cat "$WORK/ipptool.out"
		fail=1
	fi
}

known() { # test name: is it a known exception?
	echo "$KNOWN_FAILURES" | while IFS= read -r pat; do
		# shellcheck disable=SC2254
		case "$1" in $pat) echo yes ;; esac
	done | grep -q yes
}

suite() { # name, test file: run an ipptool suite; fail on unknown failures
	out=$WORK/$2.out
	ipptool -I -t -f "$PDF/valid.pdf" "$URI" "$SUITE/$2" >"$out" 2>&1 || true
	if grep -q '^ipptool: ' "$out" || ! grep -q '\[PASS\]' "$out"; then
		echo "FAIL $1 (ipptool didn't run the whole suite)"
		cat "$out"
		fail=1
		return
	fi
	grep '\[FAIL\]$' "$out" | sed 's/^ *//; s/ *\[FAIL\]$//' >"$out.failed" || true
	bad=0
	nknown=0
	while IFS= read -r t; do
		if known "$t"; then
			nknown=$((nknown + 1))
		else
			echo "FAIL $1: $t"
			bad=1
		fi
	done <"$out.failed"
	if [ $bad = 1 ]; then
		cat "$out"
		fail=1
	else
		echo "ok   $1 ($(grep -c '\[PASS\]$' "$out") passed, $(grep -c '\[SKIP\]$' "$out") skipped, $nknown known exceptions)"
	fi
}

suite "ipp-1.1 suite" ipp-1.1.test
suite "ipp-2.0 suite" ipp-2.0.test
suite "ipp-everywhere suite" ipp-everywhere.test
run "print-job valid PDF" PASS -f "$PDF/valid.pdf" "$URI" print-job.test
run "create-job + send-document" PASS -f "$PDF/valid.pdf" "$URI" create-job.test
run "owner-password PDF saved" PASS -f "$PDF/owner-only.pdf" "$URI" print-job.test
run "user-password PDF fails" FAIL -f "$PDF/user-password.pdf" "$URI" print-job.test
run "garbage PDF fails" FAIL -f "$PDF/garbage.pdf" "$URI" print-job.test
run "truncated PDF fails" FAIL -f "$PDF/truncated.pdf" "$URI" print-job.test
run "broken PDF repaired" PASS -f "$PDF/broken-bad-xref.pdf" "$URI" print-job.test
run "broken page left out" PASS -f "$PDF/broken-bad-content.pdf" "$URI" print-job.test

echo "saved PDFs: $(ls "$WORK/out" | grep -c '\.pdf$' || true)"
# Viewability gate (F-H8): every saved file must open cleanly in qpdf,
# poppler, MuPDF and (when installed) pdf.js.
if "$ROOT/scripts/viewcheck.sh" "$WORK"/out/*.pdf >"$WORK/viewcheck.out" 2>&1; then
	echo "ok   viewability gate ($(grep -c '^ok' "$WORK/viewcheck.out") files)"
else
	grep -v '^ok' "$WORK/viewcheck.out"
	fail=1
fi
if ls -a "$WORK/out" | grep -q '\.part$'; then
	echo "FAIL partial files left"
	fail=1
fi

kill -INT $PID
wait $PID || true
tail -1 "$WORK/log"
exit $fail
