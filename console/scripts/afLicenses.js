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
//   - non-JS modules of the module graph (a side-effect `import "pkg/style.css"` renders no JS and
//     Vite merges the stylesheet, so the chunk and the CSS asset name nothing),
//   - emitted assets' `originalFileNames` (fonts referenced from CSS), which are relative to the
//     project root and must be resolved before they name a package directory.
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

/**
 * Classifies an SPDX expression: `A OR B` is as good as its best branch (the recipient may pick),
 * `A AND B` as bad as its worst. `GPL WITH <exception>` is "review", not "forbidden": an exception
 * is exactly the case a person has to read. An expression the parser cannot read to its end
 * (a missing `)`, a dangling `WITH` / `OR`, a stray operator) is "review" — never "permitted".
 */
export function classifyExpression(expr) {
  const tokens = expr.match(/\(|\)|[^\s()]+/g) ?? [];
  let i = 0;
  let bad = false;
  const isId = (t) => t !== undefined && t !== "(" && t !== ")" && !RESERVED.has(t.toUpperCase());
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
    const cls = classifyId(t);
    if (tokens[i]?.toUpperCase() === "WITH") {
      i++;
      if (isId(tokens[i])) i++;
      else bad = true;
      return cls === "forbidden" ? "review" : cls;
    }
    return cls;
  };
  const out = parseOr();
  return bad || i < tokens.length ? "review" : out;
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

// A licence file: LICENSE, LICENSE.md, LICENSE-MIT, LICENCE.txt, COPYING, UNLICENSE, NOTICE. Not
// `license-update.mjs` (a script that happens to be named after the licence): anything that is code
// or data by extension is out.
const LICENSE_FILE = /^(licen[sc]e|copying|unlicense|notice)(?:[-_.][a-z0-9_.-]*)?$/i;
const NOT_TEXT = /\.(?:[cm]?[jt]sx?|json|jsonc|ya?ml|sh|bash|py|rb|go|map|css|html?|wasm|node|d\.ts|png|svg)$/i;
const PLAIN_NAME = /^(licen[sc]e|copying|unlicense)(\.(md|markdown|txt))?$/i;

function readText(file) {
  return fs.readFileSync(file, "utf8").replace(/^\uFEFF/, "").replace(/\r\n?/g, "\n").trim();
}

/** The package's licence files, LICENSE first, as [{label, text}]. */
function readLicenseFiles(dir) {
  let names;
  try {
    names = fs.readdirSync(dir);
  } catch {
    return [];
  }
  return names
    .filter((n) => LICENSE_FILE.test(n) && !NOT_TEXT.test(n) && fs.statSync(path.join(dir, n)).isFile())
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
  return looksLikeMit(text) ? { label: `${readme} (License section)`, text } : null;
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

export const looksLikeMit = (text) => {
  const t = text.replace(/\s+/g, " ");
  return (
    /permission is hereby granted, free of charge, to any person obtaining a copy/i.test(t) &&
    /the software is provided ["']as is["']/i.test(t)
  );
};

/** The id a licence text unmistakably is, for labelling a package's second file; "" when unsure. */
function detectId(text) {
  if (looksLikeMit(text)) return "MIT";
  if (/Apache License\s+Version 2\.0/i.test(text)) return "Apache-2.0";
  if (/Attribution 4\.0 International/i.test(text)) return "CC-BY-4.0";
  return "";
}

function authorOf(pkg) {
  const a = pkg.author;
  const name = typeof a === "string" ? a : a?.name;
  return typeof name === "string" ? name.replace(/\s*[<(].*$/, "").trim() : "";
}

function fileEntry(label, text) {
  const { notice, body } = splitNotice(text);
  return { label, id: detectId(text), notice, body };
}

/**
 * @typedef {{label:string,id:string,notice:string[],body:string}} LicenseFile
 * @typedef {{name:string,version:string,license:string,class:string,notice:string[],files:LicenseFile[],noText:boolean}} Component
 * @param {Iterable<string>} dirs package directories
 * @param {Array<{packageDir:string,parts:Array<{name:string,file:string,license:string}>}>} [components]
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
    let notice = [...new Set(entries.flatMap((e) => e.notice))];
    if (notice.length === 0) notice = headerNotices(dir, pkg);
    // A package with no `license` field but an unmistakable MIT file: say MIT rather than make a
    // person re-derive it. Anything less clear stays UNKNOWN and is listed for review.
    if (!license && files.some((f) => looksLikeMit(f.text))) license = "MIT";
    if (notice.length === 0 && authorOf(pkg)) notice = [`by ${authorOf(pkg)} (as named in package.json)`];
    out.set(`${pkg.name}@${pkg.version}`, {
      name: pkg.name,
      version: String(pkg.version ?? ""),
      license: license || "UNKNOWN",
      class: license ? classifyExpression(license) : "review",
      notice,
      files: entries.filter((e) => e.body !== ""),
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
      out.set(`${pkg.name} (${part.name})@${pkg.version}`, {
        name: `${pkg.name} (${part.name})`,
        version: String(pkg.version ?? ""),
        license: part.license,
        class: classifyExpression(part.license),
        notice: entry?.notice ?? [],
        files: entry && entry.body ? [entry] : [],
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
  const refs = new Map(packages.map((p) => [p, p.files.map((f) => ({ label: f.label, id: f.id, n: numberOf(f.body) }))]));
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
    const r = refs.get(p);
    out.push(`### ${escapeMd(p.name)} ${escapeMd(p.version)}`, "");
    out.push(`- Licence: ${escapeMd(p.license)}`);
    out.push(`- Copyright: ${p.notice.length ? p.notice.map(escapeMd).join(" / ") : "not stated in the package"}`);
    // Name each file when there is more than one, so "LICENSE-CODE (MIT)" is not lost behind the
    // package's single declared id.
    const text = r.length
      ? r.map((x) => (r.length > 1 ? `${escapeMd(x.label)}${x.id ? ` (${x.id})` : ""}: ` : "") + `text ${x.n} below`).join("; ")
      : "the package ships no licence file; see its licence id above";
    out.push(`- Licence text: ${text}`, "");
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

const isJs = (id) => /\.[cm]?[jt]sx?$/.test(id.split("?")[0]);

/**
 * @param {{components?: Parameters<typeof readPackages>[1]}} [opts] `components`: parts of a package
 *   that the build copies into dist/ outside the bundle graph, with their own licence file.
 */
export function afThirdPartyLicenses(opts = {}) {
  let root = process.cwd();
  return {
    name: "af-third-party-licenses",
    apply: "build",
    configResolved(config) {
      root = config.root;
    },
    generateBundle(_options, bundle) {
      const dirs = new Set();
      const add = (file) => {
        const d = packageDirOf(file);
        if (d) dirs.add(d);
      };
      for (const item of Object.values(bundle)) {
        if (item.type === "chunk") {
          for (const [id, mod] of Object.entries(item.modules ?? {})) {
            if (!id.startsWith("\0") && mod.renderedLength > 0) add(id);
          }
        } else {
          // Relative to the project root; a bare "node_modules/x/y" does not match "/node_modules/".
          for (const f of item.originalFileNames ?? []) add(path.resolve(root, f));
        }
      }
      for (const id of this.getModuleIds()) {
        if (!id.startsWith("\0") && !isJs(id)) add(id);
      }
      for (const c of opts.components ?? []) add(c.packageDir);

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
