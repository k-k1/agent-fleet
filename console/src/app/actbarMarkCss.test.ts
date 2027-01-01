// The activity bar's sliding selection mark: one marker at a time, and no slide under reduced motion.
// jsdom applies no media queries, so the rules are read from the stylesheet itself.
import { describe, it, expect } from "vitest";
import { readFileSync } from "node:fs";

const css = readFileSync(new URL("./app.css", import.meta.url), "utf8").replace(/\/\*[\s\S]*?\*\//g, "");

/** Splits the sheet into the rules outside any @media and the body of each @media block. */
function split(source: string) {
  let top = "";
  const media: { query: string; body: string }[] = [];
  let i = 0;
  while (i < source.length) {
    const at = source.indexOf("@media", i);
    if (at < 0) break;
    top += source.slice(i, at);
    const open = source.indexOf("{", at);
    let depth = 1;
    let j = open + 1;
    for (; depth > 0; j++) depth += source[j] === "{" ? 1 : source[j] === "}" ? -1 : 0;
    media.push({ query: source.slice(at + 6, open).trim(), body: source.slice(open + 1, j - 1) });
    i = j;
  }
  return { top: top + source.slice(i), media };
}

const rules = (body: string) =>
  [...body.matchAll(/([^{}]+)\{([^{}]*)\}/g)].map((m) => ({ selector: m[1]!.trim(), decls: m[2]!.trim() }));
const { top, media } = split(css);
const inMedia = (query: string) => media.filter((m) => m.query === query).flatMap((m) => rules(m.body));
// useBarSwipe sets data-fits only while the scrub is live (phone or touch tablet, column fits).
const live = rules(top).filter((r) => r.selector.startsWith(".actbar[data-fits]"));

describe("activity-bar selection mark", () => {
  it("is off without data-fits, so the button keeps its own marker", () => {
    expect(rules(top).find((r) => r.selector === ".actbar-indicator")?.decls).toBe("display: none;");
    // Every rule that shows the mark or blanks the button is gated on data-fits.
    for (const r of rules(top)) {
      if (r.selector.includes(".actbar-indicator") && !r.selector.startsWith(".actbar[data-fits]")) expect(r.decls).toBe("display: none;");
    }
    expect(rules(top).find((r) => r.selector === ".actbar-btn.actbar-btn--active")?.decls).toContain("background: var(--actbar-active-bg)");
  });

  it("replaces the button's marker with the one mark on a column that is scrubbed, at any width", () => {
    const mark = live.find((r) => r.selector === ".actbar[data-fits] > .actbar-indicator:not([hidden])");
    expect(mark?.decls).toContain("display: block");
    expect(mark?.decls).toContain("border-left: 2px solid var(--actbar-accent)");
    expect(mark?.decls).toContain("background: var(--actbar-active-bg)");
    const button = live.find((r) => r.selector === ".actbar[data-fits] > .actbar-btn.actbar-btn--active");
    expect(button?.decls).toContain("border-left-color: transparent");
    expect(button?.decls).toContain("background: none");
  });

  it("slides only where motion is welcome", () => {
    const moving = (list: { selector: string; decls: string }[]) =>
      list.filter((r) => r.selector.includes(".actbar-indicator") && /transition|animation/.test(r.decls));
    expect(moving(inMedia("(prefers-reduced-motion: no-preference)"))).toHaveLength(1);
    expect(moving(rules(top))).toHaveLength(0);
    expect(moving(live)).toHaveLength(0);
  });
});
