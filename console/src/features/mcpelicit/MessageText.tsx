import { useMemo, type ReactNode } from "react";
import { visible } from "./format.ts";

// The server's message on a confirmation card, with its inline emphasis drawn (#5554). Google
// writes "read **3 external items** from **someone@example.com**", and the asterisks shown raw
// bury the part that matters.
//
// The card is where a person approves what the server asks, so the server's text must reach the
// screen unchanged apart from the delimiters drawn here: **bold**, *italic*, ~~strikethrough~~
// and `code`. Nothing else is Markdown on this card: no escapes (a path like \\host\share keeps
// both backslashes), no links, images, HTML, fences or blocks, and no normalising of spaces or
// line ends. Removing the delimiters of the drawn runs from the message gives back exactly its
// text, which the tests pin. Every piece is a React text node with hidden characters marked, as
// elsewhere on the card.
//
// A general Markdown lexer is deliberately not used: it rewrites escapes and code-span spaces,
// joins fenced code onto one line, and its URL rules can cost time quadratic in the length of a
// hostile message on every render.

/** A drawn run, or the message's own text. */
export type InlineNode = string | { tag: "strong" | "em" | "del" | "code"; children: InlineNode[] };

const isSpace = (c: string | undefined) => c === undefined || /\s/u.test(c);
const isWord = (c: string | undefined) => c !== undefined && /[\p{L}\p{N}]/u.test(c);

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

/** parseInline splits s into its text and the drawn runs. Every closing delimiter a run could
 *  end on is listed once up front, so finding a run's end is a binary search, not a scan. */
export function parseInline(s: string): InlineNode[] {
  const pair = (d: string) => {
    const out: number[] = [];
    for (let i = s.indexOf(d); i >= 0; i = s.indexOf(d, i + 1)) if (!isSpace(s[i - 1])) out.push(i);
    return out;
  };
  const closers = {
    "**": pair("**"),
    "~~": pair("~~"),
    // A lone * closes italic only at a word's end: 2*3*4 and *.txt stay as written.
    "*": [...s.matchAll(/\*/g)]
      .map((m) => m.index!)
      .filter((i) => s[i - 1] !== "*" && s[i + 1] !== "*" && !isSpace(s[i - 1]) && !isWord(s[i + 1])),
  };

  const out: InlineNode[] = [];
  const emit = (into: InlineNode[], text: string) => {
    if (!text) return;
    const last = into.length - 1;
    if (typeof into[last] === "string") into[last] = (into[last] as string) + text;
    else into.push(text);
  };

  // Code spans first: a single backtick to the next single backtick on the same line. A run of
  // two or more backticks (a fence) is text, whole.
  const walk = (from: number, to: number, into: InlineNode[]) => {
    let i = from;
    let plain = from;
    const flush = (end: number) => {
      emphasis(plain, end, into);
      plain = end;
    };
    while (i < to) {
      if (s[i] !== "`") {
        i++;
        continue;
      }
      let run = i;
      while (run < to && s[run] === "`") run++;
      if (run - i > 1) {
        i = run;
        continue;
      }
      const end = s.indexOf("`", i + 1);
      const nl = s.indexOf("\n", i + 1);
      if (end < 0 || end >= to || end === i + 1 || s[end + 1] === "`" || (nl >= 0 && nl < end)) {
        i++;
        continue;
      }
      flush(i);
      into.push({ tag: "code", children: [s.slice(i + 1, end)] });
      i = end + 1;
      plain = i;
    }
    flush(to);
  };

  // Emphasis inside one stretch of text without code. A run opens on a delimiter followed by a
  // non-space and closes on the first listed closer inside the stretch, with something between.
  const emphasis = (from: number, to: number, into: InlineNode[]) => {
    let i = from;
    let plain = from;
    while (i < to) {
      const d = s.startsWith("**", i) ? "**" : s.startsWith("~~", i) ? "~~" : s[i] === "*" && !isWord(s[i - 1]) ? "*" : "";
      if (!d || isSpace(s[i + d.length]) || (d === "*" && s[i + 1] === "*")) {
        i += d === "**" || d === "~~" ? 2 : 1;
        continue;
      }
      const c = firstAtLeast(closers[d as keyof typeof closers], i + d.length + 1);
      if (c < 0 || c + d.length > to) {
        i += d.length;
        continue;
      }
      emit(into, s.slice(plain, i));
      const children: InlineNode[] = [];
      emphasis(i + d.length, c, children);
      into.push({ tag: d === "**" ? "strong" : d === "~~" ? "del" : "em", children });
      i = c + d.length;
      plain = i;
    }
    emit(into, s.slice(plain, to));
  };

  walk(0, s.length, out);
  return out;
}

/** plainText is the text the nodes show: the message without the drawn runs' delimiters. */
export function plainText(nodes: InlineNode[]): string {
  return nodes.map((n) => (typeof n === "string" ? n : plainText(n.children))).join("");
}

function draw(nodes: InlineNode[], key: string): ReactNode[] {
  return nodes.map((n, i) => {
    if (typeof n === "string") return visible(n);
    const k = `${key}.${i}`;
    const Tag = n.tag;
    return <Tag key={k}>{draw(n.children, k)}</Tag>;
  });
}

/** MessageText is a server's message with its inline emphasis drawn and everything else as
 *  written. */
export function MessageText({ text }: { text: string }) {
  const nodes = useMemo(() => parseInline(text), [text]);
  return <>{draw(nodes, "m")}</>;
}
