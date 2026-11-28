// mcpelicit/argsTable — the call's arguments as a table, when a table can stand for them (#5451).
//
// What is approved is the exact JSON text the server will run (McpElicitation.arguments), so the
// table is only ever a reading aid next to it, and it is built only when it loses nothing:
// the text is one object, no member name is written twice (by any spelling), every argument is
// one the tool's own schema describes, and every value can be shown as it was sent. Anything
// else gives no table and the card opens with the JSON. A value is never translated, never
// summarised and never reformatted beyond what is spelled out here.
import { escapeHidden } from "./format.ts";
import type { McpElicitation } from "./store.ts";

/** ArgRow is one argument: the schema's words for it and the value as sent. */
export interface ArgRow {
  name: string;
  title?: string;
  description?: string;
  /** The value as the JSON text spelled it (a string with its quotes and escapes), without
   *  white space outside strings, hidden characters escaped. */
  value: string;
  /** The argument's name as the JSON text spelled it (a quoted literal, hidden characters
   *  escaped): the exact key, shown when the name alone could be read as another. */
  key: string;
}

const WS = " \t\n\r";
const NUMBER = /^-?(0|[1-9]\d*)(\.\d+)?([eE][+-]?\d+)?$/;

/** valueEnd is the index just past the JSON value at src[i], or -1 when what is there is not
 *  strict JSON or has an object that names a member twice (by any spelling) at any depth. */
// Deeper than this is no table (the JSON shows): the reader recurses, and a legal but absurdly
// nested value must not be able to exhaust the stack of the render that calls it.
const MAX_DEPTH = 64;

function valueEnd(src: string, i: number, depth = 0): number {
  if (depth > MAX_DEPTH) return -1;
  const c = src[i];
  if (c === '"') {
    const e = stringEnd(src, i);
    return e < 0 || validString(src.slice(i, e)) === null ? -1 : e;
  }
  if (c === "{") return objectEnd(src, i, null, depth + 1);
  if (c === "[") {
    let j = skip(src, i + 1);
    if (src[j] === "]") return j + 1;
    for (;;) {
      j = valueEnd(src, skip(src, j), depth + 1);
      if (j < 0) return -1;
      j = skip(src, j);
      if (src[j] === ",") {
        j++;
        continue;
      }
      return src[j] === "]" ? j + 1 : -1;
    }
  }
  let j = i;
  while (j < src.length && !",}] \t\n\r".includes(src[j])) j++;
  const tok = src.slice(i, j);
  return NUMBER.test(tok) || tok === "true" || tok === "false" || tok === "null" ? j : -1;
}

const skip = (src: string, i: number) => {
  while (i < src.length && WS.includes(src[i])) i++;
  return i;
};

function stringEnd(src: string, i: number): number {
  for (let j = i + 1; j < src.length; j++) {
    if (src[j] === "\\") j++;
    else if (src[j] === '"') return j + 1;
  }
  return -1;
}

/** validString is the decoded string for a literal, or null when it is not valid JSON or holds a
 *  lone surrogate (it could not be shown as sent). */
function validString(lit: string): string | null {
  try {
    const s: unknown = JSON.parse(lit);
    return typeof s === "string" && (s as string & { isWellFormed?: () => boolean }).isWellFormed?.() !== false ? s : null;
  } catch {
    return null;
  }
}

/** objectEnd is the index past the object at src[i] (see valueEnd). `into`, when given, receives
 *  the object's members as [raw name literal, raw value]. */
function objectEnd(src: string, i: number, into: Array<[string, string]> | null, depth = 0): number {
  const names = new Set<string>();
  let j = skip(src, i + 1);
  if (src[j] === "}") return j + 1;
  for (;;) {
    j = skip(src, j);
    const ks = j;
    const ke = stringEnd(src, j);
    const name = src[j] === '"' && ke > 0 ? validString(src.slice(j, ke)) : null;
    if (name === null || names.has(name)) return -1;
    names.add(name);
    j = skip(src, ke);
    if (src[j++] !== ":") return -1;
    j = skip(src, j);
    const ve = valueEnd(src, j, depth);
    if (ve < 0) return -1;
    into?.push([src.slice(ks, ke), src.slice(j, ve)]);
    j = skip(src, ve);
    if (src[j] === ",") {
      j++;
      continue;
    }
    return src[j] === "}" ? j + 1 : -1;
  }
}

/** members is the top-level members of the object text, or null for anything that is not exactly
 *  one strict JSON object (a name written twice anywhere in it included). */
function members(src: string): Array<[string, string]> | null {
  const i = skip(src, 0);
  if (src[i] !== "{") return null;
  const out: Array<[string, string]> = [];
  const e = objectEnd(src, i, out);
  return e > 0 && skip(src, e) === src.length ? out : null;
}

/** compact is raw JSON without the white space outside its strings. */
function compact(raw: string): string {
  let out = "";
  let inString = false;
  let escaped = false;
  for (const c of raw) {
    if (inString) {
      out += c;
      if (escaped) escaped = false;
      else if (c === "\\") escaped = true;
      else if (c === '"') inString = false;
    } else if (c === '"') {
      inString = true;
      out += c;
    } else if (!" \t\n\r".includes(c)) out += c;
  }
  return out;
}

/** show is a value as the table writes it: the raw JSON literal (a string keeps its quotes and
 *  escapes, so "null" and null, or a string with a control character and one without, never
 *  read alike), without white space outside strings, with hidden characters escaped. */
const show = (raw: string) => escapeHidden(compact(raw));

/** argTable is the table for e's arguments, or null when there is none to show faithfully (no
 *  schema, no arguments, text that is not one plain object, a name written twice, an argument
 *  the schema does not describe, a value that cannot be shown as sent). */
export function argTable(e: Pick<McpElicitation, "arguments" | "toolParams">): ArgRow[] | null {
  if (typeof e.arguments !== "string" || !e.toolParams) return null;
  const ms = members(e.arguments);
  if (!ms) return null;
  const params = new Map(e.toolParams.map((p) => [p.name, p]));
  const seen = new Set<string>();
  const rows: ArgRow[] = [];
  for (const [rawName, rawValue] of ms) {
    let name: unknown;
    try {
      name = JSON.parse(rawName);
    } catch {
      return null;
    }
    if (typeof name !== "string" || seen.has(name) || !params.has(name)) return null;
    seen.add(name);
    const p = params.get(name)!;
    rows.push({ name, title: p.title || undefined, description: p.description || undefined, value: show(rawValue), key: escapeHidden(rawName) });
  }
  return rows.length ? rows : null;
}
