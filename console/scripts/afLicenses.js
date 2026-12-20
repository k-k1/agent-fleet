// Vite plugin: writes the licence notices of the npm packages that ended up in the Console bundle
// to third-party-licenses.md (and the same bytes as .txt) next to index.html, and fails the build
// on a forbidden licence.
//
// Why it exists: MIT, ISC, BSD and Apache-2.0 require the notice to travel with copies, and the
// minifier drops the licence comments, so nothing in dist/ otherwise tells a recipient who wrote
// what they run. The Settings > About page opens this file in the Markdown pane.
//
// Which packages: the ones with code or assets in the emitted bundle (chunk `modules`, asset
// `originalFileNames`), not everything in package.json. A dependency that was tree-shaken away
// or only runs at build time ships nothing and is not listed.
import fs from "node:fs";
import { createRequire } from "node:module";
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

/**
 * Classifies an SPDX expression: `A OR B` is as good as its best branch (the recipient may pick),
 * `A AND B` as bad as its worst, `WITH <exception>` does not change the id's class. Anything the
 * tokenizer cannot parse is "review".
 */
export function classifyExpression(expr) {
  const tokens = expr.replace(/\(/g, " ( ").replace(/\)/g, " ) ").split(/\s+/).filter(Boolean);
  let i = 0;
  let bad = false;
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
    const t = tokens[i++];
    if (t === undefined) {
      bad = true;
      return "review";
    }
    if (t === "(") {
      const inner = parseOr();
      if (tokens[i] === ")") i++;
      return inner;
    }
    if (tokens[i]?.toUpperCase() === "WITH") i += 2;
    return classifyId(t);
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

const LICENSE_FILE = /^(licen[sc]e|copying|unlicense)(\b|[-_.])/i;

/** Every licence file of a package (`LICENSE`, then `LICENSE-MIT` style ones), BOM and CRLF removed. */
function readLicenseTexts(dir) {
  let names;
  try {
    names = fs.readdirSync(dir);
  } catch {
    return [];
  }
  const plain = (n) => /^licen[sc]e(\.(md|txt))?$/i.test(n);
  return names
    .filter((n) => LICENSE_FILE.test(n) && fs.statSync(path.join(dir, n)).isFile())
    .sort((a, b) => Number(plain(b)) - Number(plain(a)) || a.localeCompare(b))
    .map((n) => fs.readFileSync(path.join(dir, n), "utf8").replace(/^\uFEFF/, "").replace(/\r\n?/g, "\n").trim())
    .filter(Boolean);
}

const COPYRIGHT_LINE = /^\s*(copyright\b|\(c\)|©)(?!.*\[(yyyy|year|name)[^\]]*\])/i;
const RESERVED_LINE = /^\s*all rights reserved\.?\s*$/i;

/**
 * Splits a licence text into its copyright notice (the lines at its head) and the rest. The notice
 * differs per package while the body is shared, which is what lets one text stand for many modules.
 * Only the first lines are looked at: Apache-2.0's appendix has a "Copyright [yyyy]" template line
 * that belongs to the text.
 */
export function splitNotice(text) {
  const lines = text.split("\n");
  const notice = [];
  const body = [];
  let seen = 0;
  for (const line of lines) {
    if (line.trim() !== "") seen++;
    if (seen <= 8 && notice.length < 12 && (COPYRIGHT_LINE.test(line) || (notice.length > 0 && RESERVED_LINE.test(line)))) {
      notice.push(line.trim());
    } else {
      body.push(line);
    }
  }
  return { notice, body: body.join("\n").replace(/^\n+/, "").trimEnd() };
}

export const looksLikeMit = (text) => {
  const t = text.replace(/\s+/g, " ");
  return (
    /permission is hereby granted, free of charge, to any person obtaining a copy/i.test(t) &&
    /the software is provided "as is"/i.test(t)
  );
};

function authorOf(pkg) {
  const a = pkg.author;
  const name = typeof a === "string" ? a : a?.name;
  return typeof name === "string" ? name.replace(/\s*[<(].*$/, "").trim() : "";
}

/**
 * @param {Iterable<string>} dirs package directories
 * @returns {Array<{name,version,license,class,notice:string[],body:string,noText:boolean}>}
 */
export function readPackages(dirs) {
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
    const texts = readLicenseTexts(dir);
    // Each file's own head carries its notice (codicons: CC-BY-4.0 for the font, MIT for the code).
    const parts = texts.map(splitNotice);
    const notice = parts.flatMap((x) => x.notice);
    const body = parts.map((x) => x.body).filter(Boolean).join("\n\n");
    // A package with no `license` field but an unmistakable MIT file: say MIT rather than make a
    // person re-derive it. Anything less clear stays UNKNOWN and is listed for review.
    if (!license && texts.some(looksLikeMit)) license = "MIT";
    if (texts.length === 0 && authorOf(pkg)) notice.push(`by ${authorOf(pkg)} (as named in package.json)`);
    out.set(`${pkg.name}@${pkg.version}`, {
      name: pkg.name,
      version: String(pkg.version ?? ""),
      license: license || "UNKNOWN",
      class: license ? classifyExpression(license) : "review",
      notice,
      body,
      noText: texts.length === 0,
    });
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
  const texts = new Map(); // normalized body -> { n, body, ids:Set }
  for (const p of packages) {
    if (p.body === "") continue;
    const key = normalize(p.body);
    let t = texts.get(key);
    if (!t) texts.set(key, (t = { n: texts.size + 1, body: p.body }));
    p.textNo = t.n;
  }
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
    out.push(`### ${escapeMd(p.name)} ${escapeMd(p.version)}`, "");
    out.push(`- Licence: ${escapeMd(p.license)}`);
    out.push(`- Copyright: ${p.notice.length ? p.notice.map(escapeMd).join(" / ") : "not stated in the package"}`);
    out.push(
      `- Licence text: ${p.textNo ? `text ${p.textNo} below` : "the package ships no licence file; see its licence id above"}`,
      "",
    );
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

export function afThirdPartyLicenses() {
  return {
    name: "af-third-party-licenses",
    apply: "build",
    generateBundle(_options, bundle) {
      const dirs = new Set();
      for (const item of Object.values(bundle)) {
        if (item.type === "chunk") {
          for (const [id, mod] of Object.entries(item.modules ?? {})) {
            if (id.startsWith("\0") || !(mod.renderedLength > 0)) continue;
            const d = packageDirOf(id);
            if (d) dirs.add(d);
          }
        } else {
          for (const f of item.originalFileNames ?? []) {
            const d = packageDirOf(f);
            if (d) dirs.add(d);
          }
        }
      }
      // pdf.js's cMaps and standard fonts are copied into dist/ by afPdfjsAssets after the bundle
      // closes, so no module or asset names the package for them; list it explicitly.
      const pdfjs = packageDirOf(createRequire(import.meta.url).resolve("pdfjs-dist/package.json"));
      if (pdfjs) dirs.add(pdfjs);

      const packages = readPackages(dirs);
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
