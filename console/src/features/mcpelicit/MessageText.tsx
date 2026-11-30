import { useMemo, type ReactNode } from "react";
import { visible } from "./format.ts";

// The server's message on a confirmation card, with its inline emphasis drawn (#5554). Google
// writes "read **3 external items** from **someone@example.com**", and the asterisks shown raw
// bury the part that matters.
//
// The card is where a person approves what the server asks, so the server's text must reach the
// screen unchanged apart from the delimiters drawn here: **bold**, *italic*, ~~strikethrough~~
// and `code`, each opened and closed on one line. Nothing else is Markdown on this card: no
// escapes (a path like \\host\share keeps both backslashes), and fenced blocks, links, reference
// definitions and autolinks are kept whole as written, with nothing drawn inside. A * next to a
// slash or backslash is part of a path or glob (src/**/test/**), never a delimiter. Putting each
// drawn run's delimiters back gives exactly the message, which the tests pin (rebuild).
//
// A general Markdown lexer is deliberately not used: it rewrites escapes and code-span spaces,
// joins fenced code onto one line, and its URL rules can cost time quadratic in the length of a
// hostile message on every render. Everything here is linear apart from binary searches.

type Tag = "strong" | "em" | "del" | "code";
/** A drawn run with the delimiter it was written with, or the message's own text. */
export type InlineNode = string | { tag: Tag; delim: string; children: InlineNode[] };

const isSpace = (c: string | undefined) => c === undefined || /\s/u.test(c);
const isWord = (c: string | undefined) => c !== undefined && /[\p{L}\p{N}]/u.test(c);
const isPath = (c: string | undefined) => c === "/" || c === "\\";

const LINE_END = /\r\n|\r|\n/g;
const FENCE_OPEN = /^ {0,3}(`{3,}|~{3,})/;
// Spans kept whole within a line: inline and reference links and images, autolinks.
const LITERAL_SPAN = /!?\[[^\]\r\n]*\](?:\([^)\r\n]*\)|\[[^\]\r\n]*\])|<[A-Za-z][A-Za-z0-9+.-]*:[^\s<>]*>/g;
const REF_DEF = /^ {0,3}\[[^\]]*\]:/;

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

/** parseLine draws the runs of one line (without its line end) into `into`. */
function parseLine(line: string, into: InlineNode[]) {
  const n = line.length;
  // What may not hold a delimiter: 1 = kept whole as text, 2 = inside a code span. codeEnd maps
  // a code span's opening backtick to its closing one.
  const mask = new Uint8Array(n);
  const codeEnd = new Map<number, number>();
  if (REF_DEF.test(line)) {
    emit(into, line);
    return;
  }
  for (const m of line.matchAll(LITERAL_SPAN)) mask.fill(1, m.index!, m.index! + m[0].length);
  // Code spans: a single backtick to the next single backtick, outside the kept spans. A run of
  // two or more backticks is text.
  let open = -1;
  for (let i = 0; i < n; i++) {
    if (line[i] !== "`") continue;
    let run = i;
    while (run < n && line[run] === "`") run++;
    if (run - i > 1 || mask[i]) {
      i = run - 1;
      continue;
    }
    if (open < 0) open = i;
    else if (i > open + 1 && !mask.subarray(open, i).includes(1)) {
      codeEnd.set(open, i);
      mask.fill(2, open, i + 1);
      open = -1;
    } else open = i;
  }
  // A delimiter is never in a kept span or code, nor next to a path separator.
  const ok = (i: number, len: number) => !mask[i] && !mask[i + len - 1] && !isPath(line[i - 1]) && !isPath(line[i + len]);
  const pair = (d: string) => {
    const out: number[] = [];
    for (let i = line.indexOf(d); i >= 0; i = line.indexOf(d, i + 1)) if (ok(i, d.length) && !isSpace(line[i - 1])) out.push(i);
    return out;
  };
  const closers: Record<string, number[]> = { "**": pair("**"), "~~": pair("~~"), "*": [] };
  // A lone * closes italic only at a word's end: 2*3*4 and *.txt stay as written.
  for (let i = line.indexOf("*"); i >= 0; i = line.indexOf("*", i + 1)) {
    if (line[i - 1] !== "*" && line[i + 1] !== "*" && ok(i, 1) && !isSpace(line[i - 1]) && !isWord(line[i + 1])) closers["*"].push(i);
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
      const d = line.startsWith("**", i) ? "**" : line.startsWith("~~", i) ? "~~" : line[i] === "*" && !isWord(line[i - 1]) ? "*" : "";
      if (!d || !ok(i, d.length) || isSpace(line[i + d.length]) || (d === "*" && line[i + 1] === "*")) {
        i += d === "**" || d === "~~" ? 2 : 1;
        continue;
      }
      const c = firstAtLeast(closers[d], i + d.length + 1);
      if (c < 0 || c + d.length > to) {
        i += d.length;
        continue;
      }
      emit(out, line.slice(plain, i));
      const children: InlineNode[] = [];
      runs(i + d.length, c, children);
      out.push({ tag: d === "**" ? "strong" : d === "~~" ? "del" : "em", delim: d, children });
      i = c + d.length;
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
      if (f) {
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

/** MessageText is a server's message with its inline emphasis drawn and everything else as
 *  written. */
export function MessageText({ text }: { text: string }) {
  const nodes = useMemo(() => parseInline(text), [text]);
  return <>{draw(nodes, "m")}</>;
}
