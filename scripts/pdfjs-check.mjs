// Loads a PDF with pdf.js (the engine in Firefox) and walks every page's
// operator list, failing on any error or warning. Used by viewcheck.sh.
// Usage: node pdfjs-check.mjs file.pdf | --probe
import { readFileSync } from "node:fs";
import { createRequire } from "node:module";
import { pathToFileURL } from "node:url";
import path from "node:path";

const require = createRequire(import.meta.url);
let entry;
try {
  const base = process.env.PDFJS_DIR
    ? path.join(process.env.PDFJS_DIR, "legacy/build/pdf.mjs")
    : require.resolve("pdfjs-dist/legacy/build/pdf.mjs", { paths: [process.cwd()] });
  entry = pathToFileURL(base).href;
} catch {
  console.error("pdfjs-dist not found");
  process.exit(2);
}
const pdfjs = await import(entry);
if (process.argv[2] === "--probe") process.exit(0);

const problems = [];
const origLog = console.log;
console.log = (...a) => {
  const s = a.join(" ");
  if (/warn|error/i.test(s)) problems.push(s);
};
try {
  const data = new Uint8Array(readFileSync(process.argv[2]));
  const doc = await pdfjs.getDocument({ data, verbosity: 1, isEvalSupported: false }).promise;
  for (let i = 1; i <= doc.numPages; i++) {
    const page = await doc.getPage(i);
    await page.getOperatorList();
  }
  console.log = origLog;
  if (problems.length) {
    console.error(problems.join("\n"));
    process.exit(1);
  }
  console.log(`${doc.numPages} pages`);
} catch (e) {
  console.log = origLog;
  console.error(String(e));
  process.exit(1);
}
