import { useMemo, type ReactNode } from "react";
import { visible } from "./format.ts";

// The server's message on a confirmation card, with its **bold** and `code` drawn (#5554).
// Google writes "read **3 external items** from **someone@example.com**", and the asterisks
// shown raw bury the part that matters.
//
// The card is where a person approves what the server asks, so the server's text must reach the
// screen unchanged apart from the delimiters drawn here. Only bold and code are drawn, each
// opened and closed on one line; putting the delimiters back gives exactly the message, which
// the tests pin (rebuild). Everything else stays as written:
//   - no escapes (a path like \\host\share keeps both backslashes), no italic or strikethrough
//     (a lone * or ~ is too often a glob, a filter or part of a URL: *.pdf,*.docx);
//   - a line with a URL, explicit link or image syntax, an autolink or a reference definition is
//     shown whole, as written: its characters cannot be told from emphasis reliably, and a lost
//     character there changes what is read (a shortcut reference [x] alone is not recognised);
//   - a ** next to a file extension (**.pdf) is part of a filter;
//   - fenced blocks are shown whole;
//   - ** is a delimiter only where its outer side is not an ASCII letter or digit (2**10 stays)
//     and not a path separator (src/**/test/** stays). Unlike CommonMark, punctuation next to it
//     does not matter, so Japanese bold needs no spaces: あ**「強調」**です.
//
// A Markdown library is deliberately not used: it rewrites escapes and code-span spaces, joins
// fenced code onto one line, and its rules can cost quadratic time on a hostile message. This is
// linear apart from binary searches.

type Tag = "strong" | "code";
/** A drawn run with the delimiter it was written with, or the message's own text. */
export type InlineNode = string | { tag: Tag; delim: string; children: InlineNode[] };

const isSpace = (c: string | undefined) => c === undefined || /\s/u.test(c);
// What may not touch a ** on its outer side: an ASCII word character or a path separator.
const isOuterBlock = (c: string | undefined) => c !== undefined && /[A-Za-z0-9_/\\*]/.test(c);

const LINE_END = /\r\n|\r|\n/g;
const FENCE_OPEN = /^ {0,3}(`{3,}|~{3,})/;
// Explicit link or image syntax, an autolink, or a reference definition on the line (a URL is
// found by its "://", hasURL).
const LINKISH = /\]\(|\]\[|<[A-Za-z][A-Za-z0-9+.-]*:|^ {0,3}\[[^\]]*\]:/;

/** hasURL finds "://" after a scheme character (a letter, digit, +, . or -). Looking for the "://" first keeps a long line
 *  of identifiers linear. */
function hasURL(line: string): boolean {
  for (let i = line.indexOf("://"); i >= 0; i = line.indexOf("://", i + 1)) if (/[A-Za-z0-9+.-]/.test(line[i - 1] ?? "")) return true;
  return false;
}
// A ** next to a file extension (報告**.pdf, **.xlsx) is part of a filter, not a delimiter.
const isExtension = (line: string, i: number) => line[i] === "." && /[A-Za-z0-9]/.test(line[i + 1] ?? "");

/** firstAtLeast is the first position in sorted ps that is >= from, or -1. */
function firstAtLeast(ps: number[], from: number): number {
  let lo = 0;
  let hi = ps.length;
  while (lo < hi) {
    const mid = (lo + hi) >> 1;
    if (ps[mid] < from) lo = mid + 1;
    else hi = mid;
  }
  return lo < ps.length ? ps[lo] : -1;
}

function emit(into: InlineNode[], text: string) {
  if (!text) return;
  const last = into.length - 1;
  if (typeof into[last] === "string") into[last] = (into[last] as string) + text;
  else into.push(text);
}

/** parseLine draws the bold and code of one line (without its line end) into `into`. */
function parseLine(line: string, into: InlineNode[]) {
  if (LINKISH.test(line) || hasURL(line)) {
    emit(into, line);
    return;
  }
  const n = line.length;
  // Code spans, paired left to right in one pass: a single backtick to the next single
  // backtick. A run of two or more backticks is text.
  const inCode = new Uint8Array(n);
  const codeEnd = new Map<number, number>();
  let open = -1;
  for (let i = 0; i < n; i++) {
    if (line[i] !== "`") continue;
    let run = i;
    while (run < n && line[run] === "`") run++;
    if (run - i > 1) {
      i = run - 1;
      continue;
    }
    if (open < 0 || i === open + 1) open = i;
    else {
      codeEnd.set(open, i);
      inCode.fill(1, open, i + 1);
      open = -1;
    }
  }
  const closers: number[] = [];
  for (let i = line.indexOf("**"); i >= 0; i = line.indexOf("**", i + 1)) {
    if (!inCode[i] && !inCode[i + 1] && !isSpace(line[i - 1]) && line[i - 1] !== "*" && !isOuterBlock(line[i + 2]) && !isExtension(line, i + 2)) closers.push(i);
  }

  const runs = (from: number, to: number, out: InlineNode[]) => {
    let i = from;
    let plain = from;
    while (i < to) {
      const end = codeEnd.get(i);
      if (end !== undefined && end < to) {
        emit(out, line.slice(plain, i));
        out.push({ tag: "code", delim: "`", children: [line.slice(i + 1, end)] });
        i = end + 1;
        plain = i;
        continue;
      }
      if (!line.startsWith("**", i) || inCode[i] || isOuterBlock(line[i - 1]) || isSpace(line[i + 2]) || line[i + 2] === "*" || isExtension(line, i + 2)) {
        i++;
        continue;
      }
      const c = firstAtLeast(closers, i + 3);
      if (c < 0 || c + 2 > to) {
        i += 2;
        continue;
      }
      emit(out, line.slice(plain, i));
      const children: InlineNode[] = [];
      runs(i + 2, c, children);
      out.push({ tag: "strong", delim: "**", children });
      i = c + 2;
      plain = i;
    }
    emit(out, line.slice(plain, to));
  };
  runs(0, n, into);
}

/** parseInline splits s into its text and the drawn runs, line by line; fenced blocks stay whole. */
export function parseInline(s: string): InlineNode[] {
  const out: InlineNode[] = [];
  let fence = "";
  let at = 0;
  const ends = [...s.matchAll(LINE_END)];
  for (let k = 0; k <= ends.length; k++) {
    const stop = k < ends.length ? ends[k].index! : s.length;
    const sep = k < ends.length ? ends[k][0] : "";
    const line = s.slice(at, stop);
    if (fence) {
      emit(out, line + sep);
      if (new RegExp(`^ {0,3}${fence[0] === "`" ? "`" : "~"}{${fence.length},}\\s*$`).test(line)) fence = "";
    } else {
      const f = FENCE_OPEN.exec(line);
      // A backtick fence's opening line has no other backtick (```x``` is inline code).
      if (f && !(f[1][0] === "`" && line.indexOf("`", f[0].length) >= 0)) {
        fence = f[1];
        emit(out, line + sep);
      } else {
        parseLine(line, out);
        emit(out, sep);
      }
    }
    at = stop + sep.length;
  }
  return out;
}

/** rebuild is the message the nodes were parsed from: every drawn run with its delimiters back. */
export function rebuild(nodes: InlineNode[]): string {
  return nodes.map((x) => (typeof x === "string" ? x : x.delim + rebuild(x.children) + x.delim)).join("");
}

function draw(nodes: InlineNode[], key: string): ReactNode[] {
  return nodes.map((x, i) => {
    if (typeof x === "string") return visible(x);
    const k = `${key}.${i}`;
    const T = x.tag;
    return <T key={k}>{draw(x.children, k)}</T>;
  });
}

/** MessageText is a server's message with its bold and code drawn and everything else as
 *  written. */
export function MessageText({ text }: { text: string }) {
  const nodes = useMemo(() => parseInline(text), [text]);
  return <>{draw(nodes, "m")}</>;
}
