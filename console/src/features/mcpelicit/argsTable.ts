// mcpelicit/argsTable — the call's arguments as a table, when a table can stand for them (#5451).
//
// What is approved is the exact JSON text the server will run (McpElicitation.arguments), so the
// table is only ever a reading aid next to it, and it is built only when it loses nothing:
// the text is one object, no member name is written twice (by any spelling), every argument is
// one the tool's own schema describes, and every value can be shown as it was sent. Anything
// else gives no table and the card opens with the JSON. A value is never translated, never
// summarised and never reformatted beyond what is spelled out here.
import { escapeHidden, visible } from "./format.ts";
import type { McpElicitation } from "./store.ts";

/** ArgRow is one argument: the schema's words for it and the value as sent. */
export interface ArgRow {
  name: string;
  title?: string;
  description?: string;
  /** The value as shown: a string as its characters (hidden ones marked), a number, true,
   *  false and null as written, a nested value as compact JSON with hidden characters escaped. */
  value: string;
  /** Whether the value is a string (shown as text) or another JSON value (shown as code). */
  text: boolean;
}

/** members splits the text of one JSON object into [raw name literal, raw value] pairs without
 *  parsing the values, so numbers and strings stay as written. null for anything that is not
 *  exactly one object. */
function members(src: string): Array<[string, string]> | null {
  let i = 0;
  const ws = () => {
    while (i < src.length && " \t\n\r".includes(src[i])) i++;
  };
  const str = (): string | null => {
    const start = i;
    if (src[i] !== '"') return null;
    for (i++; i < src.length; i++) {
      if (src[i] === "\\") i++;
      else if (src[i] === '"') return src.slice(start, ++i);
    }
    return null;
  };
  const value = (): string | null => {
    const start = i;
    if (src[i] === '"') return str();
    if (src[i] === "{" || src[i] === "[") {
      let depth = 0;
      for (; i < src.length; i++) {
        const c = src[i];
        if (c === '"') {
          if (str() === null) return null;
          i--;
        } else if (c === "{" || c === "[") depth++;
        else if (c === "}" || c === "]") {
          if (--depth === 0) return src.slice(start, ++i);
        }
      }
      return null;
    }
    while (i < src.length && !",}] \t\n\r".includes(src[i])) i++;
    const tok = src.slice(start, i);
    return /^(-?(0|[1-9]\d*)(\.\d+)?([eE][+-]?\d+)?|true|false|null)$/.test(tok) ? tok : null;
  };
  ws();
  if (src[i++] !== "{") return null;
  const out: Array<[string, string]> = [];
  ws();
  if (src[i] === "}") {
    i++;
  } else {
    for (;;) {
      ws();
      const k = str();
      if (k === null) return null;
      ws();
      if (src[i++] !== ":") return null;
      ws();
      const v = value();
      if (v === null) return null;
      out.push([k, v]);
      ws();
      if (src[i] === ",") {
        i++;
        continue;
      }
      if (src[i++] !== "}") return null;
      break;
    }
  }
  ws();
  return i === src.length ? out : null;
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

function show(raw: string): { value: string; text: boolean } | null {
  if (raw[0] === '"') {
    let s: unknown;
    try {
      s = JSON.parse(raw);
    } catch {
      return null;
    }
    if (typeof s !== "string" || (s as string & { isWellFormed?: () => boolean }).isWellFormed?.() === false) return null;
    // Nothing of an empty or blank string would show: it is shown as its literal.
    return s.trim() === "" ? { value: escapeHidden(raw), text: false } : { value: visible(s), text: true };
  }
  return { value: escapeHidden(compact(raw)), text: false };
}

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
    const v = show(rawValue);
    if (!v) return null;
    const p = params.get(name)!;
    rows.push({ name, title: p.title || undefined, description: p.description || undefined, ...v });
  }
  return rows.length ? rows : null;
}
