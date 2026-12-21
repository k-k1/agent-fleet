// Rendering harness for the PDF pane (docs/log/82).
//
// What it protects:
//   1. That a picture is really drawn. A canvas can have the right size and be entirely blank
//      without anything looking broken in the DOM, so read the pixels and require a minimum
//      share of non-white ones.
//   2. That zooming does not break the reading position. Changing the scale changes every page
//      height, so keeping scrollTop as it was jumps to a different page (the anchor computation
//      in pdfPages.ts).
//   3. That canvases of off-screen pages are released. Otherwise scrolling a long document to
//      the end leaves one bitmap per page piled up in the tab.
//   4. That a corrupt or empty PDF does not silently become a blank surface.
//   5. That the text is selectable and copyable: the transparent text layer sits over the glyphs
//      it stands for (a layer that exists but is offset selects the wrong words), a real mouse
//      drag selects the heading, and a copy puts that text on the clipboard.
//   6. That the browser's find reaches every page and its highlight does not hide the match, and
//      that the pane's own find bar (Ctrl+F in the pane) finds, steps through and shows matches.
//   7. That the bundled assets are fetched and served, and that Helvetica text in a PDF without an
//      embedded face is drawn from the vendored Liberation Sans (vendor/liberation-sans, #6704):
//      all four styles, each with the same text extent as with the GPL files pdf.js ships.
//
// Needs neither a real backend nor the CP: PdfView and React are bundled into one file with
// esbuild, served by a plain http server and driven over CDP. The sample PDFs are produced on
// the spot with chromium's --print-to-pdf, so no binary is committed to the repository.
//
//   npm --prefix console run pdf:check
//   node console/scripts/pdf/check.mjs --screenshot /tmp/pdf.png   (also writes /tmp/pdf-find.png)
import { spawn } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { sandboxArgs } from "../lib/chromium-launch.mjs";
import { checker, resolveChromium, serveDir, sleep, startBrowser, until } from "../lib/headless.mjs";
import { isPdfjsLiberationFile, LIBERATION_SANS_FILES } from "../pdfjsLicenseParts.js";

const REPO = path.resolve(fileURLToPath(new URL("../../..", import.meta.url)));
const CONSOLE = path.join(REPO, "console");
const PDFJS = path.join(CONSOLE, "node_modules/pdfjs-dist");
const CHROMIUM = resolveChromium();
const PDFJS_VERSION = JSON.parse(fs.readFileSync(path.join(PDFJS, "package.json"), "utf8")).version;
const ASSET_PREFIX = `/assets/pdfjs/${PDFJS_VERSION}/`;
const shotArg = process.argv.indexOf("--screenshot");
const SHOT = shotArg > 0 ? process.argv[shotArg + 1] : "";

const { check, report } = checker();

// How a "drawn pixel" is counted. Checks 2 and 7 must use the same expression: fix one only and
// the other lies in exactly the same way.
//
// Alpha has to be part of it. Without it an undrawn canvas (transparent = rgba(0,0,0,0)) counts
// as all ink, because `d[i] < 200` also matches 0, so ink returns 100% in the gap between
// PdfView giving the canvas a width and pdf.js painting it. `until()` returns on the first value
// past the threshold, so the run moves on without waiting for either paint or network and reads
// `requests` before any asset is fetched — a false red (measured: about 1 run in 29, with 0
// requests and ink=100.00% where a healthy run reads 4.39%). Extending the `until` deadline does
// not fix it; returning early is the problem. So count only opaque (alpha >= 250) non-white
// pixels. Check 0 below exercises this expression on a synthetic canvas, so a broken expression
// turns the expression red instead of the whole family.
const INK_FN = `((el) => {
  if (!el || !el.width || !el.height) return -1;
  const d = el.getContext('2d').getImageData(0, 0, el.width, Math.min(el.height, 400)).data;
  let n = 0;
  for (let i = 0; i < d.length; i += 4) {
    if (d[i + 3] < 250) continue;                                  // undrawn or translucent: skip
    if (d[i] < 200 || d[i + 1] < 200 || d[i + 2] < 200) n++;       // not white: ink
  }
  return n / (d.length / 4);
})`;
const inkOf = (sel) => `${INK_FN}(document.querySelector(${JSON.stringify(sel)}))`;

// How long to poll. `until` exits as soon as the condition holds, so larger values cost nothing
// on a fast machine. Locally pdf:check completes in ~5 s (3 runs, all 15 checks OK).
//
// PDF_LOAD_TRIES (30 s): page-layout waits where .pdfview.pdf-failed is an early-exit terminal.
// Failures — a PDF that never loads — exit the same instant the banner appears, so raising this
// limit does not delay failure detection. Only the happy-path upper bound grows.
const PDF_LOAD_TRIES = 300;
// PDF_BEHAVIOR_TRIES (15 s): behavior waits (ink, scroll, zoom, canvas release) that run after
// the PDF is confirmed loaded and have no failure terminal. Locally these settle in < 200 ms;
// 15 s = ~75× headroom. If any of these exceeds 15 s the PDF rendered but the feature is broken.
const PDF_BEHAVIOR_TRIES = 150;

// Returns the page count, or -1 when .pdfview.pdf-failed has appeared. Used for the "N pages
// laid out" waits so a PDF that fails to load exits immediately instead of spinning to the limit.
const PAGES_OR_FAILED = `(() => { if (document.querySelector('.pdfview.pdf-failed')) return -1;
  return document.querySelectorAll('.pdfview-page').length; })()`;
// Returns inkOf(sel), or -2 when .pdfview.pdf-failed has appeared. Used for the ink wait on
// assets.pdf: if the page-count wait already detected failure this exits immediately rather than
// spinning for 30 s. (-1 is "canvas not found/unsized" from inkOf; -2 is the failure sentinel.)
// Ink on the page's canvas under the first text-layer span matching `re`, as a share of the
// span's area. -1 while the span or the canvas is not there yet. `dy` shifts the probed rect
// by that many span heights (negative is up): the negative control, a same-sized rect over blank paper.
const inkUnderSpan = (page, re, dy = 0) => `(() => {
  const pg = document.querySelectorAll('.pdfview-page')[${page}];
  const c = pg && pg.querySelector('.pdfview-canvas');
  const sp = pg && [...pg.querySelectorAll('.textLayer span:not(.markedContent)')].find((e) => ${re}.test(e.textContent));
  if (!c || !c.width || !sp) return -1;
  const cr = c.getBoundingClientRect(), r = sp.getBoundingClientRect();
  const k = c.width / cr.width;
  const x = Math.round((r.left - cr.left) * k), y = Math.round((r.top - cr.top + ${dy} * r.height) * k);
  const w = Math.max(1, Math.round(r.width * k)), h = Math.max(1, Math.round(r.height * k));
  if (x < 0 || y < 0 || x + w > c.width || y + h > c.height) return -1;
  const d = c.getContext('2d').getImageData(x, y, w, h).data;
  let n = 0;
  for (let i = 0; i < d.length; i += 4) if (d[i + 3] >= 250 && (d[i] < 200 || d[i + 1] < 200 || d[i + 2] < 200)) n++;
  return n / (d.length / 4);
})()`;
// Heading span height as a share of its page height. Every page's heading has the same style, so
// this stays put across a zoom only if the span sizes follow the scale (--total-scale-factor).
const headRatio = (page) => `(() => {
  const pg = document.querySelectorAll('.pdfview-page')[${page}];
  const sp = pg && [...pg.querySelectorAll('.textLayer span:not(.markedContent)')].find((e) => /^\\d+$/.test(e.textContent));
  return sp ? sp.getBoundingClientRect().height / pg.getBoundingClientRect().height : -1; })()`;
const inkOrFailed = (sel) =>
  `(() => { if (document.querySelector('.pdfview.pdf-failed')) return -2; return ${inkOf(sel)}; })()`;

// ---- Working directory ------------------------------------------------------
const www = fs.mkdtempSync(path.join(os.tmpdir(), "af-pdfcheck-"));
process.on("exit", () => fs.rmSync(www, { recursive: true, force: true }));

// ---- Sample PDF (6 pages, Japanese, with a table) ----------------------------
async function makeSamplePdf() {
  const src = path.join(www, "src.html");
  const pages = [];
  for (let i = 1; i <= 6; i++) {
    pages.push(
      `<section style="${i > 1 ? "page-break-before:always;" : ""}">` +
        `<h1>ページ ${i}：日本語の見出し</h1><p>本文テキスト ${i}。${"あ".repeat(40)}</p>` +
        `<table><tr><th>項目</th><th>数量</th></tr><tr><td>りんご</td><td>${i * 3}</td></tr></table></section>`,
    );
  }
  fs.writeFileSync(
    src,
    `<!doctype html><meta charset="utf-8"><style>body{font-family:sans-serif;margin:24px}` +
      `table{border-collapse:collapse}td,th{border:1px solid #333;padding:4px 10px}</style>${pages.join("")}`,
  );
  const out = path.join(www, "sample.pdf");
  // --no-pdf-header-footer: by default every page gets a header with the print time and a footer
  // with the file URL (a random tmpdir), so the find checks' queries also matched those whenever
  // the clock or the path happened to contain them (measured: started at 12:18, "18" found 1/7).
  await run(CHROMIUM, ["--headless", "--disable-gpu", ...sandboxArgs(), "--no-pdf-header-footer", `--print-to-pdf=${out}`, "file://" + src]);
  // Corrupt PDF: a real signature with no body. pdf.js answers with InvalidPDFException.
  fs.writeFileSync(path.join(www, "broken.pdf"), Buffer.from("%PDF-1.7\n" + "0".repeat(512)));
  return out;
}

// ---- Sample 2: a PDF that *needs* the bundled assets (no embedded fonts) -----
//
// sample.pdf above is baked by chromium, which embeds every font, so pdf.js never fetches a cMap
// or a standard-14 font: deleting bundle()'s whole asset copy still left all 11 checks OK
// (measured; the server-side log showed 0 requests for `/assets/pdfjs/<version>/`). What the
// bundled assets protect is what pdfjs.ts:11 states — that a Japanese PDF *without* embedded
// fonts renders neither as mojibake nor as blank — so a sample of that shape is assembled here
// by hand (keeping no binary in the repository, same as sample.pdf):
//   - `/UniJIS-UCS2-H` (predefined CMap, CIDFontType0 not embedded) -> cmaps/*.bcmap
//   - `/Symbol` (standard 14, not embedded) -> standard_fonts/*.pfb
// `/Helvetica` alone does not pull standard_fonts (measured: only the 2 cmaps requests). pdf.js
// substitutes system fonts for the base-14 faces it can, so standard_fonts is requested only
// once a face with no substitute, `/Symbol`, is present (3 requests). Without it the "sample
// that fetches the assets" only exercises one of the two halves.
// The body is ASCII only (CJK is written as hex codes), so character count equals byte count and
// the offsets line up.
function makeAssetPdf() {
  const content =
    "BT /F1 24 Tf 24 150 Td (Standard 14 Helvetica, not embedded) Tj ET\n" +
    "BT /F2 24 Tf 24 100 Td <65E5672C8A9E306E898B51FA3057> Tj ET\n" + // hex for a Japanese heading
    "BT /F3 24 Tf 24 60 Td (abgdez) Tj ET\n";
  const objs = [
    "<</Type/Catalog/Pages 2 0 R>>",
    "<</Type/Pages/Kids[3 0 R]/Count 1>>",
    "<</Type/Page/Parent 2 0 R/MediaBox[0 0 460 200]/Resources<</Font<</F1 5 0 R/F2 6 0 R/F3 9 0 R>>>>/Contents 4 0 R>>",
    `<</Length ${content.length}>>\nstream\n${content}endstream`,
    "<</Type/Font/Subtype/Type1/BaseFont/Helvetica/Encoding/WinAnsiEncoding>>",
    "<</Type/Font/Subtype/Type0/BaseFont/KozMinPr6N-Regular/Encoding/UniJIS-UCS2-H/DescendantFonts[7 0 R]>>",
    "<</Type/Font/Subtype/CIDFontType0/BaseFont/KozMinPr6N-Regular/CIDSystemInfo<</Registry(Adobe)/Ordering(Japan1)/Supplement 6>>/FontDescriptor 8 0 R/DW 1000>>",
    "<</Type/FontDescriptor/FontName/KozMinPr6N-Regular/Flags 6/FontBBox[-437 -340 1147 1317]/ItalicAngle 0/Ascent 1317/Descent -349/CapHeight 742/StemV 80>>",
    "<</Type/Font/Subtype/Type1/BaseFont/Symbol>>",
  ];
  let pdf = "%PDF-1.7\n";
  const offsets = [];
  for (const [i, body] of objs.entries()) {
    offsets.push(pdf.length);
    pdf += `${i + 1} 0 obj\n${body}\nendobj\n`;
  }
  const startxref = pdf.length;
  pdf += `xref\n0 ${objs.length + 1}\n0000000000 65535 f \n`;
  for (const o of offsets) pdf += `${String(o).padStart(10, "0")} 00000 n \n`;
  pdf += `trailer\n<</Size ${objs.length + 1}/Root 1 0 R>>\nstartxref\n${startxref}\n%%EOF\n`;
  fs.writeFileSync(path.join(www, "assets.pdf"), Buffer.from(pdf, "latin1"));
}

// ---- Sample 3: Helvetica in four styles, no embedded face ---------------------
//
// Check 7's second half. With pdf.js's default `useSystemFonts` the browser's own Arial or Helvetica
// stands in and standard_fonts/ is never fetched (see the note above), so this page's pdf.js runs
// with `useSystemFonts: false` and must draw every line from the bundled LiberationSans-*.ttf.
// Four bands of 50pt, one style each, ASCII only.
const FACE_LINES = ["Helvetica", "Helvetica-Bold", "Helvetica-Oblique", "Helvetica-BoldOblique"];
function makeFacesPdf() {
  const content = FACE_LINES.map((_, i) => `BT /F${i + 1} 24 Tf 10 ${160 - i * 50} Td (Hamburgefonstiv 0123 mm) Tj ET\n`).join("");
  const objs = [
    "<</Type/Catalog/Pages 2 0 R>>",
    "<</Type/Pages/Kids[3 0 R]/Count 1>>",
    `<</Type/Page/Parent 2 0 R/MediaBox[0 0 300 200]/Resources<</Font<<${FACE_LINES.map((_, i) => `/F${i + 1} ${5 + i} 0 R`).join("")}>>>>/Contents 4 0 R>>`,
    `<</Length ${content.length}>>\nstream\n${content}endstream`,
    ...FACE_LINES.map((f) => `<</Type/Font/Subtype/Type1/BaseFont/${f}/Encoding/WinAnsiEncoding>>`),
  ];
  let pdf = "%PDF-1.7\n";
  const offsets = [];
  for (const [i, body] of objs.entries()) {
    offsets.push(pdf.length);
    pdf += `${i + 1} 0 obj\n${body}\nendobj\n`;
  }
  const startxref = pdf.length;
  pdf += `xref\n0 ${objs.length + 1}\n0000000000 65535 f \n`;
  for (const o of offsets) pdf += `${String(o).padStart(10, "0")} 00000 n \n`;
  pdf += `trailer\n<</Size ${objs.length + 1}/Root 1 0 R>>\nstartxref\n${startxref}\n%%EOF\n`;
  fs.writeFileSync(path.join(www, "faces.pdf"), Buffer.from(pdf, "latin1"));
}

function run(cmd, args) {
  return new Promise((res, rej) => {
    const p = spawn(cmd, args, { stdio: ["ignore", "ignore", "ignore"] });
    p.on("exit", (c) => (c === 0 ? res() : rej(new Error(`${cmd} exited ${c}`))));
    p.on("error", rej);
  });
}

// ---- Bundle (using the production PdfView as it is) -------------------------
async function bundle() {
  const entry = path.join(www, "entry.jsx");
  fs.writeFileSync(
    entry,
    `import { createRoot } from "react-dom/client";
     import { useState } from "react";
     import { PdfView } from ${JSON.stringify(path.join(CONSOLE, "src/features/viewer/PdfView.tsx"))};
     const params = new URLSearchParams(location.search);
     const src = params.get("src") || "/sample.pdf";
     window.__meta = null;
     // window.__setSrc swaps the document in place, as opening another PDF in the same pane does.
     function App() {
       const [cur, setCur] = useState(src);
       window.__setSrc = setCur;
       return <PdfView src={cur} onMeta={(m) => { window.__meta = m; }} />;
     }
     createRoot(document.getElementById("root")).render(<App />);`,
  );
  // `?url` is a suffix esbuild does not know. A small plugin resolves it by copying the worker
  // into www and returning its URL, which is what vite's `?url` means.
  const urlSuffix = {
    name: "url-suffix",
    setup(build) {
      build.onResolve({ filter: /\?url$/ }, (args) => ({ path: args.path, namespace: "af-url" }));
      build.onLoad({ filter: /.*/, namespace: "af-url" }, (args) => {
        const file = args.path.replace(/\?url$/, "");
        const from = file.startsWith(".") ? path.resolve(path.dirname(args.importer || CONSOLE), file) : path.join(CONSOLE, "node_modules", file);
        const name = path.basename(from);
        fs.copyFileSync(from, path.join(www, name));
        return { contents: `export default ${JSON.stringify("/" + name)};`, loader: "js" };
      });
    },
  };
  const esbuild = await import("esbuild");
  const version = PDFJS_VERSION;
  // The same copy afPdfjsAssets (vite.config.js) makes: pdf.js's GPL Liberation files are left out and
  // the vendored OFL ones put in their place. The GPL files go to /gpl-fonts/ for check 7 to compare with.
  for (const dir of ["cmaps", "standard_fonts"]) {
    fs.cpSync(path.join(PDFJS, dir), path.join(www, "assets/pdfjs", version, dir), {
      recursive: true,
      filter: (file) => !isPdfjsLiberationFile(path.basename(file)),
    });
  }
  fs.mkdirSync(path.join(www, "gpl-fonts"), { recursive: true });
  for (const name of LIBERATION_SANS_FILES) {
    fs.copyFileSync(path.join(CONSOLE, "vendor/liberation-sans", name), path.join(www, "assets/pdfjs", version, "standard_fonts", name));
    fs.copyFileSync(path.join(PDFJS, "standard_fonts", name), path.join(www, "gpl-fonts", name));
  }
  // A page of its own for check 7: pdf.js called directly, because PdfView keeps the default
  // `useSystemFonts` and so never asks for the Liberation files here.
  const facesEntry = path.join(www, "faces.jsx");
  fs.writeFileSync(
    facesEntry,
    `import * as pdfjs from "pdfjs-dist";
     import workerUrl from "pdfjs-dist/build/pdf.worker.min.mjs?url";
     pdfjs.GlobalWorkerOptions.workerSrc = workerUrl;
     // Draws page 1 of faces.pdf with the standard fonts at fontsUrl and returns, per 50pt band, the
     // share of opaque non-white pixels and the horizontal extent of that ink in device pixels.
     window.__faces = async (fontsUrl) => {
       const doc = await pdfjs.getDocument({ url: "/faces.pdf", standardFontDataUrl: fontsUrl, useSystemFonts: false }).promise;
       const page = await doc.getPage(1);
       const vp = page.getViewport({ scale: 2 });
       const c = document.createElement("canvas");
       c.width = vp.width; c.height = vp.height;
       const g = c.getContext("2d");
       g.fillStyle = "#fff"; g.fillRect(0, 0, c.width, c.height);
       await page.render({ canvasContext: g, viewport: vp }).promise;
       const band = c.height / 4, out = [];
       for (let i = 0; i < 4; i++) {
         const d = g.getImageData(0, Math.floor(i * band), c.width, Math.floor(band)).data;
         let n = 0, x0 = c.width, x1 = -1;
         for (let p = 0; p < d.length; p += 4) {
           if (d[p + 3] < 250 || (d[p] >= 200 && d[p + 1] >= 200 && d[p + 2] >= 200)) continue;
           n++;
           const x = (p / 4) % c.width;
           if (x < x0) x0 = x;
           if (x > x1) x1 = x;
         }
         out.push({ ink: n / (d.length / 4), x0, x1 });
       }
       return out;
     };
     window.__facesReady = true;`,
  );
  await esbuild.build({
    entryPoints: [facesEntry],
    bundle: true,
    format: "esm",
    outfile: path.join(www, "faces.js"),
    jsx: "automatic",
    absWorkingDir: CONSOLE,
    nodePaths: [path.join(CONSOLE, "node_modules")],
    define: { "process.env.NODE_ENV": '"production"' },
    plugins: [urlSuffix],
    logLevel: "error",
  });
  fs.writeFileSync(path.join(www, "faces.html"), `<!doctype html><meta charset="utf-8"><title>faces</title><script type="module" src="/faces.js"></script>`);
  await esbuild.build({
    entryPoints: [entry],
    bundle: true,
    format: "esm",
    outfile: path.join(www, "app.js"),
    jsx: "automatic",
    absWorkingDir: CONSOLE,
    // The entry point lives in a temp directory, from which console/node_modules is unreachable.
    nodePaths: [path.join(CONSOLE, "node_modules")],
    define: { __AF_PDFJS_VERSION__: JSON.stringify(version), "process.env.NODE_ENV": '"production"' },
    plugins: [urlSuffix],
    logLevel: "error",
  });
  fs.writeFileSync(
    path.join(www, "index.html"),
    `<!doctype html><meta charset="utf-8"><title>pdfcheck</title>
     <link rel="stylesheet" href="/ui.css">
     <link rel="stylesheet" href="/viewer.css">
     <style>html,body,#root{height:100%;margin:0}#root{display:flex;flex-direction:column}
       body{background:#1e1e1e;--border:#444;--bar:#252526;--fg:#ddd;--muted:#999;--mono:monospace}</style>
     <div id="root"></div><script type="module" src="/app.js"></script>`,
  );
  // ui.css defines the --fs-* tokens the viewer sheets use; the app imports it before viewer.css too.
  fs.copyFileSync(path.join(CONSOLE, "src/ui/ui.css"), path.join(www, "ui.css"));
  fs.copyFileSync(path.join(CONSOLE, "src/features/viewer/viewer.css"), path.join(www, "viewer.css"));
  fs.cpSync(path.join(CONSOLE, "src/features/viewer/parts"), path.join(www, "parts"), { recursive: true, filter: (src) => !src.endsWith(".tsx") && !src.endsWith(".ts") }); // viewer.css is an index of @import only (without parts the shot comes out unstyled)
}

// ---- Main --------------------------------------------------------------------
await makeSamplePdf();
makeAssetPdf();
makeFacesPdf();
await bundle();
const { server, port, requests } = await serveDir(www);
const b = await startBrowser();
try {
  await b.goto(`http://127.0.0.1:${port}/index.html`);

  // 0. Positive control for the ink expression itself: three synthetic canvases built and
  // measured inside the browser. If this is not green, the waits in checks 2 and 7 wait for
  // nothing.
  const ink0 = await b.evaluate(`(() => {
    const c = document.createElement('canvas'); c.width = 40; c.height = 40;
    const g = c.getContext('2d');
    const blank = ${INK_FN}(c);                                   // sized but undrawn = transparent
    g.fillStyle = '#fff'; g.fillRect(0, 0, 40, 40);
    const white = ${INK_FN}(c);                                   // painted white = still nothing
    g.fillStyle = '#000'; g.fillRect(0, 0, 20, 40);
    const half = ${INK_FN}(c);                                    // left half painted black
    return { blank, white, half }; })()`);
  check(
    ink0.blank === 0 && ink0.white === 0 && ink0.half > 0.4,
    "the ink expression does not count an undrawn canvas as drawn",
    `undrawn=${(ink0.blank * 100).toFixed(2)}% white=${(ink0.white * 100).toFixed(2)}% half-black=${(ink0.half * 100).toFixed(2)}%`,
  );

  // 1. Six page frames appear and the metadata reaches the parent.
  const pages = await until(b.evaluate, PAGES_OR_FAILED, (n) => n === 6 || n < 0, PDF_LOAD_TRIES);
  check(pages === 6, "six pages are laid out", pages < 0 ? "PDF failed to load" : `pages=${pages}`);
  const meta = await b.evaluate("window.__meta && window.__meta.pages");
  check(meta === 6, "onMeta reports the page count", `meta=${meta}`);

  // 1.5 The CSS really applies. viewer.css is an index of @import only, so dropping the copy of
  // parts makes the shot come out unstyled while every check still reports OK (measured: ink
  // moved 56x, 1.78% -> 100.00%, and all 10 checks stayed OK). Before taking the shot, read one
  // computed style that differs from the default, so this does not depend on looking at it.
  const styled = await b.evaluate("getComputedStyle(document.querySelector('.pdfview')).display");
  check(styled === "flex", "the parts of viewer.css apply", `.pdfview display=${styled}`);
  // Without the token sheet every var(--fs-*) declaration drops and the other checks stay green.
  const fs12 = await b.evaluate("getComputedStyle(document.documentElement).getPropertyValue('--fs-12').trim()");
  check(fs12 === "12px", "the font-size tokens resolve", `--fs-12=${fs12 || "(undefined)"}`);

  // 2. The first page really shows a picture (share of non-white pixels).
  // Do not raise the lower bound (0.001): the value moves with the moment it is measured, since
  // until() returns on the first value past the threshold and so reads a canvas mid-paint
  // (measured: 1.07%-3.35% on a bare run). It also has to hold in CI, where the runner has no
  // Japanese fonts, renders tofu and reads 1.65% (see the notes in headless.mjs). Ink only ever
  // says that something was drawn.
  const inked = await until(b.evaluate, inkOf(".pdfview-canvas"), (v) => v > 0.001, PDF_BEHAVIOR_TRIES);
  check(inked > 0.001, "text is drawn on page 1", `ink=${(inked * 100).toFixed(2)}%`);

  // 9. Text selection. The layer's spans must sit over the glyphs: ink under the heading span,
  // and none under a same-sized rect in the margin above it (so a layer filling the whole page
  // cannot pass). The ink bound is low for the reason given in check 2 (tofu in CI).
  //
  // The anchor is the heading's page number, not its Japanese words: on a runner without
  // Japanese fonts chromium prints them as .notdef glyphs with no Unicode, so the layer holds
  // NULs there and only " 1" survives as text (measured with the CJK fonts hidden from
  // fontconfig). The first all-digit span on a page is its heading number.
  const HEAD = "/^\\d+$/";
  const onText = await until(b.evaluate, inkUnderSpan(0, HEAD), (v) => v > 0.02, PDF_BEHAVIOR_TRIES);
  const offText = await b.evaluate(inkUnderSpan(0, HEAD, -1.5));
  check(onText > 0.02 && offText >= 0 && offText < onText / 4, "the text layer sits over the glyphs of page 1",
    `ink under heading span=${(onText * 100).toFixed(1)}%, 1.5 lines above=${(offText * 100).toFixed(1)}%`);

  // A real drag (Input events, not a scripted Range), so pointer-events, z-order and
  // user-select all take part. The selection starts empty, so a drag that did nothing fails.
  const empty = await b.evaluate("String(document.getSelection())");
  // Across the whole heading line: every span sharing the number's top.
  const box = await b.evaluate(`(() => {
    const spans = [...document.querySelectorAll('.pdfview-page')[0].querySelectorAll('.textLayer span:not(.markedContent)')];
    const r = spans.find((e) => ${HEAD}.test(e.textContent)).getBoundingClientRect();
    const line = spans.map((e) => e.getBoundingClientRect()).filter((q) => q.width && Math.abs(q.top - r.top) < 2);
    return { x0: Math.min(...line.map((q) => q.left)) + 1, x1: Math.max(...line.map((q) => q.right)) - 1, y: r.top + r.height / 2 }; })()`);
  const mouse = (type, x, buttons) =>
    b.send("Input.dispatchMouseEvent", { type, x, y: box.y, button: "left", buttons, clickCount: 1 });
  await mouse("mousePressed", box.x0, 1);
  for (let k = 1; k <= 8; k++) await mouse("mouseMoved", box.x0 + ((box.x1 - box.x0) * k) / 8, 1);
  await mouse("mouseReleased", box.x1, 0);
  const picked = await b.evaluate("String(document.getSelection())");
  check(empty === "" && /\s1(\D|$)/.test(picked), "dragging over the heading selects its text",
    `before=${JSON.stringify(empty)} after=${JSON.stringify(picked)}`);

  // Copy goes through PdfView's handler and lands as text/plain, normalised (pdfText.ts). Which
  // half gets exercised depends on the fonts: with Japanese fonts chromium's PDF maps ideographs
  // to Kangxi radicals (U+2F47 for the "day" ideograph) that must be folded; without them the
  // selection carries NULs that must be dropped. The detail line says which one ran.
  const copied = await b.evaluate(`(() => { let got = null;
    const grab = (e) => { got = e.clipboardData.getData('text/plain'); };
    document.addEventListener('copy', grab);
    document.execCommand('copy');
    document.removeEventListener('copy', grab);
    return got; })()`);
  const radicals = (t) => (t.match(/[\u2f00-\u2fdf]/g) || []).length;
  const nuls = (t) => t.split("\0").length - 1;
  const clip = copied || "";
  check(
    /\s1(\D|$)/.test(clip) && radicals(clip) === 0 && nuls(clip) === 0 && (!/ページ/.test(picked) || /ページ/.test(clip)),
    "copy puts the selected text on the clipboard, normalised",
    `clipboard=${JSON.stringify(clip)} (radicals ${radicals(picked)} -> ${radicals(clip)}, NULs ${nuls(picked)} -> ${nuls(clip)})`,
  );
  await b.evaluate("document.getSelection().removeAllRanges()");

  const ratio0 = await b.evaluate(headRatio(0));

  // 3. The page number, and how it follows scrolling.
  const first = await b.evaluate("document.querySelector('.pdfview-pageno').textContent");
  check(/^1 \//.test(first), "starts on page 1", `bar=${JSON.stringify(first)}`);
  await b.evaluate("document.querySelector('.pdfview-scroll').scrollTop = 2000");
  const moved = await until(b.evaluate, "document.querySelector('.pdfview-pageno').textContent", (s) => !/^1 \//.test(s), PDF_BEHAVIOR_TRIES);
  check(!/^1 \//.test(moved), "the page number advances on scroll", `bar=${JSON.stringify(moved)}`);

  // 4. Zooming preserves the reading position (the page number).
  const before = await b.evaluate("document.querySelector('.pdfview-pageno').textContent");
  const width0 = await b.evaluate("document.querySelector('.pdfview-page').getBoundingClientRect().width");
  await b.evaluate("[...document.querySelectorAll('.pdfview-bar button')].at(-1).click()");
  const width1 = await until(
    b.evaluate,
    "document.querySelector('.pdfview-page').getBoundingClientRect().width",
    (w) => w > width0 + 1,
    PDF_BEHAVIOR_TRIES,
  );
  check(width1 > width0 + 1, "+ makes the page larger", `${Math.round(width0)} -> ${Math.round(width1)}`);
  const after = await b.evaluate("document.querySelector('.pdfview-pageno').textContent");
  check(after === before, "zooming does not change the page being read", `${before} -> ${after}`);
  // The text layer follows the zoom (TextLayer.update, not a rebuild) and still covers the glyphs.
  const readIdx = Number(after.split(" ")[0]) - 1;
  const zoomedOn = await until(b.evaluate, inkUnderSpan(readIdx, HEAD), (v) => v > 0.02, PDF_BEHAVIOR_TRIES);
  check(zoomedOn > 0.02, "after zooming the text layer still sits over the glyphs",
    `page ${readIdx + 1}: ink under heading span=${(zoomedOn * 100).toFixed(1)}%`);
  const ratio1 = await b.evaluate(headRatio(readIdx));
  check(ratio0 > 0 && Math.abs(ratio1 / ratio0 - 1) < 0.03, "the text layer's glyph size scales with the zoom",
    `heading height / page height: ${ratio0.toFixed(4)} -> ${ratio1.toFixed(4)}`);

  // 5. Zoomed wider than the pane, the left edge of the page is still reachable (centred
  // overflow).
  await b.evaluate("[...document.querySelectorAll('.pdfview-bar button')].at(-1).click()");
  await b.evaluate("[...document.querySelectorAll('.pdfview-bar button')].at(-1).click()");
  await sleep(300);
  const reach = await b.evaluate(
    `(() => { const s = document.querySelector('.pdfview-scroll'), p = document.querySelector('.pdfview-page');
       s.scrollLeft = 0;
       return Math.round(p.getBoundingClientRect().left - s.getBoundingClientRect().left); })()`,
  );
  check(reach >= 0, "the left edge of the page is reachable when zoomed", `left=${reach}px`);

  // 6. Canvases of pages far from the viewport give their area back.
  await b.evaluate("document.querySelector('.pdfview-scroll').scrollTop = 0");
  await sleep(400);
  await b.evaluate("document.querySelector('.pdfview-scroll').scrollTop = 1e7");
  const freed = await until(
    b.evaluate,
    "[...document.querySelectorAll('.pdfview-canvas')].filter((c) => c.width === 0).length",
    (n) => n > 0,
    PDF_BEHAVIOR_TRIES,
  );
  check(freed > 0, "off-screen pages release their canvas", `freed=${freed}`);

  // 10. The browser's find (Ctrl+F) only searches text in the DOM, so every page keeps its text
  // layer, released canvas or not. With the layer tied to the canvas, find saw only the pages
  // near the viewport and Enter never moved to a match on another page.
  const headed = await until(
    b.evaluate,
    `[...document.querySelectorAll('.pdfview-page .textLayer')].filter((d) =>
       [...d.querySelectorAll('span')].some((e) => ${HEAD}.test(e.textContent))).length`,
    (n) => n === 6,
    PDF_BEHAVIOR_TRIES,
  );
  const releasedWithText = await b.evaluate(`[...document.querySelectorAll('.pdfview-page')].filter((p) =>
    p.querySelector('.pdfview-canvas').width === 0 && p.querySelector('.textLayer span')).length`);
  check(headed === 6 && releasedWithText > 0, "every page keeps a findable text layer, released canvas included",
    `pages with a heading span=${headed}/6, released pages with text=${releasedWithText}`);
  // The find checks below count matches, so the sample must hold only the text written into it.
  const stamped = await b.evaluate(`[...document.querySelectorAll('.pdfview-page .textLayer')]
    .filter((d) => /file:|\\d+\\/\\d+\\/\\d+/.test(d.textContent.replace(/\\s/g, ''))).length`);
  check(stamped === 0, "the sample PDF carries no print header or footer", `pages with a date or file URL=${stamped}/6`);
  // Find paints an opaque box behind a match; the layer has to multiply onto the canvas or the
  // box hides the glyphs it found.
  const blend = await b.evaluate("getComputedStyle(document.querySelector('.pdfview-page .textLayer')).mixBlendMode");
  check(blend === "multiply", "a find highlight leaves the glyphs under it visible", `mix-blend-mode=${blend}`);

  // 11. The pane's own find bar. Driven with real key events, because the browser's find cannot
  // be driven from here at all. "18" is page 6's table cell only (quantities are 3 x page), and
  // "1" is on page 1 and on later pages (headings and body numbers survive a runner without Japanese
  // fonts; see check 9).
  const key = (k, code, vk, modifiers = 0, text) =>
    b.send("Input.dispatchKeyEvent", { type: "keyDown", key: k, code, windowsVirtualKeyCode: vk, modifiers, text })
      .then(() => b.send("Input.dispatchKeyEvent", { type: "keyUp", key: k, code, windowsVirtualKeyCode: vk, modifiers }));
  const PAGE_NO = "document.querySelector('.pdfview-pageno').textContent";
  const COUNT = "document.querySelector('.pdfview-find-count')?.textContent ?? null";
  await b.evaluate("(() => { const s = document.querySelector('.pdfview-scroll'); s.scrollTop = 0; s.focus(); })()");
  await until(b.evaluate, PAGE_NO, (t) => /^1 \//.test(t), PDF_BEHAVIOR_TRIES);
  await key("f", "KeyF", 70, 2);
  const focused = await until(b.evaluate, "document.activeElement?.closest('.pdfview-find') ? 'input' : document.activeElement?.className", (v) => v === "input", PDF_BEHAVIOR_TRIES);
  check(focused === "input", "Ctrl+F in the pane opens its find bar and focuses it", `active=${focused}`);

  await b.send("Input.insertText", { text: "18" });
  const one = await until(b.evaluate, COUNT, (t) => t === "1/1", PDF_BEHAVIOR_TRIES);
  const far = await until(b.evaluate, PAGE_NO, (t) => /^6 \//.test(t), PDF_BEHAVIOR_TRIES);
  // The current match is painted and on screen, not only the page scrolled to.
  const shown = await until(
    b.evaluate,
    `(() => { const h = CSS.highlights.get('pdf-find-current'); if (!h || h.size !== 1) return 'unpainted';
       const r = [...h][0].getBoundingClientRect(), v = document.querySelector('.pdfview-scroll').getBoundingClientRect();
       return r.width > 0 && r.top >= v.top && r.bottom <= v.bottom ? 'visible' : 'off-screen'; })()`,
    (v) => v === "visible",
    PDF_BEHAVIOR_TRIES,
  );
  check(one === "1/1" && /^6 \//.test(far) && shown === "visible", "find reaches a match on a far page and shows it",
    `count=${one} bar=${JSON.stringify(far)} current=${shown}`);
  if (SHOT) await b.screenshot(SHOT.replace(/(\.png)?$/, "-find.png"));

  await b.evaluate("document.getSelection().removeAllRanges()");
  // Back to page 1 first: a new query starts from the page being read.
  await b.evaluate("document.querySelector('.pdfview-scroll').scrollTop = 0");
  await until(b.evaluate, PAGE_NO, (t) => /^1 \//.test(t), PDF_BEHAVIOR_TRIES);
  await b.evaluate("(() => { const i = document.querySelector('.pdfview-find input'); i.focus(); i.select(); })()");
  await b.send("Input.insertText", { text: "1" });
  const many = await until(b.evaluate, COUNT, (t) => /^\d+\/(\d+)$/.test(t ?? "") && Number(t.split("/")[1]) >= 4, PDF_BEHAVIOR_TRIES);
  const total = Number(String(many).split("/")[1]);
  await key("Enter", "Enter", 13, 0, "\r");
  const stepped = await until(b.evaluate, COUNT, (t) => t === `2/${total}`, PDF_BEHAVIOR_TRIES);
  await key("Enter", "Enter", 13, 8, "\r"); // Shift+Enter: back
  await key("Enter", "Enter", 13, 8, "\r"); // and once more wraps past the first to the last
  const wrapped = await until(b.evaluate, COUNT, (t) => t === `${total}/${total}`, PDF_BEHAVIOR_TRIES);
  const lastPage = await until(b.evaluate, PAGE_NO, (t) => /^6 \//.test(t), PDF_BEHAVIOR_TRIES);
  check(
    many?.startsWith("1/") && stepped === `2/${total}` && wrapped === `${total}/${total}` && /^6 \//.test(lastPage),
    "Enter and Shift+Enter step through the matches, wrapping and scrolling",
    `start=${many} enter=${stepped} shift+enter x2=${wrapped} bar=${JSON.stringify(lastPage)}`,
  );
  await b.evaluate("[...document.querySelectorAll('.pdfview-find button')][1].click()"); // down: wraps to the first
  const down = await until(b.evaluate, COUNT, (t) => t === `1/${total}`, PDF_BEHAVIOR_TRIES);
  const backTop = await until(b.evaluate, PAGE_NO, (t) => /^1 \//.test(t), PDF_BEHAVIOR_TRIES);
  check(down === `1/${total}` && /^1 \//.test(backTop), "the down button moves to the next match and scrolls to it",
    `count=${down} bar=${JSON.stringify(backTop)}`);

  // From a button, not the input: Escape is handled by the whole bar.
  await b.evaluate("[...document.querySelectorAll('.pdfview-find button')][1].focus()");
  await key("Escape", "Escape", 27);
  const closed = await until(
    b.evaluate,
    "document.querySelector('.pdfview-find') ? 'open' : (CSS.highlights.get('pdf-find')?.size ?? 0) + ' painted'",
    (v) => v === "0 painted",
    PDF_BEHAVIOR_TRIES,
  );
  check(closed === "0 painted", "Escape on a find-bar button closes it and clears its highlights", closed);

  // In the Console the pane's generic find (PaneFind) takes Ctrl+F first and hands it over with
  // this event (lib/ownFind.ts); the PDF pane must answer it by opening its own bar.
  const handed = await b.evaluate(`(() => {
    const v = document.querySelector('.pdfview[data-own-find]');
    if (!v) return 'unmarked';
    v.dispatchEvent(new CustomEvent('af-own-find'));
    return 'sent'; })()`);
  const handedOpen = await until(b.evaluate, "document.activeElement?.closest('.pdfview-find') ? 'focused' : document.querySelector('.pdfview-find') ? 'open, unfocused' : 'closed'", (v) => v === "focused", PDF_BEHAVIOR_TRIES);
  check(handed === "sent" && handedOpen === "focused", "the hand-over from the pane's generic find opens the PDF find bar",
    `${handed}, bar ${handedOpen}`);
  await key("Escape", "Escape", 27);

  // 12. Swapping the document while its text layers are still being built. Page indices repeat
  // across documents, so a late job for the old one must not claim or tear down a page of the new
  // one: after a burst of swaps, every page of the final document still gets its text layer.
  // Timing-dependent, but the staggered swaps below hit it reliably (measured: without the
  // generation check, 3 runs out of 3 ended with 5/6 pages).
  // Each round lets the sample start building its layers, then swaps to another copy of it at a
  // slightly later moment, so some swap lands while a page of the old copy is mid-render.
  for (let k = 0; k < 12; k++) {
    await b.evaluate(`window.__setSrc("/sample.pdf?swap=${k}")`);
    await sleep(40 + 15 * k);
  }
  await b.evaluate(`window.__setSrc("/sample.pdf?swap=final")`);
  const swapped = await until(
    b.evaluate,
    `[...document.querySelectorAll('.pdfview-page .textLayer')].filter((d) =>
       [...d.querySelectorAll('span')].some((e) => ${HEAD}.test(e.textContent))).length`,
    (n) => n === 6,
    PDF_BEHAVIOR_TRIES,
  );
  check(swapped === 6, "after swapping documents mid-build every page has its text layer", `pages with a heading span=${swapped}/6`);

  if (SHOT) {
    await b.evaluate("document.querySelector('.pdfview-scroll').scrollTop = 0");
    await sleep(600);
    await b.screenshot(SHOT);
  }

  // 7. The bundled assets are actually requested, and actually served.
  // Two halves: the request count is > 0, and none of those requests 404s. "No 404s" alone
  // passes trivially — never requesting anything also produces zero 404s.
  await b.goto(`http://127.0.0.1:${port}/index.html?src=/assets.pdf`);
  await until(b.evaluate, PAGES_OR_FAILED, (n) => n === 1 || n < 0, PDF_LOAD_TRIES);
  const inkedAsset = await until(b.evaluate, inkOrFailed(".pdfview-canvas"), (v) => v > 0.001 || v < -1, PDF_LOAD_TRIES);
  const asked = requests.filter((r) => r.path.startsWith(ASSET_PREFIX));
  const missed = asked.filter((r) => r.status !== 200);
  const kinds = new Set(asked.map((r) => r.path.slice(ASSET_PREFIX.length).split("/")[0]));
  check(
    kinds.has("cmaps") && kinds.has("standard_fonts"),
    "a PDF without embedded fonts requests the bundled assets (cMap + standard 14 fonts)",
    `${asked.length} requests for ${ASSET_PREFIX}: ${[...kinds].join(" ") || "(none)"}`,
  );
  check(
    missed.length === 0,
    "the bundled assets are served (no 404)",
    missed.length ? `404: ${[...new Set(missed.map((r) => r.path))].slice(0, 3).join(" ")}` : `all ${asked.length} requests 200`,
  );
  check(inkedAsset > 0.001, "text is drawn for a PDF without embedded fonts too",
    inkedAsset < -1 ? "PDF failed to load" : `ink=${(inkedAsset * 100).toFixed(2)}%`);

  // 7b. Helvetica in all four styles, no embedded face, no system fonts: drawn from the vendored
  // Liberation Sans, and indistinguishable in extent from the GPL files pdf.js ships. Same advance
  // widths are what "metric-compatible" promises; a wrong or missing glyph (a .notdef box, a blank)
  // moves the extent or the ink share. Two controls keep a green from meaning "nothing ran": the
  // GPL set must draw ink too, and the fonts must have been requested from the vendored URL.
  await b.goto(`http://127.0.0.1:${port}/faces.html`);
  const facesReady = await until(b.evaluate, "!!window.__facesReady", (v) => v === true, PDF_LOAD_TRIES);
  check(facesReady === true, "the faces page (pdf.js with useSystemFonts: false) loads", `ready=${facesReady}`);
  const fontsUrl = `${ASSET_PREFIX}standard_fonts/`;
  const mine = await b.evaluate(`window.__faces(${JSON.stringify(fontsUrl)})`);
  const gpl = await b.evaluate(`window.__faces("/gpl-fonts/")`);
  const liberationAsked = requests.filter((r) => r.path.startsWith(fontsUrl) && /LiberationSans-.*\.ttf$/.test(r.path));
  const askedNames = new Set(liberationAsked.map((r) => r.path.slice(fontsUrl.length)));
  check(
    LIBERATION_SANS_FILES.every((f) => askedNames.has(f)) && liberationAsked.every((r) => r.status === 200),
    "the four Liberation Sans files are fetched from the bundled path and served",
    `${[...askedNames].join(" ") || "(none)"}`,
  );
  const hasText = (rows) => rows.every((r) => r.ink > 0.01 && r.x1 > r.x0);
  check(hasText(gpl), "control: the GPL files pdf.js ships draw text in all four styles here", gpl.map((r) => `${(r.ink * 100).toFixed(1)}%`).join(" "));
  check(hasText(mine), "Helvetica / Bold / Oblique / BoldOblique without an embedded face draw text through the vendored Liberation Sans",
    mine.map((r) => `${(r.ink * 100).toFixed(1)}%`).join(" "));
  // Extent within 1.5%: the advance widths of the two builds agree (Arial metrics), so the line is as long.
  const widthOk = mine.every((r, i) => Math.abs(r.x1 - r.x0 - (gpl[i].x1 - gpl[i].x0)) <= 0.015 * (gpl[i].x1 - gpl[i].x0));
  check(widthOk, "each style's text extent matches the GPL build's within 1.5%",
    mine.map((r, i) => `${r.x1 - r.x0}/${gpl[i].x1 - gpl[i].x0}`).join(" "));
  // Ink within 10%: a face swapped for another style of the family (Regular where Bold belongs)
  // keeps the extent to about 1.4% but moves the ink share by a quarter.
  const inkOk = mine.every((r, i) => Math.abs(r.ink - gpl[i].ink) <= 0.1 * gpl[i].ink);
  check(inkOk, "each style's ink share matches the GPL build's within 10%",
    mine.map((r, i) => `${(r.ink * 100).toFixed(1)}/${(gpl[i].ink * 100).toFixed(1)}`).join(" "));

  // 8. A corrupt PDF states a reason instead of showing a blank surface.
  await b.goto(`http://127.0.0.1:${port}/index.html?src=/broken.pdf`);
  const failed = await until(b.evaluate, "document.querySelector('.pdfview.pdf-failed')?.textContent || ''", (s) => !!s, PDF_BEHAVIOR_TRIES);
  check(!!failed, "a corrupt PDF shows a reason", JSON.stringify(failed));
} finally {
  b.close();
  server.close();
}

process.exit(report());
