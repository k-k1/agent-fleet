// The top bar fits its window instead of scrolling the page sideways, and its popovers do not
// cover a wrapped second row (#7367, #7377). jsdom has no layout, so the rule text is checked;
// widths and popover positions were measured in headless Chromium.
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { describe, expect, it } from "vitest";

const read = (f: string) =>
  fs.readFileSync(path.join(path.dirname(fileURLToPath(import.meta.url)), f), "utf8").replace(/\/\*[\s\S]*?\*\//g, "");
const topbar = read("topbar.css");
const engines = read("../features/engines/engines.css");

/** Rules inside every `@media (<query>)` block, keyed by whitespace-collapsed selector. */
function mediaRules(query: string, css: string): Record<string, string> {
  const head = `@media (${query}) {`;
  const out: Record<string, string> = {};
  expect(css, head).toContain(head);
  for (let at = css.indexOf(head); at >= 0; at = css.indexOf(head, at + head.length)) {
    let depth = 1;
    let i = at + head.length;
    for (; depth > 0 && i < css.length; i++) depth += css[i] === "{" ? 1 : css[i] === "}" ? -1 : 0;
    for (const m of css.slice(at + head.length, i - 1).matchAll(/([^{}]+)\{([^{}]*)\}/g)) {
      const sel = m[1].trim().replace(/\s+/g, " ");
      out[sel] = (out[sel] ?? "") + m[2];
    }
  }
  return out;
}
const narrowRules = (px: number, css = topbar) => mediaRules(`max-width: ${px}px`, css);
const wideRules = (css = topbar) => mediaRules("min-width: 761px", css);

describe("top bar on a phone", () => {
  it("wraps the buttons instead of running past the screen", () => {
    const r = narrowRules(760);
    expect(r[".topbar-right"]).toMatch(/flex-wrap:\s*wrap;/);
  });

  // flex-shrink on both sides takes a sub-pixel off the button row and wraps it needlessly, and a
  // min-width of 0 lets the buttons be drawn over a labelled wordmark.
  it("sizes the left group to its narrowest and never shrinks it below that", () => {
    const r = narrowRules(760);
    expect(r[".topbar-left"]).toMatch(/flex:\s*1 0 auto;/);
    expect(r[".topbar-left"]).toMatch(/width:\s*min-content;/);
    expect(r[".topbar-left:has(> .brand-stacked)"]).not.toMatch(/min-width/);
    expect(r[".brand-stacked .brand-name"]).toMatch(/white-space:\s*nowrap;/);
  });

  // codicon.css makes every `.codicon[class*='codicon-']` inline-block, so the selector that
  // hides the account caret has to outrank it.
  it("hides the account button's caret with a selector that beats codicon.css", () => {
    const r = narrowRules(480);
    expect(r[".acct-btn .codicon.acct-caret"]).toMatch(/display:\s*none;/);
  });

  it("tightens the buttons so they fit 360px on one row", () => {
    const r = narrowRules(480);
    expect(r[".topbar-right"]).toMatch(/gap:\s*4px;/);
    expect(r[".topbar-right :is(.ui-btn.tts-status, .ui-btn.reload-toggle)"]).toMatch(/padding-inline:\s*4px;/);
    expect(narrowRules(480, engines)[".engine-pill-wrap .engine-pill"]).toMatch(/padding-inline:\s*4px;/);
  });
});

describe("top bar just above the phone breakpoint", () => {
  it("wraps the buttons and sizes the left group as on a phone", () => {
    const r = wideRules();
    expect(r[".topbar-right"]).toMatch(/flex-wrap:\s*wrap;/);
    expect(r[".topbar-left"]).toMatch(/flex:\s*1 0 auto;/);
    expect(r[".topbar-left"]).toMatch(/width:\s*min-content;/);
  });

  it("breaks the wordmark before Console, not inside the name", () => {
    const r = wideRules();
    expect(r[".brand-name"]).toMatch(/white-space:\s*nowrap;/);
    expect(r[".brand-sub"]).toMatch(/white-space:\s*normal;/);
  });

  // The account item's basis is what counts when the line is broken, so the email gives way
  // before a button moves to a second row.
  it("lets the account name ellipsise before wrapping", () => {
    const r = wideRules();
    const acct = r[".topbar-right > .acct:not(.appr)"];
    expect(acct).toMatch(/flex:\s*1 1 56px;/);
    expect(acct).toMatch(/min-width:\s*0;/);
    expect(acct).toMatch(/max-width:\s*max-content;/);
    expect(r[".topbar-right .acct-btn"]).toMatch(/max-width:\s*100%;/);
    expect(r[".topbar-right .acct-name"]).toMatch(/min-width:\s*0;/);
  });
});

describe("top bar popovers", () => {
  const wraps = ".topbar-right > :is(.notification-wrap, .appr)";

  it("hangs them below the whole bar on a phone", () => {
    const r = narrowRules(760);
    const e = narrowRules(760, engines);
    expect(r[".topbar"]).toMatch(/position:\s*relative;/);
    expect(r[wraps]).toMatch(/position:\s*static;/);
    expect(e[".engine-pill-wrap"]).toMatch(/position:\s*static;/);
    for (const body of [r[".notification-panel"], r[".appr-menu"], e[".engine-popover"]]) {
      expect(body).toMatch(/top:\s*calc\(100% \+ 1px\);/);
      expect(body).toMatch(/right:\s*8px;/);
      expect(body).toMatch(/max-height:[^;]*100% - /);
    }
  });

  // A fixed top cannot know how many rows the bar has.
  it("pins none of them to the viewport", () => {
    expect(topbar + engines).not.toMatch(/position:\s*fixed/);
  });

  it("hangs them below the whole bar above the breakpoint, right-aligned to their button", () => {
    const r = wideRules();
    const e = wideRules(engines);
    expect(r[".topbar"]).toMatch(/position:\s*relative;/);
    for (const wrap of [r[wraps], e[".engine-pill-wrap"]]) {
      expect(wrap).toMatch(/position:\s*static;/);
      expect(wrap).toMatch(/display:\s*flex;/);
      expect(wrap).toMatch(/justify-content:\s*flex-end;/);
    }
    for (const body of [
      r[`${wraps} > :is(.notification-panel, .appr-menu)`],
      e[".engine-popover"],
    ]) {
      expect(body).toMatch(/top:\s*calc\(100% \+ 1px\);/);
      expect(body).toMatch(/right:\s*auto;/);
      // A left of its own would override the static position and detach it from its button.
      expect(body).not.toMatch(/left:/);
    }
    expect(r[".topbar-right > .notification-wrap > .notification-panel"]).toMatch(/max-height:[^;]*100% - /);
    expect(r[".topbar-right > .appr > .appr-menu"]).toMatch(/max-height:[^;]*100% - /);
    expect(e[".engine-popover"]).toMatch(/max-height:[^;]*100% - /);
  });
});
