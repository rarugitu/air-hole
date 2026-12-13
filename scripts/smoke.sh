#!/bin/sh
# End-to-end smoke test: runs air-hole without mDNS and drives it with CUPS
# ipptool like a real client. Usage: scripts/smoke.sh path/to/air-hole
# The working folder is a fresh mktemp directory; it is left in place for
# inspection.
set -eu
BIN=$(cd "$(dirname "$1")" && pwd)/$(basename "$1")
ROOT=$(cd "$(dirname "$0")/.." && pwd)
WORK=$(mktemp -d)
PORT=${PORT:-18631}
URI=ipp://localhost:$PORT/ipp/print
PDF=$ROOT/testdata/pdf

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
run "ipp-1.1 suite" PASS -f "$PDF/valid.pdf" "$URI" ipp-1.1.test
run "ipp-2.0 suite" PASS -f "$PDF/valid.pdf" "$URI" ipp-2.0.test
run "print-job valid PDF" PASS -f "$PDF/valid.pdf" "$URI" print-job.test
run "create-job + send-document" PASS -f "$PDF/valid.pdf" "$URI" create-job.test
run "owner-password PDF saved" PASS -f "$PDF/owner-only.pdf" "$URI" print-job.test
run "user-password PDF fails" FAIL -f "$PDF/user-password.pdf" "$URI" print-job.test
run "garbage PDF fails" FAIL -f "$PDF/garbage.pdf" "$URI" print-job.test
run "truncated PDF fails" FAIL -f "$PDF/truncated.pdf" "$URI" print-job.test

echo "saved PDFs: $(ls "$WORK/out" | grep -c '\.pdf$' || true)"
for f in "$WORK"/out/*.pdf; do
	if command -v qpdf >/dev/null; then
		qpdf --check "$f" >/dev/null || { echo "FAIL qpdf --check $f"; fail=1; }
	fi
done
if ls -a "$WORK/out" | grep -q '\.part$'; then
	echo "FAIL partial files left"
	fail=1
fi

kill -INT $PID
wait $PID || true
tail -1 "$WORK/log"
exit $fail
