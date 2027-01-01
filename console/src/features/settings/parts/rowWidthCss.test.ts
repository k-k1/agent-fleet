// A settings row puts its control under the label when the two do not fit side by side, by the room
// the page has (#7603). jsdom has no layout, so the rule text is checked here; the widths are
// measured in headless Chromium by scripts/settings-widths/check.mjs.
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { describe, expect, it } from "vitest";

const HERE = path.dirname(fileURLToPath(import.meta.url));
const read = (f: string) => fs.readFileSync(path.join(HERE, f), "utf8").replace(/\/\*[\s\S]*?\*\//g, "");

/** The declarations of every rule with exactly this selector, and the at-rule each one stands in. */
function rules(css: string, selector: string): { at: string; body: string }[] {
  const out: { at: string; body: string }[] = [];
  const open: string[] = [];
  for (const m of css.matchAll(/([^{}]*)([{}])/g)) {
    if (m[2] === "{") open.push(m[1].trim().replace(/\s+/g, " "));
    else if (open.pop() === selector) out.push({ at: open.join(" "), body: m[1] });
  }
  return out;
}

const controls = read("controls.css");
const common = read("common.css");

describe("settings rows", () => {
  it.each([
    [".ds-row", controls],
    [".ps-row", controls],
  ])("%s wraps, at every width of the window", (selector, css) => {
    const found = rules(css, selector);
    expect(found.some((r) => r.at === "" && /flex-wrap:\s*wrap/.test(r.body))).toBe(true);
    // The window says nothing about the room: the rail takes its share from 761px up.
    expect(found.filter((r) => r.at.includes("@media"))).toEqual([]);
  });

  it("asks for a readable width for the label, so a wide control goes below instead of crushing it", () => {
    const label = rules(common, ".ps-label");
    expect(label).toHaveLength(1);
    expect(Number(label[0].body.match(/flex:\s*1 1 (\d+)px/)?.[1])).toBeGreaterThanOrEqual(120);
  });
});

describe("the tables of Toolchains", () => {
  it("fold by the width of their own box", () => {
    const css = read("../workspace/workspace.css");
    expect(rules(css, ".tool-ver-box")[0].body).toMatch(/container:\s*toolver \/ inline-size/);
    expect(rules(css, ".tool-ver tr").some((r) => r.at.startsWith("@container toolver"))).toBe(true);
  });
});
