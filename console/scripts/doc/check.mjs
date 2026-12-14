// Check the simple preview of Office documents (docs/log/82 §82.4).
//
// What it guards: that the WASM really loads in a real browser and can convert real OOXML.
// jsdom can never tell us that, since WebAssembly initialisation, fetch and the served
// Content-Type are all involved. How the Markdown is rendered is MarkdownView's job, so
// MarkdownView is stubbed out here and the conversion output is inspected as a string.
//
// The samples are minimal OOXML assembled here, with a hand-written zip, to keep binaries out
// of the repository. Fidelity on real documents is deliberately not measured here; that lives
// in the measurements in docs/log/82 §82.2.
//
//   npm --prefix console run doc:check
//   node console/scripts/doc/check.mjs --screenshot /tmp/doc.png
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { checker, serveDir, startBrowser, until } from "../lib/headless.mjs";

const CONSOLE = path.resolve(fileURLToPath(new URL("../..", import.meta.url)));
const { check, report } = checker();
const shotArg = process.argv.indexOf("--screenshot");
const SHOT = shotArg > 0 ? process.argv[shotArg + 1] : "";
const www = fs.mkdtempSync(path.join(os.tmpdir(), "af-doccheck-"));
process.on("exit", () => fs.rmSync(www, { recursive: true, force: true }));

// ---- Minimal zip writer (uncompressed = stored) -----------------------------
const CRC = (() => {
  const t = new Int32Array(256);
  for (let n = 0; n < 256; n++) {
    let c = n;
    for (let k = 0; k < 8; k++) c = c & 1 ? 0xedb88320 ^ (c >>> 1) : c >>> 1;
    t[n] = c;
  }
  return (buf) => {
    let c = -1;
    for (const b of buf) c = t[(c ^ b) & 0xff] ^ (c >>> 8);
    return (c ^ -1) >>> 0;
  };
})();

function zip(entries) {
  const locals = [];
  const central = [];
  let offset = 0;
  for (const [name, text] of Object.entries(entries)) {
    const data = Buffer.from(text, "utf8");
    const nameBuf = Buffer.from(name, "utf8");
    const crc = CRC(data);
    const local = Buffer.alloc(30);
    local.writeUInt32LE(0x04034b50, 0);
    local.writeUInt16LE(20, 4);
    local.writeUInt32LE(crc, 14);
    local.writeUInt32LE(data.length, 18);
    local.writeUInt32LE(data.length, 22);
    local.writeUInt16LE(nameBuf.length, 26);
    locals.push(local, nameBuf, data);

    const dir = Buffer.alloc(46);
    dir.writeUInt32LE(0x02014b50, 0);
    dir.writeUInt16LE(20, 4);
    dir.writeUInt16LE(20, 6);
    dir.writeUInt32LE(crc, 16);
    dir.writeUInt32LE(data.length, 20);
    dir.writeUInt32LE(data.length, 24);
    dir.writeUInt16LE(nameBuf.length, 28);
    dir.writeUInt32LE(offset, 42);
    central.push(dir, nameBuf);
    offset += local.length + nameBuf.length + data.length;
  }
  const dirBuf = Buffer.concat(central);
  const end = Buffer.alloc(22);
  end.writeUInt32LE(0x06054b50, 0);
  end.writeUInt16LE(Object.keys(entries).length, 8);
  end.writeUInt16LE(Object.keys(entries).length, 10);
  end.writeUInt32LE(dirBuf.length, 12);
  end.writeUInt32LE(offset, 16);
  return Buffer.concat([...locals, dirBuf, end]);
}

// ---- Samples (minimal docx / xlsx / pptx) -----------------------------------
const RELS = (target, type) =>
  `<?xml version="1.0" encoding="UTF-8"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
  `<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/${type}" Target="${target}"/></Relationships>`;

const W = "http://schemas.openxmlformats.org/wordprocessingml/2006/main";
const docx = zip({
  "[Content_Types].xml":
    `<?xml version="1.0" encoding="UTF-8"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">` +
    `<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>` +
    `<Default Extension="xml" ContentType="application/xml"/>` +
    `<Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/></Types>`,
  "_rels/.rels": RELS("word/document.xml", "officeDocument"),
  "word/document.xml":
    `<?xml version="1.0" encoding="UTF-8"?><w:document xmlns:w="${W}"><w:body>` +
    `<w:p><w:r><w:t>四半期レポートの本文</w:t></w:r></w:p>` +
    `<w:p><w:r><w:rPr><w:b/></w:rPr><w:t>太字の段落</w:t></w:r></w:p>` +
    `<w:tbl><w:tr><w:tc><w:p><w:r><w:t>りんご</w:t></w:r></w:p></w:tc>` +
    `<w:tc><w:p><w:r><w:t>12</w:t></w:r></w:p></w:tc></w:tr></w:tbl>` +
    `</w:body></w:document>`,
});

const S = "http://schemas.openxmlformats.org/spreadsheetml/2006/main";
const xlsx = zip({
  "[Content_Types].xml":
    `<?xml version="1.0" encoding="UTF-8"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">` +
    `<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>` +
    `<Default Extension="xml" ContentType="application/xml"/>` +
    `<Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>` +
    `<Override PartName="/xl/worksheets/sheet1.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>` +
    `<Override PartName="/xl/worksheets/sheet2.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/></Types>`,
  "_rels/.rels": RELS("xl/workbook.xml", "officeDocument"),
  "xl/_rels/workbook.xml.rels":
    `<?xml version="1.0" encoding="UTF-8"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
    `<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/>` +
    `<Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet2.xml"/></Relationships>`,
  "xl/workbook.xml":
    `<?xml version="1.0" encoding="UTF-8"?><workbook xmlns="${S}" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">` +
    `<sheets><sheet name="売上" sheetId="1" r:id="rId1"/><sheet name="メモ" sheetId="2" r:id="rId2"/></sheets></workbook>`,
  "xl/worksheets/sheet1.xml":
    `<?xml version="1.0" encoding="UTF-8"?><worksheet xmlns="${S}"><sheetData>` +
    `<row r="1"><c r="A1" t="inlineStr"><is><t>商品</t></is></c><c r="B1" t="inlineStr"><is><t>数量</t></is></c></row>` +
    `<row r="2"><c r="A2" t="inlineStr"><is><t>みかん</t></is></c><c r="B2"><v>34</v></c></row>` +
    `</sheetData></worksheet>`,
  "xl/worksheets/sheet2.xml":
    `<?xml version="1.0" encoding="UTF-8"?><worksheet xmlns="${S}"><sheetData>` +
    `<row r="1"><c r="A1" t="inlineStr"><is><t>2枚目のシート</t></is></c></row></sheetData></worksheet>`,
});

const P = "http://schemas.openxmlformats.org/presentationml/2006/main";
const A = "http://schemas.openxmlformats.org/drawingml/2006/main";
const pptx = zip({
  "[Content_Types].xml":
    `<?xml version="1.0" encoding="UTF-8"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">` +
    `<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>` +
    `<Default Extension="xml" ContentType="application/xml"/>` +
    `<Override PartName="/ppt/presentation.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.presentation.main+xml"/>` +
    `<Override PartName="/ppt/slides/slide1.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.slide+xml"/></Types>`,
  "_rels/.rels": RELS("ppt/presentation.xml", "officeDocument"),
  "ppt/_rels/presentation.xml.rels": RELS("slides/slide1.xml", "slide"),
  "ppt/presentation.xml":
    `<?xml version="1.0" encoding="UTF-8"?><p:presentation xmlns:p="${P}" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">` +
    `<p:sldIdLst><p:sldId id="256" r:id="rId1"/></p:sldIdLst></p:presentation>`,
  "ppt/slides/slide1.xml":
    `<?xml version="1.0" encoding="UTF-8"?><p:sld xmlns:p="${P}" xmlns:a="${A}"><p:cSld><p:spTree>` +
    `<p:sp><p:txBody><a:bodyPr/><a:p><a:r><a:t>スライドの見出し</a:t></a:r></a:p>` +
    `<a:p><a:r><a:t>箇条書きの項目</a:t></a:r></a:p></p:txBody></p:sp>` +
    `</p:spTree></p:cSld></p:sld>`,
});

fs.writeFileSync(path.join(www, "sample.docx"), docx);
fs.writeFileSync(path.join(www, "sample.xlsx"), xlsx);
fs.writeFileSync(path.join(www, "sample.pptx"), pptx);
// An Office extension over content that is not even a zip. It must not silently render blank.
fs.writeFileSync(path.join(www, "broken.docx"), Buffer.from("not an office document at all"));

// ---- Bundle, using the production DocPreview as-is --------------------------
const esbuild = await import("esbuild");
const entry = path.join(www, "entry.jsx");
fs.writeFileSync(
  entry,
  `import { createRoot } from "react-dom/client";
   import { DocPreview } from ${JSON.stringify(path.join(CONSOLE, "src/features/viewer/DocPreview.tsx"))};
   const q = new URLSearchParams(location.search);
   createRoot(document.getElementById("root")).render(
     <DocPreview src={q.get("src") || "/sample.docx"} format={q.get("fmt") || undefined} />,
   );`,
);
// Rendering Markdown is MarkdownView's job; stub it out so the conversion output itself is what
// gets inspected.
const stubMarkdown = {
  name: "stub-markdown",
  setup(build) {
    build.onResolve({ filter: /MarkdownView\.tsx$/ }, () => ({ path: "stub-markdown", namespace: "stub" }));
    build.onLoad({ filter: /.*/, namespace: "stub" }, () => ({
      contents: `export function MarkdownView({ source }) { return <pre data-md>{source}</pre>; }`,
      loader: "jsx",
      // A virtual module has no resolution base, so point it at console/ to make the
      // react/jsx-runtime that JSX injects resolvable.
      resolveDir: CONSOLE,
    }));
  },
};
// `?url` is a suffix esbuild does not know; match vite's meaning by copying the WASM into www
// and returning its URL.
const urlSuffix = {
  name: "url-suffix",
  setup(build) {
    build.onResolve({ filter: /\?url$/ }, (args) => ({ path: args.path, namespace: "af-url" }));
    build.onLoad({ filter: /.*/, namespace: "af-url" }, (args) => {
      const from = path.join(CONSOLE, "node_modules", args.path.replace(/\?url$/, ""));
      const name = path.basename(from);
      fs.copyFileSync(from, path.join(www, name));
      return { contents: `export default ${JSON.stringify("/" + name)};`, loader: "js" };
    });
  },
};
await esbuild.build({
  entryPoints: [entry],
  bundle: true,
  format: "esm",
  outfile: path.join(www, "app.js"),
  jsx: "automatic",
  absWorkingDir: CONSOLE,
  nodePaths: [path.join(CONSOLE, "node_modules")],
  define: { "process.env.NODE_ENV": '"production"' },
  plugins: [stubMarkdown, urlSuffix],
  logLevel: "error",
});
fs.writeFileSync(
  path.join(www, "index.html"),
  `<!doctype html><meta charset="utf-8"><title>doccheck</title>
   <link rel="stylesheet" href="/ui.css">
   <link rel="stylesheet" href="/viewer.css">
   <style>html,body,#root{height:100%;margin:0}#root{display:flex;flex-direction:column}
     body{background:#1e1e1e;color:#ddd;--border:#444;--bar:#252526;--fg:#ddd;--muted:#999;--mono:monospace}</style>
   <div id="root"></div><script type="module" src="/app.js"></script>`,
);
// ui.css defines the --fs-* tokens the viewer sheets use; the app imports it before viewer.css too.
fs.copyFileSync(path.join(CONSOLE, "src/ui/ui.css"), path.join(www, "ui.css"));
fs.copyFileSync(path.join(CONSOLE, "src/features/viewer/viewer.css"), path.join(www, "viewer.css"));
fs.cpSync(path.join(CONSOLE, "src/features/viewer/parts"), path.join(www, "parts"), { recursive: true, filter: (src) => !src.endsWith(".tsx") && !src.endsWith(".ts") }); // viewer.css is an index of @import only; without parts the shot comes out unstyled

// ---- Inspect -----------------------------------------------------------------
const { server, port, requests } = await serveDir(www);
const b = await startBrowser();
const md = () => b.evaluate("document.querySelector('[data-md]')?.textContent || ''");
// The converted body, and the status line DocPreview shows instead of one. Read together in a
// single evaluation so the two cannot come from different moments.
const PANE = `JSON.stringify({
  md: document.querySelector('[data-md]')?.textContent || '',
  status: [...document.querySelectorAll('.docpreview-status')].map((e) => e.textContent).join(' '),
})`;
// The failure state carries the download hint under the reason; the "converting" one does not
// (DocPreview.tsx). Same signal the broken-file check below waits on.
const settled = (s) => !!s.md || s.status.includes("ダウンロード");
// How long to poll. `until` exits as soon as the condition holds, so a larger value costs nothing
// on a fast machine. Locally doc:check completes in ~2.5-2.9 s; on a busy GitHub runner the
// conversion did not settle within 15 s (the old 150-try limit) for a randomly-chosen document
// across two consecutive CI runs (PR #893; .wasm was served 200 both times). 600 tries = 60 s
// gives 4× headroom with the same fast-path.
const DOC_TRIES = 600;
// Why there is no body. Waiting on the body alone runs the whole deadline for any failure and
// then reports "missing: …", which cannot tell a conversion that came out wrong from a WASM that
// never loaded — the state that produced the CI flake this fixes. The served-request record is
// the only place the fetch itself shows up: nothing about it reaches the DOM.
const noBody = (pane) => {
  const wasm = requests.filter((r) => r.path.endsWith(".wasm"));
  const served = wasm.length ? wasm.map((r) => `${r.path} ${r.status}`).join(" ") : "the WASM was never requested";
  return `the pane says ${JSON.stringify(pane.status.trim()) || "nothing"} — ${served}${b.logs.length ? " — " + b.logs.join(" / ") : ""}`;
};
try {
  for (const [file, fmt, wants] of [
    ["sample.docx", "docx", ["四半期レポートの本文", "太字の段落", "りんご"]],
    ["sample.xlsx", "xlsx", ["売上", "メモ", "みかん", "34", "2枚目のシート"]],
    ["sample.pptx", "pptx", ["スライドの見出し", "箇条書きの項目"]],
  ]) {
    await b.goto(`http://127.0.0.1:${port}/index.html?src=/${file}&fmt=${fmt}`);
    const pane = JSON.parse(await until(b.evaluate, PANE, (s) => settled(JSON.parse(s)), DOC_TRIES));
    const missing = wants.filter((w) => !pane.md.includes(w));
    check(
      missing.length === 0,
      `${file} converts to Markdown`,
      missing.length === 0 ? `${pane.md.length} chars` : pane.md ? `missing: ${missing.join(", ")}` : noBody(pane),
    );
  }

  // A table stays a table (a GFM row). Picking up the values is not enough if the columns are
  // mangled, because then it cannot be read.
  await b.goto(`http://127.0.0.1:${port}/index.html?src=/sample.xlsx&fmt=xlsx`);
  const table = JSON.parse(await until(b.evaluate, PANE, (s) => settled(JSON.parse(s)), DOC_TRIES));
  const sheet = table.md;
  check(
    /\|\s*みかん\s*\|\s*34\s*\|/.test(sheet),
    "a table renders as a GFM table",
    sheet ? JSON.stringify(sheet.split("\n").find((l) => l.includes("みかん")) || "") : noBody(table),
  );

  // The "simple preview" caveat sits where it is seen before reading starts.
  const note = await b.evaluate("document.querySelector('.docpreview-note')?.textContent || ''");
  check(note.includes("簡易プレビュー"), "states that this is a simple preview", JSON.stringify(note.trim().slice(0, 30)));

  // The CSS really applies. viewer.css is an index of @import only, so dropping the copy of
  // parts would let every check pass with a completely unstyled page: the verdict would not
  // change by a single character while the screenshot became a different picture. Catch that
  // here rather than by eye, before the shot is taken.
  //
  // Do not test for "font-size is exactly 11px": what matters is that parts applies, not the
  // 11px, and measured, changing doc.css font-size from 11px to 12px alone turned this check
  // red. Instead, put a bare element of the same tag next to it and compare: if parts applies,
  // the computed style differs from the default somewhere; if it does not, every property
  // matches. That stays green for any CSS value and goes red only when the copy is dropped.
  const styled = await b.evaluate(
    `(() => { const el = document.querySelector('.docpreview-note');
       if (!el) return { error: 'no .docpreview-note' };
       const bare = document.createElement(el.tagName);
       el.parentNode.insertBefore(bare, el);            // same parent = same inheritance
       const a = getComputedStyle(el), b = getComputedStyle(bare);
       const props = ['display', 'fontSize', 'paddingLeft', 'borderBottomStyle', 'backgroundColor'];
       const diff = props.filter((p) => a[p] !== b[p]).map((p) => p + '=' + a[p] + '≠' + b[p]);
       bare.remove();
       return { diff, fontSize: a.fontSize }; })()`,
  );
  check(
    !styled.error && styled.diff.length > 0,
    "viewer.css parts apply",
    styled.error || (styled.diff.length ? styled.diff.join(" / ") : `every property equals the bare element (font-size=${styled.fontSize})`),
  );

  // Without the token sheet every var(--fs-*) declaration drops and the other checks stay green.
  const fs12 = await b.evaluate("getComputedStyle(document.documentElement).getPropertyValue('--fs-12').trim()");
  check(fs12 === "12px", "the font-size tokens resolve", `--fs-12=${fs12 || "(undefined)"}`);

  if (SHOT) await b.screenshot(SHOT);

  // A broken file must show the reason and a download link, not a blank page.
  await b.goto(`http://127.0.0.1:${port}/index.html?src=/broken.docx&fmt=docx`);
  // Wait on the same condition that is asserted. Waiting merely for non-empty text returns on
  // the in-progress "converting the document" message, which races the assertion against the
  // link that appears afterwards and loses whenever conversion is even slightly slow. Wait for
  // the terminal state, then read.
  const hint = await until(
    b.evaluate,
    "[...document.querySelectorAll('.docpreview-status')].map((e) => e.textContent).join(' ')",
    (s) => s.includes("ダウンロード"),
    DOC_TRIES,
  );
  const why = await b.evaluate("document.querySelector('.docpreview-status')?.textContent || ''");
  check(!!why, "a broken file shows the reason", JSON.stringify(why));
  check(hint.includes("ダウンロード"), "offers a way to open the original");
  check(await md() === "", "a broken file shows no body surface");
} finally {
  b.close();
  server.close();
}
process.exit(report());
