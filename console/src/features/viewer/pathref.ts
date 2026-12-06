// Path references an agent writes as INLINE CODE in a reply — `docs/log/65-drawio-viewer.md`,
// `console/src/lib/filemeta.ts:73`, `_act-parts/`. They are the coordinates a reader most
// wants to open, so MarkdownView turns the ones that actually EXIST into links.
//
// pathRefCandidate is the cheap pre-filter in front of that existence check: it decides
// whether a token is even worth asking the filesystem about. It is deliberately
// conservative, because every accepted token that is not a path costs a directory listing.
//
//   - one token, no whitespace — a shell line (`npm run build`) is not a path reference.
//   - no shell / expression punctuation — `rm -rf *.log`, `foo(bar)`, `--path=x` are
//     commands and code, not coordinates. `@` stays legal: worktree directories here are
//     named "agent-fleet@wip-sighxwi".
//   - path-SHAPED: it contains a "/" or ends in a file extension. A bare word (`develop`,
//     `main`) is a branch far more often than a file, and "is there a file called develop"
//     is not a question worth a request per mention.
//   - never a URL — those are wired as external links long before this runs.
//
// What it deliberately does NOT decide is whether the path exists, or WHICH file it names.
// Both are the Workspace agent's job (POST fs/resolve): the agent knows the working copy's
// real root, the read-only roots outside home, and the denylist, and it answers cwd-first /
// repository-root-second in one round trip. A candidate it can't place stays plain text, on
// the same contract as an unknown session slug: if it does not exist, do not link it.

import { isExternalUrl } from "../../lib/filemeta.ts";

const MAX_REF_LEN = 512;

// Characters that say "this is code or a command, not a filename". A real name may legally
// contain most of them, but in an agent's reply they mark a shell snippet or an expression
// far more often than a path — and a false accept costs a request, while a false reject
// only leaves the text as it is today.
const CODEY = /[\s"'`$;&|*?<>(){}[\]\\^=,!]/;

// A trailing extension: a dot, then a letter-led token. Letter-led on purpose — it keeps
// version strings ("1.2.3", "v0.14.2") out, which are the most common dotted non-paths.
const EXT_RE = /\.[A-Za-z][A-Za-z0-9_+-]{0,11}$/;

// A "…:12" / "…:12:3" line-column suffix — the coordinate an agent cites a source line
// with. Split off here: the agent resolves the path, the pane needs the line.
const LINE_SUFFIX = /:(\d+)(?::(\d+))?$/;

// `$AF_WORK_DIR` as the whole token or as the first segment — the exact name, not a prefix of
// a longer one (`$AF_WORK_DIRS`) and not `${AF_WORK_DIR}`. It is the session's throwaway
// directory, which only the session's own surface can name (see sessionWorkDir).
const WORK_DIR_PREFIX = /^\$AF_WORK_DIR(?=\/|:\d|$)/;

/**
 * sessionWorkDir is the home-relative form of a session's $AF_WORK_DIR (the Agent creates
 * ~/.af-work/<name> at launch, paths.SessionWorkDir), or "" for a name that cannot be one.
 */
export function sessionWorkDir(name: string | null | undefined): string {
  if (!name || name === "." || name === ".." || name.includes("/")) return "";
  return "~/.af-work/" + name;
}

export interface PathRef {
  /** The path to resolve: no line suffix, no trailing slash. */
  ref: string;
  line?: number;
  column?: number;
}

/**
 * pathRefCandidate returns the path reference a piece of inline code carries, or null when
 * the token is not worth resolving. A trailing "/" (a directory, as agents write them) is
 * dropped — fs paths carry none, and the resolver reports file vs directory anyway.
 * `workDir` (sessionWorkDir) is what a leading `$AF_WORK_DIR` expands to; the returned ref
 * already carries the expansion.
 */
export function pathRefCandidate(raw: string | null | undefined, workDir?: string): PathRef | null {
  let text = (raw ?? "").trim();
  if (!text || text.length > MAX_REF_LEN) return null;
  // The one variable an agent reply names a path with. Without a session to expand it against
  // the token stays plain code, like every other `$…`.
  const wd = text.match(WORK_DIR_PREFIX);
  if (wd) {
    if (!workDir) return null;
    text = workDir + text.slice(wd[0].length);
  }
  if (CODEY.test(text)) return null;
  if (isExternalUrl(text)) return null;

  const trimmed = text.replace(/\/+$/, "");
  // Nothing left to resolve: "/", "./", "..", "~" name a place, not a file.
  if (!trimmed || trimmed === "~" || /^[./]+$/.test(trimmed)) return null;

  const suffix = trimmed.match(LINE_SUFFIX);
  const ref = suffix ? trimmed.slice(0, -suffix[0].length) : trimmed;
  if (!ref || ref === "~" || /^[./]+$/.test(ref)) return null;
  // Path-shaped: it has a separator, ended in one (`_act-parts/` — how a directory is
  // written), or carries an extension.
  if (!ref.includes("/") && trimmed === text && !EXT_RE.test(ref)) return null;

  const line = suffix ? Number(suffix[1]) : 0;
  const column = suffix?.[2] ? Number(suffix[2]) : 0;
  return { ref, ...(line > 0 ? { line } : {}), ...(column > 0 ? { column } : {}) };
}

/**
 * fileUrlRef returns the absolute path a `file://` link names, or null when the href is not
 * one the Workspace could mean. An agent cites a file as `[a.md](file:///home/dev/…/a.md)`;
 * the URL itself can never be followed from the Console's origin, but its path is an
 * absolute path like any other, so the resolver (POST fs/resolve) can place it.
 *
 * Only an empty or `localhost` host counts — `file://other-host/x` names another machine's
 * file. Windows drive and UNC-style paths are not Workspace paths. The percent-encoding is
 * decoded (Japanese names arrive as %E6…); a line comes from `#L12` / `#L12C3` or an
 * UNESCAPED trailing `:12` — an escaped colon (`report%3A12`) is part of the file name. An
 * unescaped one may be a real name too (Node's pathToFileURL does not escape ":"), so `whole`
 * carries the path with the suffix still on it: the caller asks for that exact name first.
 */
export function fileUrlRef(href: string | null | undefined): (PathRef & { whole?: string }) | null {
  const raw = (href ?? "").trim();
  if (!/^file:/i.test(raw) || raw.length > MAX_REF_LEN * 3) return null;
  let u: URL;
  try {
    u = new URL(raw);
  } catch {
    return null;
  }
  if (u.host !== "" && u.host.toLowerCase() !== "localhost") return null;
  const frag = u.hash.match(/^#L(\d+)(?:C(\d+))?$/i);
  const encoded = u.pathname;
  const suffix = frag ? null : encoded.match(LINE_SUFFIX);
  const whole = decodePosixPath(encoded);
  const path = suffix ? decodePosixPath(encoded.slice(0, -suffix[0].length)) : whole;
  // The file-and-line reading can be unusable ("report :12" leaves a name ending in a space)
  // while the whole name is fine: then the whole name is the reference.
  if (!path) return whole ? { ref: whole } : null;
  const line = Number((frag ?? suffix)?.[1] ?? 0);
  const column = Number((frag ?? suffix)?.[2] ?? 0);
  return {
    ref: path,
    ...(Number.isSafeInteger(line) && line > 0 ? { line } : {}),
    ...(Number.isSafeInteger(column) && column > 0 ? { column } : {}),
    ...(suffix && whole ? { whole } : {}),
  };
}

// decodePosixPath turns a URL path into the absolute path it names, or null when it cannot be one
// the resolver would look up under the same name. The checks run AFTER the trailing slashes are
// dropped: the Agent trims Unicode White_Space (Go's TrimSpace, which includes U+0085 that a JS
// \s lacks), so a name ending in one would be resolved as a different, shorter one. A drive
// letter or a "//" start is not a POSIX path either.
function decodePosixPath(encoded: string): string | null {
  let path: string;
  try {
    path = decodeURIComponent(encoded);
  } catch {
    return null; // a literal "%" that is not valid encoding
  }
  path = path.replace(/\/+$/, "");
  if (/[\s\u0085]$/.test(path) || /^\/[A-Za-z]:(\/|$)/.test(path) || path.startsWith("//")) return null;
  if (!path.startsWith("/") || path.length > MAX_REF_LEN || path.includes("\0")) return null;
  return path;
}
