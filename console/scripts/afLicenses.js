// Vite plugin: writes the licence notices of the npm packages that ended up in the Console bundle
// to third-party-licenses.md (and the same bytes as .txt) next to index.html, and fails the build
// on a forbidden licence.
//
// Why it exists: MIT, ISC, BSD and Apache-2.0 require the notice to travel with copies, and the
// minifier drops the licence comments, so nothing in dist/ otherwise tells a recipient who wrote
// what they run. The Settings > About page opens this file in the Markdown pane.
//
// Which packages: the ones with code or assets in the emitted bundle, not everything in
// package.json. A dependency that was tree-shaken away or only runs at build time ships nothing
// and is not listed. "In the bundle" is read from three places, because none alone is complete:
//   - chunk `modules` with rendered code (JS),
//   - stylesheet modules of the module graph (a side-effect `import "pkg/style.css"` renders no JS
//     and Vite merges the stylesheet, so the chunk and the CSS asset name nothing),
//   - emitted assets' `originalFileNames` (fonts referenced from CSS), which are relative to the
//     project root and must be resolved before they name a package directory.
// Vite also hides packages from all three when it processes these inputs:
//   - a `?worker` entry is bundled by a separate worker build, and the main build re-emits it as an
//     asset that names no module. The worker build runs `worker.plugins`, so the plugin has a second
//     half (`workerPlugin()`) that reports the worker build's packages to the main one; vite.config.js
//     wires it, so a new `?worker` import needs nothing else.
//   - a font or image under `assetsInlineLimit` (4 kB) is inlined into the CSS as a data URI and is
//     neither a module nor an asset, and CSS `@import` files are merged into the importing
//     stylesheet. The PostCSS companion sees both before they are lost: it reports the imported
//     files, and resolves the `url()` and `image-set()` references of the merged stylesheet the
//     way Vite does (relative, alias or package specifier).
import fs from "node:fs";
import path from "node:path";

export const LICENSES_MD = "third-party-licenses.md";
export const LICENSES_TXT = "third-party-licenses.txt";

// SPDX ids accepted without a look. Anything else that is not forbidden is listed for review in
// the build log (LGPL, MPL, EPL, unknown) — decided by a person, never silently.
const PERMITTED = new Set([
  "0bsd",
  "apache-2.0",
  "blueoak-1.0.0",
  "bsd-2-clause",
  "bsd-3-clause",
  "cc-by-4.0",
  "cc0-1.0",
  "isc",
  "mit",
  "mit-0",
  // Decided on #6679 / #6704: the SIL Open Font License covers the Liberation Sans files served for
  // PDFs without embedded fonts. It lets the fonts be bundled and redistributed unmodified.
  "ofl-1.1",
  "python-2.0",
  "unicode-3.0",
  "unlicense",
  "zlib",
]);

/** The copyleft families that may not ship in the bundle. LGPL is deliberately not matched. */
const FORBIDDEN = /^(a?gpl|sspl|busl)(-|$)/;

/** @returns {"permitted"|"review"|"forbidden"} for one SPDX id (a `-or-later` / `+` suffix is the same id). */
export function classifyId(id) {
  const k = id.trim().toLowerCase().replace(/\+$/, "");
  if (PERMITTED.has(k)) return "permitted";
  if (FORBIDDEN.test(k)) return "forbidden";
  return "review";
}

const RANK = { permitted: 0, review: 1, forbidden: 2 };
const RESERVED = new Set(["AND", "OR", "WITH"]);
// An SPDX licence or exception identifier: letters, digits, dots, hyphens and a trailing "+".
const SPDX_ID = /^[A-Za-z0-9][A-Za-z0-9.-]*\+?$/;
// Exceptions that turn a GPL / AGPL grant into something a person has to read rather than a
// refusal. Only these (lower-cased SPDX ids): an unknown word after WITH is no reason to lower
// the bar, and SSPL / BUSL have no exceptions to speak of.
const GPL_EXCEPTIONS = new Set([
  "autoconf-exception-2.0",
  "autoconf-exception-3.0",
  "bison-exception-2.2",
  "classpath-exception-2.0",
  "font-exception-2.0",
  "gcc-exception-3.0",
  "gcc-exception-3.1",
  "liberation-exception-1.1",
  "linux-syscall-note",
]);
// Every exception id the check has read before. One it has not is a term it cannot judge, so the
// expression goes to review (or stays forbidden) rather than passing on a word it does not know.
const KNOWN_EXCEPTIONS = new Set([...GPL_EXCEPTIONS, "llvm-exception", "openssl-exception", "swift-exception", "universal-foss-exception-1.0"]);

/**
 * Classifies an SPDX expression: `A OR B` is as good as its best branch (the recipient may pick),
 * `A AND B` as bad as its worst. `GPL WITH <a known exception>` is "review", not "forbidden": an
 * exception is exactly the case a person has to read. An expression the parser cannot read to its
 * end (a missing `)`, a dangling `WITH` / `OR`, a token that is not an SPDX id, an exception id it
 * does not know) is "review" — never "permitted" — and "forbidden" when a forbidden term was read
 * anywhere in it, because a broken expression is no evidence that the recipient may choose
 * something else.
 */
export function classifyExpression(expr) {
  const tokens = expr.match(/\(|\)|[^\s()]+/g) ?? [];
  let i = 0;
  let bad = false;
  let sawForbidden = false;
  const isId = (t) => t !== undefined && !RESERVED.has(t.toUpperCase()) && SPDX_ID.test(t);
  const parseOr = () => {
    let best = parseAnd();
    while (tokens[i]?.toUpperCase() === "OR") {
      i++;
      const next = parseAnd();
      if (RANK[next] < RANK[best]) best = next;
    }
    return best;
  };
  const parseAnd = () => {
    let worst = parseAtom();
    while (tokens[i]?.toUpperCase() === "AND") {
      i++;
      const next = parseAtom();
      if (RANK[next] > RANK[worst]) worst = next;
    }
    return worst;
  };
  const parseAtom = () => {
    const t = tokens[i];
    if (t === "(") {
      i++;
      const inner = parseOr();
      if (tokens[i] === ")") i++;
      else bad = true;
      return inner;
    }
    if (!isId(t)) {
      bad = true;
      return "review";
    }
    i++;
    let cls = classifyId(t);
    if (tokens[i]?.toUpperCase() === "WITH") {
      i++;
      const exc = tokens[i];
      if (isId(exc)) i++;
      if (!isId(exc) || !KNOWN_EXCEPTIONS.has(exc.toLowerCase())) bad = true;
      else if (cls === "forbidden" && /^a?gpl/i.test(t) && GPL_EXCEPTIONS.has(exc.toLowerCase())) cls = "review";
    }
    if (cls === "forbidden") sawForbidden = true;
    return cls;
  };
  const out = parseOr();
  if (!bad && i === tokens.length) return out;
  // The parser stopped or gave up somewhere: a forbidden id anywhere in the text, read or not (a
  // missing operator hides the rest of it), keeps the expression forbidden.
  const anyForbidden = sawForbidden || tokens.some((t) => isId(t) && classifyId(t) === "forbidden");
  return anyForbidden ? "forbidden" : "review";
}

/** The package's declared licence as one expression string ("" when it declares none). */
export function declaredLicense(pkg) {
  const l = pkg.license;
  if (typeof l === "string") return l.trim();
  if (l && typeof l.type === "string") return l.type.trim();
  if (Array.isArray(pkg.licenses)) {
    return pkg.licenses
      .map((x) => (typeof x === "string" ? x : x?.type))
      .filter(Boolean)
      .join(" OR ");
  }
  return "";
}

/** `<root>/node_modules/@scope/name/rest` → the package directory, or null outside node_modules. */
export function packageDirOf(file) {
  const clean = file.split("?")[0].replace(/\\/g, "/");
  const marker = "/node_modules/";
  const at = clean.lastIndexOf(marker);
  if (at < 0) return null;
  const rest = clean.slice(at + marker.length).split("/");
  const n = rest[0].startsWith("@") ? 2 : 1;
  if (rest.length < n) return null;
  return clean.slice(0, at + marker.length) + rest.slice(0, n).join("/");
}

// A licence file: LICENSE, LICENSE.md, LICENSE-MIT, LICENCE.txt, COPYING, UNLICENSE. Not
// `license-update.mjs` (a script that happens to be named after the licence): anything that is code
// or data by extension is out.
const LICENSE_FILE = /^(licen[sc]e|copying|unlicense)(?:[-_.][a-z0-9_.-]*)?$/i;
const NOTICE_FILE = /^notice(?:\.(?:md|markdown|txt))?$/i;
const NOT_TEXT = /\.(?:[cm]?[jt]sx?|json|jsonc|ya?ml|sh|bash|py|rb|go|map|css|html?|wasm|node|d\.ts|png|svg)$/i;
const PLAIN_NAME = /^(licen[sc]e|copying|unlicense)(\.(md|markdown|txt))?$/i;

function readText(file) {
  return fs.readFileSync(file, "utf8").replace(/^\uFEFF/, "").replace(/\r\n?/g, "\n").trim();
}

/**
 * The package's licence files, LICENSE first, as [{label, text}]. `notice` selects its NOTICE file
 * instead: Apache's acknowledgements travel with the copy, but they are not the licence, so they are
 * kept apart and never stand in for a missing licence text.
 */
function readLicenseFiles(dir, notice = false) {
  let names;
  try {
    names = fs.readdirSync(dir);
  } catch {
    return [];
  }
  return names
    .filter(
      (n) => (notice ? NOTICE_FILE : LICENSE_FILE).test(n) && !NOT_TEXT.test(n) && fs.statSync(path.join(dir, n)).isFile(),
    )
    .sort((a, b) => Number(PLAIN_NAME.test(b)) - Number(PLAIN_NAME.test(a)) || a.localeCompare(b))
    .map((n) => ({ label: n, text: readText(path.join(dir, n)) }))
    .filter((f) => f.text !== "");
}

/**
 * A package with no licence file that states its licence in the README (fastdom: "## License" and
 * the full MIT text). Taken only when that section reads as an MIT text, so a README that merely
 * says "MIT" adds nothing.
 */
function readReadmeLicense(dir) {
  let names;
  try {
    names = fs.readdirSync(dir);
  } catch {
    return null;
  }
  const readme = names.find((n) => /^readme(\.(md|markdown|txt))?$/i.test(n));
  if (!readme) return null;
  const lines = readText(path.join(dir, readme)).split("\n");
  const start = lines.findIndex((l) => /^#{1,6}\s*licen[sc]e(s|d)?\s*$/i.test(l.trim()));
  if (start < 0) return null;
  let end = lines.length;
  for (let i = start + 1; i < lines.length; i++) {
    if (/^#{1,6}\s/.test(lines[i])) {
      end = i;
      break;
    }
  }
  const text = lines.slice(start + 1, end).join("\n").trim();
  return isFullMit(text) ? { label: `${readme} (License section)`, text } : null;
}

const COPYRIGHT_LINE = /^\s*(copyright\b|\(c\)|©)/i;
// "Copyright notice and this permission notice…" is licence prose, and "[yyyy]" is Apache's
// appendix template: neither is a notice.
const NOT_NOTICE = /^\s*copyright\s+(notice|holders?|owners?|law|and|in)\b|\[(yyyy|year|name)[^\]]*\]/i;
const RESERVED_LINE = /^\s*all rights reserved\.?\s*$/i;
const isNoticeLine = (l) => COPYRIGHT_LINE.test(l) && !NOT_NOTICE.test(l);

/**
 * Splits a licence text into its copyright notice and the rest. The notice differs per package
 * while the body is shared, which is what lets one text stand for many modules. The notice is the
 * first run of copyright lines (blank lines and "All rights reserved." allowed between them) within
 * the first eight non-empty lines, and it ends at the first line of anything else: a licence's
 * permission paragraph can itself start a line with "copyright notice" (ISC's wraps there).
 */
export function splitNotice(text) {
  const lines = text.split("\n");
  let seen = 0;
  let first = -1;
  for (let i = 0; i < lines.length; i++) {
    if (lines[i].trim() !== "" && ++seen > 8) break;
    if (isNoticeLine(lines[i])) {
      first = i;
      break;
    }
  }
  if (first < 0) return { notice: [], body: text.trim() };
  const notice = [];
  let end = first;
  for (; end < lines.length; end++) {
    const l = lines[end];
    if (l.trim() === "") continue;
    if (notice.length < 12 && (isNoticeLine(l) || (notice.length > 0 && RESERVED_LINE.test(l)))) notice.push(l.trim());
    else break;
  }
  const body = [...lines.slice(0, first), ...lines.slice(end)].join("\n").replace(/^\n+/, "").trimEnd();
  return { notice, body };
}

/**
 * Copyright lines from the head of the package's entry file ("/*! @license DOMPurify | (c) Cure53 and
 * other contributors | …", pdf.js's "Copyright 2024 Mozilla Foundation"). Used only when the licence
 * files carry no notice of their own, so Apache-2.0 / BSD attribution is not dropped for a package
 * whose LICENSE is the bare standard text.
 */
export function headerNotices(dir, pkg) {
  const seen = new Set();
  const out = [];
  const entries = [pkg.module, pkg.main, typeof pkg.browser === "string" ? pkg.browser : null];
  for (const rel of entries) {
    if (typeof rel !== "string") continue;
    let head;
    try {
      const fd = fs.openSync(path.join(dir, rel), "r");
      const buf = Buffer.alloc(4096);
      const n = fs.readSync(fd, buf, 0, buf.length, 0);
      fs.closeSync(fd);
      head = buf.toString("utf8", 0, n);
    } catch {
      continue;
    }
    for (const line of head.split("\n").slice(0, 40)) {
      for (const seg of line.replace(/^[\s/*!#%]+/, "").split("|")) {
        const s = seg.replace(/[\s*/]+$/, "").trim();
        if (isNoticeLine(s) && s.length <= 200 && !seen.has(s)) {
          seen.add(s);
          out.push(s);
        }
      }
    }
    if (out.length) break;
  }
  return out.slice(0, 3);
}

const MIT_BODY =
  'permission is hereby granted, free of charge, to any person obtaining a copy of this software and associated documentation files (the "software"), to deal in the software without restriction, including without limitation the rights to use, copy, modify, merge, publish, distribute, sublicense, and/or sell copies of the software, and to permit persons to whom the software is furnished to do so, subject to the following conditions: the above copyright notice and this permission notice shall be included in all copies or substantial portions of the software. the software is provided "as is", without warranty of any kind, express or implied, including but not limited to the warranties of merchantability, fitness for a particular purpose and noninfringement. in no event shall the authors or copyright holders be liable for any claim, damages or other liability, whether in an action of contract, tort or otherwise, arising from, out of or in connection with the software or the use or other dealings in the software.';
const squashText = (t) => t.replace(/["'`\u2018\u2019\u201c\u201d]/g, "").replace(/\s+/g, " ").toLowerCase();

/**
 * The whole standard MIT text, grant through disclaimer, compared as a whole with quotes and
 * whitespace ignored. A README that quotes part of it, or says "MIT", is not a licence file: taking
 * it would turn a missing text into a present one.
 */
export const isFullMit = (text) => squashText(text).includes(squashText(MIT_BODY));

/**
 * Exactly the standard MIT licence: an optional title, the copyright lines, and nothing else but the
 * standard terms. This, not isFullMit, is what lets the check name an undeclared package "MIT": a
 * text with extra conditions contains the standard text too, and is not MIT's terms.
 */
export const isExactMit = (text) =>
  squashText(splitNotice(text).body).replace(/^\(?(?:the )?mit license(?: \(mit\))?\)?\s*/, "") === squashText(MIT_BODY);

/** The id a licence text unmistakably is, for labelling a package's second file; "" when unsure. */
function detectId(text) {
  if (isExactMit(text)) return "MIT";
  if (/Apache License\s+Version 2\.0/i.test(text)) return "Apache-2.0";
  if (/Attribution 4\.0 International/i.test(text)) return "CC-BY-4.0";
  if (/Mozilla Public License,? (Version|v\.) ?2\.0/i.test(text)) return "MPL-2.0";
  if (/Permission to use, copy, modify, and\/or distribute this software for any\s+purpose with or without fee/i.test(text)) return "ISC";
  if (/Redistribution and use in source and binary forms/i.test(text)) {
    // The 4-clause licence has the 3-clause's "neither the name" too; its advertising clause is the tell.
    if (/advertising materials/i.test(text)) return "BSD-4-Clause";
    if (/Neither the name/i.test(text)) return "BSD-3-Clause";
    if (/Redistributions in binary form/i.test(text)) return "BSD-2-Clause";
  }
  return "";
}

function authorOf(pkg) {
  const a = pkg.author;
  const name = typeof a === "string" ? a : a?.name;
  return typeof name === "string" ? name.replace(/\s*[<(].*$/, "").trim() : "";
}

/** `whole`: keep the file's text as it is (a NOTICE that is only a copyright line is still the notice). */
function fileEntry(label, text, whole = false) {
  const { notice, body } = splitNotice(text);
  return { label, id: detectId(text), notice, body: whole ? text : body };
}

/**
 * @typedef {{label:string,id:string,notice:string[],body:string}} LicenseFile
 * @typedef {{name:string,version:string,license:string,class:string,notice:string[],files:LicenseFile[],extra:LicenseFile[],noText:boolean}} Component
 * @param {Iterable<string>} dirs package directories
 * @param {Array<{packageDir:string,parts:Array<{name:string,file:string,license:string,notice?:string[]}>}>} [components]
 *   parts of a package that ship with their own licence file and licence (pdf.js's cMaps and fonts)
 * @returns {Component[]}
 */
export function readPackages(dirs, components = []) {
  const out = new Map();
  // The same package reaches us under a symlinked and a real path (a shared node_modules), and
  // twice when a module and an asset both name it: one entry per real directory.
  const real = new Set();
  for (const d of dirs) {
    try {
      real.add(fs.realpathSync(d));
    } catch {
      /* gone since the bundle was written — nothing to list */
    }
  }
  for (const dir of real) {
    let pkg;
    try {
      pkg = JSON.parse(fs.readFileSync(path.join(dir, "package.json"), "utf8"));
    } catch {
      continue;
    }
    if (typeof pkg.name !== "string") continue;
    let license = declaredLicense(pkg);
    let files = readLicenseFiles(dir);
    if (files.length === 0) {
      const readme = readReadmeLicense(dir);
      if (readme) files = [readme];
    }
    // Each file keeps its own notice, id and text: codicons ships CC-BY-4.0 for the font and MIT
    // for the code, and a single "package licence" would hide one of them.
    const entries = files.map((f) => fileEntry(f.label, f.text));
    const noticeFiles = readLicenseFiles(dir, true).map((f) => fileEntry(f.label, f.text, true));
    // The package's own notice first (licence files, else the entry file's header), then what its
    // NOTICE file adds for bundled parts: one must not stand in for the other.
    let notice = [...new Set(entries.flatMap((e) => e.notice))];
    if (notice.length === 0) notice = headerNotices(dir, pkg);
    notice = [...new Set([...notice, ...noticeFiles.flatMap((e) => e.notice)])];
    // A package with no `license` field whose every licence file is exactly the standard MIT text:
    // say MIT rather than make a person re-derive it. One file with other terms next to an MIT one
    // (a dual licence, an added condition) would be misnamed by "any", so the package stays UNKNOWN
    // and all its files are listed for review, as does anything less clear.
    if (!license && files.length > 0 && files.every((f) => isExactMit(f.text))) license = "MIT";
    if (notice.length === 0 && authorOf(pkg)) notice = [`by ${authorOf(pkg)} (as named in package.json)`];
    out.set(`${pkg.name}@${pkg.version}`, {
      name: pkg.name,
      version: String(pkg.version ?? ""),
      license: license || "UNKNOWN",
      class: license ? classifyExpression(license) : "review",
      notice,
      files: entries.filter((e) => e.body !== ""),
      extra: noticeFiles,
      noText: files.length === 0,
    });
  }
  for (const c of components) {
    let pkg;
    try {
      pkg = JSON.parse(fs.readFileSync(path.join(c.packageDir, "package.json"), "utf8"));
    } catch {
      continue;
    }
    for (const part of c.parts) {
      const file = path.join(c.packageDir, part.file);
      const text = fs.existsSync(file) ? readText(file) : "";
      const entry = text ? fileEntry(path.basename(part.file), text) : null;
      // The part names its own notice: its file's head is a comment block, a PostScript header or a
      // text with the GPL's own copyright further down, and no generic rule reads all of those.
      if (entry && part.notice) {
        entry.notice = part.notice;
        entry.body = text;
      }
      out.set(`${pkg.name} (${part.name})@${pkg.version}`, {
        name: `${pkg.name} (${part.name})`,
        version: String(pkg.version ?? ""),
        license: part.license,
        class: classifyExpression(part.license),
        notice: entry?.notice ?? [],
        files: entry && entry.body ? [entry] : [],
        extra: [],
        noText: text === "",
      });
    }
  }
  return [...out.values()].sort((a, b) =>
    a.name === b.name ? a.version.localeCompare(b.version) : a.name.localeCompare(b.name),
  );
}

const normalize = (s) => s.replace(/\s+/g, " ").trim();

/** Backslash-escapes what Markdown would treat as markup, for text that is not in a code fence. */
export function escapeMd(s) {
  return s.replace(/[\\`*_{}[\]<>#|~]/g, "\\$&");
}

function fence(text) {
  let n = 3;
  for (const m of text.matchAll(/`+/g)) n = Math.max(n, m[0].length + 1);
  const bar = "`".repeat(n);
  return `${bar}text\n${text}\n${bar}`;
}

/** The Markdown document: per-module notice, then every distinct licence text once. */
export function renderMarkdown(packages) {
  // One number per distinct normalized body across all files of all packages, so a standard text
  // shared by two packages is stored once even when one of them also has a second file.
  const texts = new Map();
  const numberOf = (body) => {
    const key = normalize(body);
    let t = texts.get(key);
    if (!t) texts.set(key, (t = { n: texts.size + 1, body }));
    return t.n;
  };
  const refOf = (f) => ({ label: f.label, id: f.id, notice: f.notice, n: numberOf(f.body) });
  const refs = new Map(packages.map((p) => [p, { files: p.files.map(refOf), extra: (p.extra ?? []).map(refOf) }]));
  const out = [
    "# Third-party licences",
    "",
    "The Agent Fleet Console bundle includes the open-source packages below. Each entry gives the",
    "package, its licence id and its copyright notice; the full licence text is the numbered one it",
    "points to, stored once however many packages share it. Components that are vendored into the",
    "repository rather than installed from npm are named in the `NOTICE` file.",
    "",
    `${packages.length} packages.`,
    "",
    "## Packages",
    "",
  ];
  for (const p of packages) {
    const { files, extra } = refs.get(p);
    out.push(`### ${escapeMd(p.name)} ${escapeMd(p.version)}`, "");
    out.push(`- Licence: ${escapeMd(p.license)}`);
    out.push(`- Copyright: ${p.notice.length ? p.notice.map(escapeMd).join(" / ") : "not stated in the package"}`);
    // With more than one file, say which text each is, its id, and whose notice goes with it, so
    // "LICENSE-CODE (MIT)" and its own copyright are not lost behind the package's single declared id.
    const item = (x, many) =>
      (many ? `${escapeMd(x.label)}${x.id ? ` (${x.id})` : ""}: ` : "") +
      `text ${x.n} below` +
      (many && x.notice.length ? `, ${x.notice.map(escapeMd).join(" / ")}` : "");
    out.push(
      `- Licence text: ${files.length ? files.map((x) => item(x, files.length > 1)).join("; ") : "the package ships no licence file; see its licence id above"}`,
    );
    if (extra.length) out.push(`- Notice file: ${extra.map((x) => item(x, true)).join("; ")}`);
    out.push("");
  }
  out.push("## Licence texts", "");
  for (const t of texts.values()) {
    out.push(`### Licence text ${t.n}`, "", fence(t.body), "");
  }
  return out.join("\n");
}

/** Returns the build-failing and review-needed packages (as "name@version (licence)"). */
export function judge(packages) {
  const fmt = (p) => `${p.name}@${p.version} (${p.license})`;
  return {
    forbidden: packages.filter((p) => p.class === "forbidden").map(fmt),
    review: packages.filter((p) => p.class === "review").map(fmt),
    noText: packages.filter((p) => p.noText).map(fmt),
  };
}

// Stylesheets are the one kind of module that can ship with no JS and no asset naming it: Vite merges
// them into the page's CSS. Every other non-JS module that is loaded (a JSON file imported for one
// field, say) leaves nothing in the output when unused, so it is not evidence of shipping.
// A stylesheet imported as a JS value (`?inline`, `?raw`, `?url`) is shipped, if at all, as that value,
// which the chunk's rendered modules or the emitted assets already show; unused, it leaves nothing.
const isStylesheet = (id) => {
  const [file, query = ""] = id.split("?");
  return /\.(?:css|scss|sass|less|styl|stylus|pcss|postcss)$/i.test(file) && !/(?:^|&)(?:inline|raw|url)(?:&|=|$)/.test(query);
};

/** A stylesheet whose `url()` references Vite resolves (not `?raw` / `?url`, which keep the text or the path as it is). */
const resolvesUrls = (id) => {
  const [file, query = ""] = id.split("?");
  return /\.(?:css|scss|sass|less|styl|stylus|pcss|postcss)$/i.test(file) && !/(?:^|&)(?:raw|url)(?:&|=|$)/.test(query);
};

// The patterns of Vite's url rewrite (vite:css: UrlRewritePostcssPlugin and parseSrcset), copied so
// that what is resolved here is what Vite inlines. A wider match names files that never ship, or
// fails a build on text Vite leaves alone (`URL()`, `my-url()`, an unclosed `image-set(` in a
// string); a narrower one drops a notice.
const CSS_URL = /(?<!@import\s+)(?<=^|[^\w\-\u0080-\uffff])url\((\s*('[^']+'|"[^"]+")\s*|(?:\\.|[^'")\\])+)\)/g;
const CSS_IMAGE_SET = /(?<=image-set\()((?:[\w-]{1,256}\([^)]*\)|[^)])*)(?=\))/g;
const IMAGE_CANDIDATE = /(?:^|\s|(?<=,))([\w-]+\([^)]*\)|"[^"]*"|'[^']*'|[^,]\S*[^,])\s*(?:\s(\w[^,]+))?(?:,|$)/g;
const NOT_REWRITTEN = /(?:gradient|element|cross-fade|image)\(/;

/** The candidates of every `image-set()`: `"a.png" 1x` names a file without `url()`. */
function imageSetCandidates(value) {
  return [...value.matchAll(CSS_IMAGE_SET)].flatMap(([, list]) => {
    const srcset = list
      .trim()
      .replace(/(?: |\\t|\\n|\\f|\\r)+/g, " ")
      .replace(/\r?\n/, "")
      .replace(/,\s+/, ", ")
      .replaceAll(/\s+/g, " ");
    return [...srcset.matchAll(IMAGE_CANDIDATE)].map((m) => m[1].trim()).filter((url) => !NOT_REWRITTEN.test(url));
  });
}

/**
 * The files a CSS declaration value refers to, as Vite would resolve them (quotes and CSS escapes
 * removed). What Vite leaves alone names nothing: `data:`, `scheme://` and protocol-relative URLs,
 * `#fragment`, and a function such as `var()`.
 */
export function cssReferences(value) {
  const urls = [...value.matchAll(CSS_URL)].map((m) => m[1].trim());
  // Vite rewrites url() first and reads image-set() from the result, so a url() candidate is
  // already counted and a ")" inside it does not end the list.
  return [...urls, ...imageSetCandidates(value.replace(CSS_URL, "url()"))]
    .map((raw) => (/^["']/.test(raw) ? raw.slice(1, -1) : raw))
    .filter((ref) => ref !== "" && !ref.startsWith("#") && !/^(?:[a-z]+:)?\/\//.test(ref))
    .filter((ref) => !/^\s*data:/i.test(ref) && !/^[a-z_][.\w-]*\(/i.test(ref))
    .map((ref) => ref.replace(/\\(\W)/g, "$1"));
}

/**
 * @param {{components?: Parameters<typeof readPackages>[1]}} [opts] `components`: parts of a package
 *   that the build copies into dist/ outside the bundle graph, with their own licence file.
 * @returns a Vite plugin with companions for `worker.plugins` and `css.postcss.plugins`, which
 *   report packages used by worker bundles, and by CSS `@import` and stylesheet references.
 */
export function afThirdPartyLicenses(opts = {}) {
  let root = process.cwd();
  // Vite's own resolver for stylesheet references. Unset outside a build (`apply` below), where the
  // PostCSS companion still runs but nothing reads what it would collect.
  let resolveCssRef;
  // The main build starts from an empty set on every generateBundle, so a rebuild of the same plugin
  // instance (`vite build --watch`) drops a package that was removed. A worker build's packages
  // arrive earlier, while the main build transforms the `?worker` import, and are kept per worker
  // entry: Vite reuses a cached worker bundle without running its plugins, so clearing them on every
  // main rebuild would lose the packages of a worker that did not change, and a changed worker
  // replaces its own set instead of adding to it. A worker whose import is removed while watching
  // keeps its entry until the watcher restarts: its packages stay listed (never dropped), because a
  // `new Worker(new URL(...))` worker is not a module id of the main build, so nothing here can tell
  // a removed worker from one that is merely cached.
  const workers = new Map();
  const cssImports = new Map();
  const cssAssets = new Map();
  const collect = (ctx, bundle, dirs) => {
    const add = (file) => {
      const d = packageDirOf(file);
      if (d) dirs.add(d);
    };
    const addStylesheet = (id) => {
      // PostCSS is given the id without Vite's `?direct` (removeDirectQuery), and that is the key.
      const key = id.replace(/(\?|&)direct=?(?:&|$)/, "$1").replace(/[?&]$/, "");
      for (const file of cssImports.get(key) ?? []) add(file);
      for (const file of cssAssets.get(key) ?? []) add(file);
    };
    for (const item of Object.values(bundle)) {
      if (item.type === "chunk") {
        for (const [id, mod] of Object.entries(item.modules ?? {})) {
          if (id.startsWith("\0") || mod.renderedLength <= 0) continue;
          add(id);
          // A used `?inline` stylesheet ships its resolved imports and inlined URLs as a JS string.
          if (resolvesUrls(id)) addStylesheet(id);
        }
      } else {
        // Relative to the project root; a bare "node_modules/x/y" does not match "/node_modules/".
        for (const f of item.originalFileNames ?? []) add(path.resolve(root, f));
      }
    }
    for (const id of ctx.getModuleIds()) {
      if (id.startsWith("\0") || !isStylesheet(id)) continue;
      add(id);
      addStylesheet(id);
    }
  };
  const track = {
    apply: "build",
    configResolved(config) {
      root = config.root;
      // The options of the resolver vite:css uses for url() and image-set(): relative to the
      // declaring file first, then as a package, with aliases.
      resolveCssRef = config.createResolver({ preferRelative: true, tryIndex: false, extensions: [] });
    },
  };
  return {
    name: "af-third-party-licenses",
    ...track,
    postcssPlugin() {
      return {
        postcssPlugin: "af-css-import-licenses",
        async OnceExit(css, { result }) {
          // Vite inlines CSS imports before bundling. These messages retain the actual resolved
          // paths, including nested imports. Key them by stylesheet ID so unused ?inline
          // modules can be ignored and a retransform replaces its previous dependencies.
          const files = result.messages
            .filter((m) => m.type === "dependency" && m.plugin === "postcss-import")
            .map((m) => m.file);
          if (files.length) cssImports.set(result.opts.from, files);
          else cssImports.delete(result.opts.from);
          if (!resolveCssRef) return;
          // Vite's url rewrite runs after this hook, on the same declarations: imports are already
          // merged in, and each declaration still knows which file it came from.
          const refs = [];
          css.walkDecls((decl) => {
            for (const ref of cssReferences(decl.value)) refs.push([ref, decl.source?.input.file]);
          });
          const resolved = await Promise.all(
            refs.map(([ref, importer]) => resolveCssRef(decodeURI(ref).split("#")[0], importer)),
          );
          const assets = resolved.filter(Boolean).map((file) => file.replace(/[?#].*$/, ""));
          if (assets.length) cssAssets.set(result.opts.from, assets);
          else cssAssets.delete(result.opts.from);
        },
      };
    },
    /** The half for `worker.plugins`: reports a worker build's packages, writes nothing. */
    workerPlugin() {
      return {
        name: "af-third-party-licenses:worker",
        ...track,
        generateBundle(_options, bundle) {
          const dirs = new Set();
          collect(this, bundle, dirs);
          const entry = Object.values(bundle).find((c) => c.type === "chunk" && c.isEntry);
          if (entry?.facadeModuleId) workers.set(entry.facadeModuleId, dirs);
        },
      };
    },
    generateBundle(_options, bundle) {
      const dirs = new Set([...workers.values()].flatMap((w) => [...w]));
      collect(this, bundle, dirs);
      for (const c of opts.components ?? []) {
        const d = packageDirOf(c.packageDir);
        if (d) dirs.add(d);
      }

      const packages = readPackages(dirs, opts.components);
      const { forbidden, review, noText } = judge(packages);
      if (forbidden.length) {
        this.error(`forbidden licence in the Console bundle: ${forbidden.join(", ")}`);
      }
      if (review.length) {
        this.warn(`third-party licences that need a review (not on the permitted list): ${review.join(", ")}`);
      }
      if (noText.length) {
        this.warn(`packages that ship no licence file: ${noText.join(", ")}`);
      }
      const source = renderMarkdown(packages);
      this.emitFile({ type: "asset", fileName: LICENSES_MD, source });
      // Same bytes as .txt: a deployment that serves unknown extensions as a download still shows this.
      this.emitFile({ type: "asset", fileName: LICENSES_TXT, source });
    },
  };
}
