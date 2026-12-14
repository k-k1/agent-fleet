// Option descriptions are never truncated: the card is the only place to read them before answering,
// and no tooltip backs them up. jsdom does no layout, so pin it in the CSS source.
import { describe, it, expect } from "vitest";
import { readFileSync } from "node:fs";
import path from "node:path";

const css = readFileSync(path.resolve(__dirname, "../features/mirror/parts/question.css"), "utf8").replace(
  /\/\*[\s\S]*?\*\//g,
  "",
);
// Innermost blocks only, so rules nested in a media query are seen too.
const rulesFor = (cls: string) =>
  [...css.matchAll(/([^{}]+)\{([^{}]*)\}/g)]
    .map((m) => ({ selector: m[1].trim(), body: m[2] }))
    .filter((r) => r.selector.includes(cls));
const rules = rulesFor(".mq-opt-desc");

describe("question card option description", () => {
  it("has no rule that clamps or clips it", () => {
    expect(rules.length).toBeGreaterThan(0);
    for (const r of rules) {
      expect(r.body, r.selector).not.toMatch(/line-clamp|overflow:\s*hidden|text-overflow|max-height|nowrap/);
    }
  });
  it.each([".mq-opt-desc", ".mq-opt-label"])("wraps long unbroken text in %s inside the option", (cls) => {
    expect(rulesFor(cls).some((r) => /overflow-wrap:\s*anywhere/.test(r.body))).toBe(true);
  });
});
