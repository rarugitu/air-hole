#!/bin/sh
# Viewability gate (PRD F-H8, §10): every PDF given must pass qpdf --check
# without warnings and render every page without errors or warnings in
# poppler (pdftoppm), MuPDF (mutool draw) and, when available, pdf.js.
# Usage: scripts/viewcheck.sh file.pdf...
# pdf.js runs when node can load pdfjs-dist (PDFJS_DIR or ./node_modules).
set -u
HERE=$(cd "$(dirname "$0")" && pwd)
OUT=$(mktemp -d)
fail=0
have() { command -v "$1" >/dev/null 2>&1; }

for f in "$@"; do
	name=$(basename "$f")
	bad=0
	if have qpdf; then
		# Apple's Quartz writer (iOS/macOS) lists unused objects with offset
		# 0. qpdf warns about it; every viewer ignores it, so it's allowed.
		qpdf --check "$f" >"$OUT/qpdf" 2>&1
		rc=$?
		if [ $rc -eq 2 ] || grep -i warning "$OUT/qpdf" | grep -qv -e 'object has offset 0' -e 'operation succeeded with warnings'; then
			echo "FAIL qpdf     $name"; sed 's/^/     /' "$OUT/qpdf"; bad=1
		fi
	fi
	if have pdftoppm; then
		if ! pdftoppm -r 20 -png "$f" "$OUT/p" 2>"$OUT/poppler" || [ -s "$OUT/poppler" ]; then
			echo "FAIL poppler  $name"; sed 's/^/     /' "$OUT/poppler"; bad=1
		fi
	fi
	if have mutool; then
		# Some distro builds lack ICC support and say so for every file.
		mutool draw -q -r 20 -o "$OUT/m%d.png" "$f" 2>"$OUT/mupdf.raw"
		rc=$?
		grep -v 'ICC support is not available' "$OUT/mupdf.raw" >"$OUT/mupdf"
		if [ $rc -ne 0 ] || [ -s "$OUT/mupdf" ]; then
			echo "FAIL mupdf    $name"; sed 's/^/     /' "$OUT/mupdf"; bad=1
		fi
	fi
	if have node && node "$HERE/pdfjs-check.mjs" --probe >/dev/null 2>&1; then
		if ! node "$HERE/pdfjs-check.mjs" "$f" >"$OUT/pdfjs" 2>&1; then
			echo "FAIL pdf.js   $name"; sed 's/^/     /' "$OUT/pdfjs"; bad=1
		fi
	fi
	if [ $bad -eq 0 ]; then echo "ok   $name"; else fail=1; fi
done
exit $fail
