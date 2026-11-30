// Guard: every <input> Chrome fills (text/search/url/number/password/email/tel or no type) and every
// <textarea> must opt out of browser autofill, otherwise Chrome may pop the saved e-mail/address or
// password list over it. Spread NO_AUTOFILL (src/ui/noAutofill.ts), or set `autoComplete` to a real
// field type on the user's own personal data ("name", "email", "username"). "off" is no opt-out.
import fs from "node:fs";
import path from "node:path";
import { describe, expect, it } from "vitest";
import { NO_AUTOFILL } from "./noAutofill.ts";

// Intentional exceptions: "<file>:<nth control in that file>" with the reason. Keep empty unless
// a control really wants autofill.
const ALLOW: Record<string, string> = {};

function files(dir: string, out: string[] = []): string[] {
  for (const e of fs.readdirSync(dir, { withFileTypes: true })) {
    const p = path.join(dir, e.name);
    if (e.isDirectory()) files(p, out);
    else if (/\.tsx$/.test(e.name) && !/\.test\./.test(e.name)) out.push(p);
  }
  return out;
}

type Attr = { name: string; value: string | null };
type Tag = { kind: string; line: number; attrs: Attr[]; spreads: string[] };

// Skips a balanced {…} expression starting at `i` (src[i] === "{"), honouring strings and template
// literals, and returns the index after the closing brace.
function skipBraces(src: string, i: number): number {
  let depth = 0;
  let q: string | null = null;
  for (; i < src.length; i++) {
    const c = src[i];
    if (q) {
      if (c === "\\") i++;
      else if (c === q) q = null;
      continue;
    }
    if (c === '"' || c === "'" || c === "`") q = c;
    else if (c === "{") depth++;
    else if (c === "}" && --depth === 0) return i + 1;
  }
  return i;
}

// Parses every <input>/<textarea> opening tag into real attributes and spreads, so that text inside
// a value (placeholder="autoComplete", data-type="checkbox") is never mistaken for an attribute.
export function parseControls(src: string): Tag[] {
  const res: Tag[] = [];
  const re = /<(input|textarea)(?=[\s/>])/g;
  let m: RegExpExecArray | null;
  while ((m = re.exec(src))) {
    let i = m.index + m[0].length;
    const attrs: Attr[] = [];
    const spreads: string[] = [];
    for (; i < src.length; ) {
      while (/\s/.test(src[i])) i++;
      if (src.startsWith("//", i)) {
        i = src.indexOf("\n", i);
        continue;
      }
      if (src.startsWith("/*", i)) {
        i = src.indexOf("*/", i) + 2;
        continue;
      }
      if (src[i] === ">" || (src[i] === "/" && src[i + 1] === ">")) break;
      if (src[i] === "{") {
        const e = skipBraces(src, i);
        spreads.push(src.slice(i + 1, e - 1).replace(/^\s*\.\.\./, "").trim());
        i = e;
        continue;
      }
      const n = /^[\w:-]+/.exec(src.slice(i));
      if (!n) break;
      i += n[0].length;
      let value: string | null = null;
      if (src[i] === "=") {
        i++;
        if (src[i] === '"' || src[i] === "'") {
          const e = src.indexOf(src[i], i + 1);
          value = src.slice(i + 1, e);
          i = e + 1;
        } else if (src[i] === "{") {
          const e = skipBraces(src, i);
          value = "{" + src.slice(i + 1, e - 1).trim() + "}";
          i = e;
        }
      }
      attrs.push({ name: n[0], value });
    }
    res.push({ kind: m[1], line: src.slice(0, m.index).split("\n").length, attrs, spreads });
  }
  return res;
}

// The literal value of a string attribute, also when written as {"…"}; null for an expression.
const literal = (v: string): string | null =>
  /^\{\s*["']([\w-]+)["']\s*\}$/.exec(v)?.[1] ?? (v.startsWith("{") ? null : v);

// Input types Chrome's autofill or password manager offers suggestions on. date, file, range,
// checkbox and radio get none.
const AUTOFILLED = new Set(["text", "search", "url", "number", "password", "email", "tel"]);

// autoComplete values that keep autofill on purpose: fields holding the user's own name, e-mail or
// login name.
const PERSONAL = new Set(["name", "email", "username"]);

function takesAutofill(t: Tag): boolean {
  if (t.kind === "textarea") return true;
  const ty = t.attrs.find((a) => a.name === "type")?.value;
  if (ty == null) return true;
  const lit = literal(ty);
  // A dynamic type can render as text, so it counts as text.
  return lit === null || AUTOFILLED.has(lit);
}

export function needsOptOut(t: Tag): boolean {
  if (!takesAutofill(t)) return false;
  if (t.spreads.includes("NO_AUTOFILL")) return false;
  const ac = t.attrs.find((a) => a.name === "autoComplete")?.value;
  // "off" does not stop Chrome's address autofill (see noAutofill.ts), and "new-password" opens the
  // strong-password popup, so only the user's own personal-data types count. A dynamic value is
  // trusted.
  if (ac == null) return true;
  const lit = literal(ac);
  return lit !== null && !PERSONAL.has(lit);
}

const first = (src: string) => parseControls(src)[0];

it("NO_AUTOFILL is not a value Chrome ignores or recognises", () => {
  const v = NO_AUTOFILL.autoComplete as string;
  expect(["off", "on", "new-password", "current-password"]).not.toContain(v.toLowerCase());
});

describe("autofill opt-out guard", () => {
  it("detects an unmarked control and accepts a marked one", () => {
    expect(needsOptOut(first("<input value={a} onChange={(e) => f(e)} />"))).toBe(true);
    expect(needsOptOut(first("<textarea rows={2}>"))).toBe(true);
    expect(needsOptOut(first('<input type="search" />'))).toBe(true);
    expect(needsOptOut(first("<input {...NO_AUTOFILL} />"))).toBe(false);
    expect(needsOptOut(first('<input autoComplete="email" />'))).toBe(false);
    expect(needsOptOut(first('<input type="password" autoComplete="new-password" />'))).toBe(true);
    expect(needsOptOut(first('<input type="checkbox" />'))).toBe(false);
    expect(needsOptOut(first('<input type={"radio"} />'))).toBe(false);
    expect(needsOptOut(first('<input autoComplete="off" />'))).toBe(true);
    expect(needsOptOut(first('<textarea autoComplete={"off"} />'))).toBe(true);
    expect(needsOptOut(first('<input type="password" autoComplete="off" />'))).toBe(true);
    expect(needsOptOut(first('<input type="password" />'))).toBe(true);
    expect(needsOptOut(first('<input type="number" />'))).toBe(true);
    expect(needsOptOut(first('<input type="date" />'))).toBe(false);
    expect(needsOptOut(first('<input type="file" />'))).toBe(false);
  });

  it("is not fooled by text inside attribute values or dynamic types", () => {
    expect(needsOptOut(first('<input placeholder="autoComplete" />'))).toBe(true);
    expect(needsOptOut(first('<input placeholder="NO_AUTOFILL" />'))).toBe(true);
    expect(needsOptOut(first('<input data-type="checkbox" />'))).toBe(true);
    expect(needsOptOut(first("<input type={kind} />"))).toBe(true);
    expect(needsOptOut(first("<input {...rest} />"))).toBe(true);
    expect(needsOptOut(first("<input title={`a > b`} onChange={(e) => g(e)} />"))).toBe(true);
    expect(needsOptOut(first("<input\n  // it's a note\n  type=\"checkbox\" />"))).toBe(false);
    expect(parseControls("<input a={1} />\n<textarea />").map((t) => t.kind)).toEqual(["input", "textarea"]);
  });

  it("keeps real autofill on personal-data fields", () => {
    // Exact number of controls per file whose autoComplete is the given literal. Putting any one
    // of them back on NO_AUTOFILL lowers its count, so each field is pinned on its own.
    const want: Record<string, Record<string, number>> = {
      "src/features/settings/connect/GitTab.tsx": { username: 1, name: 2, email: 3 },
      "src/features/scm/ChangesView.tsx": { name: 1, email: 1 },
      "src/features/settings/tenant/tenantMembers.tsx": { email: 1 },
      "src/features/settings/workspace/GcpTab.tsx": { email: 1 },
      "src/features/settings/connect/TrackerTab.tsx": { email: 1 },
    };
    for (const [f, counts] of Object.entries(want)) {
      const got: Record<string, number> = {};
      for (const c of parseControls(fs.readFileSync(f, "utf8"))) {
        const v = c.attrs.find((a) => a.name === "autoComplete")?.value;
        if (v && counts[v] !== undefined) got[v] = (got[v] ?? 0) + 1;
      }
      expect({ f, got }).toEqual({ f, got: counts });
    }
  });

  it("has no unmarked autofillable control in console/src", () => {
    const bad: string[] = [];
    for (const f of files("src")) {
      const src = fs.readFileSync(f, "utf8");
      parseControls(src).forEach((t, n) => {
        if (needsOptOut(t) && !ALLOW[`${f}:${n}`]) bad.push(`${f}:${t.line}`);
      });
    }
    expect(bad).toEqual([]);
  });
});
