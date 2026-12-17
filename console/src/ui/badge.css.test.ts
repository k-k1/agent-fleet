import { describe, it, expect } from "vitest";
import { readdirSync, readFileSync } from "node:fs";
import path from "node:path";
import { safetyBadgeClass } from "../features/sessions/cleanupGroups.ts";

const strip = (s: string) => s.replace(/\/\*[\s\S]*?\*\//g, "");
const ui = strip(readFileSync(path.resolve(__dirname, "ui.css"), "utf8"));
const sessions = strip(readFileSync(path.resolve(__dirname, "../features/sessions/sessions.css"), "utf8"));
const rule = (css: string, sel: string): string => {
  const m = css.match(new RegExp("(?:^|\\})\\s*" + sel.replace(/[.]/g, "\\.") + "\\s*\\{([^}]*)\\}"));
  if (!m) throw new Error("no rule " + sel);
  return m[1]!.replace(/\s+/g, " ").trim();
};

// The cleanup badges moved onto .ui-badge with no visual change: pin the values they had.
describe(".ui-badge primitive", () => {
  it("keeps the size, padding, radius and tint of the old clean badges", () => {
    const r = rule(ui, ".ui-badge");
    expect(r).toContain("font-size: var(--fs-10)");
    expect(r).toContain("padding: 1px 6px");
    expect(r).toContain("border-radius: 9px");
    expect(r).toContain("white-space: nowrap");
    expect(r).toContain("color: var(--badge)");
    expect(r).toContain("background: color-mix(in srgb, var(--badge) var(--badge-mix), transparent)");
    expect(r).toContain("--badge: var(--muted)");
    expect(r).toContain("--badge-mix: 14%");
  });
  it("tones tint 16% with the colours the old rules used", () => {
    expect(rule(ui, ".ui-badge-ok")).toBe("--badge: var(--ok); --badge-mix: 16%;");
    expect(rule(ui, ".ui-badge-warn")).toBe("--badge: var(--warn); --badge-mix: 16%;");
    expect(rule(ui, ".ui-badge-accent")).toBe("--badge: var(--accent, var(--ok)); --badge-mix: 16%;");
  });
  it("font-size tokens keep their literal values", () => {
    expect(rule(ui, ":root")).toContain("--fs-10: 10px");
    expect(rule(ui, ":root")).toContain("--fs-11: 11px");
    expect(rule(ui, ":root")).toContain("--fs-12: 12px");
    expect(rule(ui, ":root")).toContain("--fs-13: 13px");
  });
  it("the reason badge keeps flex:none and the cleanup call sites use the primitive", () => {
    expect(rule(sessions, ".clean-reason-badge")).toBe("flex: none;");
    for (const f of ["CleanupModal.tsx", "WorktreeOutputSection.tsx"]) {
      const src = readFileSync(path.resolve(__dirname, "../features/sessions", f), "utf8");
      expect(src).toContain("safetyBadgeClass(");
      expect(src).not.toContain("clean-badge");
    }
    const modal = readFileSync(path.resolve(__dirname, "../features/sessions/CleanupModal.tsx"), "utf8");
    expect(modal.match(/ui-badge clean-reason-badge/g)?.length).toBe(2);
    expect(safetyBadgeClass("keep")).toBe("ui-badge");
  });
});

describe(".ui-chip primitive", () => {
  it("keeps the size, padding, radius and colours of the old .igen-chip", () => {
    const r = rule(ui, ".ui-chip");
    expect(r).toContain("font-size: var(--fs-11)");
    expect(r).toContain("font: inherit");
    expect(r).toContain("color: var(--fg)");
    expect(r).toContain("cursor: pointer");
    expect(r).toContain("padding: 1px 7px");
    expect(r).toContain("border-radius: 10px");
    expect(r).toContain("border: 1px solid var(--border)");
    expect(r).toContain("background: var(--chip-bg, transparent)");
    expect(rule(ui, ".ui-chip:hover")).toBe("border-color: var(--accent, var(--fg));");
  });
  it("every igen-chip call site also carries ui-chip", () => {
    for (const f of ["GenerateForm.tsx", "StudioAgent.tsx"]) {
      const src = readFileSync(path.resolve(__dirname, "../features/imagegen/parts", f), "utf8");
      expect(src.match(/igen-chip(?![-\w])/g)?.length).toBe(src.match(/ui-chip igen-chip(?![-\w])/g)?.length);
    }
  });
});

describe(".usage-chip on .ui-chip", () => {
  const usage = strip(readFileSync(path.resolve(__dirname, "../features/usage/usage.css"), "utf8"));
  it("keeps the look the standalone .usage-chip had", () => {
    const r = rule(usage, ".usage-chips .usage-chip");
    expect(r).toContain("border-color: var(--btn-border)");
    expect(r).toContain("border-radius: 999px");
    expect(r).toContain("background: var(--sel-bg)");
    expect(r).toContain("font-size: var(--fs-12)");
    expect(r).toContain("padding: 2px 8px");
    expect(r).toContain("gap: 5px");
    expect(rule(usage, ".usage-chips .usage-chip:hover")).toBe("border-color: var(--btn-border);");
  });
  it("the call site carries ui-chip and no px font-size literal of 10..13 is left", () => {
    const src = readFileSync(path.resolve(__dirname, "../features/usage/UsageView.tsx"), "utf8");
    expect(src).toContain('className="ui-chip usage-chip"');
    expect(usage).not.toMatch(/font-size:\s*1[0-3]px/);
  });
});

describe("badges and chips moved onto the primitives (#4785)", () => {
  const read = (rel: string) => readFileSync(path.resolve(__dirname, rel), "utf8");
  const repos = strip(read("../features/repos/repos.css"));
  const files = strip(read("../features/files/files.css"));
  const sched = strip(read("../features/schedules/schedules.css"));
  it("repo-chip keeps only layout and sets the tone through --badge", () => {
    expect(rule(repos, ".repo-chip")).toBe("display: inline-flex; align-items: center; gap: 3px;");
    expect(rule(repos, ".repo-chip.dirty")).toContain("--badge: var(--warn)");
    expect(rule(repos, ".repo-chip.integration.repo-chip--contained")).toContain("--badge: var(--ok)");
    expect(rule(repos, ".repo-chip.ab.ff")).toContain("--badge: var(--ok)");
    expect(rule(repos, ".repo-chip.ab.diverged")).toContain("--badge: var(--warn)");
  });
  it("every repo-chip / chg-badge / sched-badge call site also carries ui-badge", () => {
    for (const [f, cls] of [
      ["../features/repos/RepoRow.tsx", "repo-chip"],
      ["../features/overview/SessionCard.tsx", "repo-chip"],
      ["../features/scm/SourceControlView.tsx", "repo-chip"],
      ["../features/mirror/FileChangeStrip.tsx", "chg-badge"],
      ["../features/project/FilesChanges.tsx", "chg-badge"],
      ["../features/schedules/SchedulesSection.tsx", "sched-badge"],
      ["../features/home/GlanceSection.tsx", "glance-badge"],
    ] as const) {
      const src = read(f);
      const all = src.match(new RegExp(`${cls}(?![-\\w])`, "g"))?.length ?? 0;
      const withPrimitive = src.match(new RegExp(`ui-badge[\\w -]* ?${cls}(?![-\\w])`, "g"))?.length ?? 0;
      expect(all, f).toBeGreaterThan(0);
      expect(withPrimitive, f).toBe(all);
    }
  });
  it("chg-badge tones and the sched badge keep colour out of their own rules", () => {
    expect(rule(files, ".chg-badge.st-del")).toBe("--badge: var(--del); --badge-mix: 16%;");
    expect(rule(files, ".chg-badge")).toBe("flex: none; margin-right: 2px;");
    expect(rule(sched, ".sched-badge")).not.toContain("color");
    expect(rule(sched, ".sched-badge")).not.toContain("font-size");
    expect(rule(sched, ".sched-badge")).not.toContain("padding");
    expect(read("../features/schedules/SchedulesSection.tsx")).toContain("ui-badge ui-badge-warn sched-badge");
  });
  it("inbox chips ride .ui-chip", () => {
    expect(read("../features/inbox/InboxModal.tsx")).toContain('className="ui-chip inbox-chip"');
  });
});

describe(".ui-card primitive", () => {
  it("keeps the border, radius and default fill of the old inbox card", () => {
    const r = rule(ui, ".ui-card");
    expect(r).toContain("border: 1px solid var(--border)");
    expect(r).toContain("border-radius: 8px");
    expect(r).toContain("background: var(--card-bg, var(--panel))");
  });
  it("usage cards keep their panel2 fill through --card-bg", () => {
    const usage = strip(readFileSync(path.resolve(__dirname, "../features/usage/usage.css"), "utf8"));
    expect(rule(usage, ".usage-card")).toContain("--card-bg: var(--panel2)");
  });
  it("every inbox-card and usage-card call site also carries ui-card", () => {
    const sites: [string, string, number][] = [
      ["../features/inbox/InboxModal.tsx", "inbox-card", 2],
      ["../features/usage/UsageView.tsx", "usage-card", 5],
    ];
    for (const [f, cls, n] of sites) {
      const src = readFileSync(path.resolve(__dirname, f), "utf8");
      const all = src.match(new RegExp(`(?<![-\\w])${cls}(?![-\\w])`, "g"))?.length;
      const withPrimitive = src.match(new RegExp(`ui-card ${cls}(?![-\\w])`, "g"))?.length;
      expect(all).toBe(n);
      expect(withPrimitive).toBe(n);
    }
  });
});


// Selector parsing for the specificity test: top level means outside (), [] and strings.
const splitTop = (s: string, sep: string): string[] => {
  const out: string[] = [];
  let depth = 0, quote = "", cur = "";
  for (let i = 0; i < s.length; i++) {
    const ch = s[i]!;
    if (ch === "\\") { cur += ch + (s[i + 1] ?? ""); i++; continue; }
    if (quote) { if (ch === quote) quote = ""; }
    else if (ch === '"' || ch === "'") quote = ch;
    else if (ch === "(" || ch === "[") depth++;
    else if (ch === ")" || ch === "]") depth--;
    else if (depth === 0 && sep.includes(ch)) { out.push(cur); cur = ""; continue; }
    cur += ch;
  }
  out.push(cur);
  return out;
};
// Compounds of a complex selector, split at top-level combinators.
const splitCompounds = (s: string): string[] => splitTop(s, " \t\n\r>+~").filter((c) => c.trim() !== "");
// A CSS identifier: name characters and backslash escapes (hex with its trailing space, or one char).
const IDENT = String.raw`(?:[\w-]|\\(?:[0-9a-fA-F]{1,6}[ \t\n]?|[^\n]))+`;
const identAt = (c: string, i: number): number => new RegExp("^" + IDENT).exec(c.slice(i))?.[0].length ?? 0;
// Index just past the bracket group opening at c[i], skipping quoted strings and escapes.
const groupEnd = (c: string, i: number): number => {
  let depth = 0, quote = "";
  for (let j = i; j < c.length; j++) {
    const ch = c[j]!;
    if (ch === "\\") j++;
    else if (quote) { if (ch === quote) quote = ""; }
    else if (ch === '"' || ch === "'") quote = ch;
    else if (ch === "(" || ch === "[") depth++;
    else if ((ch === ")" || ch === "]") && --depth === 0) return j + 1;
  }
  return c.length;
};
// Whether the element a selector matches is a card: a card class on its last compound, alone or
// inside :is()/:where(); what sits in :not(), :has(), attributes or earlier compounds is not it.
const targetsCard = (selector: string, own: RegExp): boolean => {
  const c = (splitCompounds(selector).pop() ?? "").trim();
  for (let i = 0; i < c.length; ) {
    const ch = c[i]!;
    if (ch === "[") i = groupEnd(c, i);
    else if (ch === ":") {
      const colons = c[i + 1] === ":" ? 2 : 1;
      const m = [c.slice(i, i + colons + identAt(c, i + colons)), c.slice(i + colons, i + colons + identAt(c, i + colons))];
      i += m[0]!.length;
      if (c[i] === "(") {
        const end = groupEnd(c, i);
        if (["is", "where", "matches"].includes(m[1]!.toLowerCase()) && splitTop(c.slice(i + 1, end - 1), ",").some((a) => targetsCard(a, own))) return true;
        i = end;
      }
    } else {
      const n = c[i] === "." ? identAt(c, i + 1) : 0;
      const token = c.slice(i, i + 1 + n);
      // An escaped name is never one of the plain card class names, whatever it contains.
      if (n && !token.includes("\\") && own.test(token)) return true;
      i += n ? 1 + n : 1;
    }
  }
  return false;
};
const maxSpec = (a: number[], b: number[]): number[] => {
  for (let i = 0; i < 3; i++) if (a[i]! !== b[i]!) return a[i]! > b[i]! ? a : b;
  return a;
};
// [ids, classes, elements]: :where() weighs nothing, :is()/:not()/:has() weigh their heaviest
// argument, other pseudo-classes and attributes weigh a class, ::pseudo-elements an element.
const specificity = (selector: string): number[] => {
  const t = [0, 0, 0];
  for (const compound of splitCompounds(selector)) {
    let i = 0;
    const c = compound.trim();
    const add = (k: number, n = 1) => { t[k]! += n; };
    while (i < c.length) {
      const ch = c[i]!;
      if (ch === "#") { add(0); i += 1 + identAt(c, i + 1); }
      else if (ch === ".") { add(1); i += 1 + identAt(c, i + 1); }
      else if (ch === "[") { add(1); i = groupEnd(c, i); }
      else if (ch === ":") {
        const pseudoElement = c[i + 1] === ":";
        i += pseudoElement ? 2 : 1;
        const name = c.slice(i, i + identAt(c, i));
        i += name.length;
        let arg: string | null = null;
        if (c[i] === "(") {
          const end = groupEnd(c, i);
          arg = c.slice(i + 1, end - 1);
          i = end;
        }
        const lower = name.toLowerCase();
        if (pseudoElement) add(2);
        else if (lower === "where") { /* weighs nothing */ }
        else if (arg !== null && ["is", "not", "has", "matches"].includes(lower)) {
          const heaviest = splitTop(arg, ",").map(specificity).reduce(maxSpec, [0, 0, 0]);
          for (let k = 0; k < 3; k++) t[k]! += heaviest[k]!;
        } else add(1);
      }
      else if (ch === "*") i++;
      else if (/[a-z]/i.test(ch)) { add(2); i += identAt(c, i); }
      else i++;
    }
  }
  return t;
};

describe("feature cards on .ui-card (#4785)", () => {
  const read = (rel: string) => readFileSync(path.resolve(__dirname, rel), "utf8");
  // [stylesheet, class, --card-bg fill (null = the panel default), call-site file, call sites]
  const cards: [string, string, string | null, string, number][] = [
    ["../features/overview/overview.css", "ovw-card", null, "../features/overview/WorkCard.tsx", 1],
    ["../features/overview/overview.css", "ovw-card", null, "../features/overview/SessionCard.tsx", 1],
    ["../features/gallery/gallery.css", "gal-card", "--bar", "../features/gallery/GalleryView.tsx", 3],
    ["../features/settings/admin/admin.css", "tenant-card", "--panel2", "../features/settings/admin/adminTenants.tsx", 1],
    ["../features/settings/tenant/tenant.css", "member-card", "--bg", "../features/settings/tenant/tenantMembers.tsx", 1],
    ["../features/mirror/parts/marks.css", "tmark-card", null, "../features/mirror/transcript/MarkLayer.tsx", 1],
  ];
  it("leaves border, radius and fill to the primitive and keeps each fill through --card-bg", () => {
    for (const [sheet, cls, fill] of cards) {
      // The first rule for the bare class is the base one; anything it declares here would be
      // overridden by ui.css wherever ui.css comes later in the bundle.
      const r = rule(strip(read(sheet)), "." + cls);
      expect(r, cls).not.toMatch(/(^|; )(border|border-radius|background)\s*:/);
      if (fill) expect(r, cls).toContain(`--card-bg: var(${fill})`);
      else expect(r, cls).not.toContain("--card-bg");
    }
  });
  // ui.css comes after a sheet imported through a component, so a state rule that only ties with
  // .ui-card (one class) would silently lose its border or fill there.
  it("paints the cards' states with more than one class, whatever the import order", () => {
    const paints = /(^|;)\s*(border(-(top|right|bottom|left))?(-(color|style|width))?|border-radius|background(-color)?)\s*:/;
    // Classes a card carries for a state; `--x` modifiers are matched without being listed.
    const states: Record<string, string[]> = {
      "ovw-card": ["ovw-wcard", "ovw-card-hover", "ovw-card-lineage"],
      "gal-card": ["gal-new"],
      "member-card": ["attn"],
    };
    let checked = 0;
    for (const [sheet, cls] of cards) {
      const own = new RegExp(`\\.(${[cls, ...(states[cls] ?? [])].join("|")})(?!\\w|-(?!-))`);
      for (const [, selectors, body] of strip(read(sheet)).matchAll(/([^{}]+)\{([^{}]*)\}/g)) {
        if (!paints.test(body!.trim())) continue;
        for (const selector of splitTop(selectors!, ",").map((x) => x.trim())) {
          // Which element the rule matches is read off the last compound as written: a card
          // class inside :where() still matches the card.
          if (!targetsCard(selector, own)) continue;
          checked++;
          // Has to beat .ui-card's one class, not tie with it.
          const [ids, classes, elements] = specificity(selector);
          expect(ids > 0 || classes > 1 || (classes === 1 && elements > 0), `${sheet}: ${selector}`).toBe(true);
        }
      }
    }
    expect(checked).toBeGreaterThan(10);
  });
  it("reads selector weight and subject the way a browser does", () => {
    // Positive controls: spellings that must be rejected, and ones that must pass.
    const weighs = (s: string) => specificity(s).join(",");
    expect(weighs(":where( .gal-card ):hover")).toBe("0,1,0");
    expect(weighs(":is(.gal-card, .gal-new):where(:hover)")).toBe("0,1,0");
    expect(weighs(".a.b")).toBe("0,2,0");
    expect(weighs("div.a")).toBe("0,1,1");
    expect(weighs(":where(.a) .b:not(.c, .d.e)")).toBe("0,3,0");
    expect(weighs(".a:where(:hover, .x)")).toBe("0,1,0");
    expect(splitCompounds(":where( .gal-card ) > .x:hover").pop()).toBe(".x:hover");
    expect(splitCompounds(".a :where( .b )").pop()).toBe(":where( .b )");
    // Quoted ] and ) are attribute text, not syntax.
    expect(weighs(':where(.gal-card):is([data-label="]#marker"])')).toBe("0,1,0");
    expect(weighs(':where(.gal-card):is([data-label=") .other"])')).toBe("0,1,0");
    // An escaped character belongs to the name: `.foo\\.bar` is one class.
    expect(weighs(":where(.gal-card):is(.foo\\.bar)")).toBe("0,1,0");
    expect(weighs(".a\\31 23.b")).toBe("0,2,0");
    expect(targetsCard(".foo\\.gal-card", /\.gal-card(?![\w-])/)).toBe(false);
    // Only a card class that applies to the matched element makes the rule a card rule.
    const card = /\.gal-card(?![\w-])/;
    expect(targetsCard(":where(.gal-card .child):hover", card)).toBe(false);
    expect(targetsCard(":where(.wrapper:has(.gal-card)):hover", card)).toBe(false);
    expect(targetsCard(".x:not(.gal-card)", card)).toBe(false);
    expect(targetsCard('[data-a=".gal-card"]', card)).toBe(false);
    expect(targetsCard(".gal-card .child", card)).toBe(false);
    expect(targetsCard(":where( .gal-card ):hover", card)).toBe(true);
    expect(targetsCard(":is(.a, .gal-card):where(:hover)", card)).toBe(true);
    expect(targetsCard(".x > .gal-card:hover", card)).toBe(true);
    expect(splitTop(":is(.a, .b), .c", ",")).toEqual([":is(.a, .b)", " .c"]);
  });
  it("every call site also carries ui-card", () => {
    for (const [, cls, , file, n] of cards) {
      // A call site is the class opening a string literal, alone or after other classes.
      const src = read(file);
      const sites = src.match(new RegExp(`"(?:[\\w-]+ )*${cls}(?=[ "])`, "g")) ?? [];
      expect(sites.length, file).toBe(n);
      // SessionCard builds its class through stateClass(), so the primitive is the literal before it.
      if (file.endsWith("SessionCard.tsx")) expect(src).toMatch(/"ui-card " \+\s*stateClass\("ovw-card"/);
      // Whole class names: "ui-card-x" or "x-ui-card" would not get the primitive's rule.
      else for (const s of sites) expect(s.slice(1).split(" "), file).toContain("ui-card");
    }
  });
});

describe("font-size tokens across the stylesheets (#4785)", () => {
  const src = path.resolve(__dirname, "..");
  const sheets = readdirSync(src, { recursive: true, encoding: "utf8" })
    .filter((f) => f.endsWith(".css"))
    .map((f) => [f.replaceAll(path.sep, "/"), strip(readFileSync(path.join(src, f), "utf8"))] as const);
  it("only names tokens that ui.css defines", () => {
    const used = sheets.flatMap(([, css]) => [...css.matchAll(/var\((--fs-[\w-]+)/g)].map((m) => m[1]!));
    expect(used.length).toBeGreaterThan(500);
    const defined = new Set([...rule(ui, ":root").matchAll(/(--fs-[\w-]+):/g)].map((m) => m[1]!));
    expect(used.filter((t) => !defined.has(t))).toEqual([]);
  });
  // A literal that has a token is rejected wherever it sits in the value, so a `font:` shorthand
  // and a var() fallback count too.
  const literals = (css: string) =>
    [...css.matchAll(/(?<![-\w])font(?:-size)?\s*:[^;{}]*/gi)]
      .map((m) => m[0].trim())
      // In the shorthand, what follows "/" is the line height, not a size.
      .filter((d) => {
        const sizes = /^font\s*:/i.test(d) ? d.replace(/\/\s*(?:[\w-]*\((?:[^()]|\([^()]*\))*\)|[\w.%]+)/g, "") : d;
        return /(?<![\w.])1[0-3](?:\.0+)?px/i.test(sizes);
      });
  it("has no 10-13px font-size literal in any sheet", () => {
    // Positive and negative controls: an empty result must not come from a matcher that sees nothing.
    expect(literals("a{font-size:12px} b{ font: 11px/1.4 var(--mono) } c{font-size: var(--x, 13px)}").length).toBe(3);
    expect(literals("a{font-size: 12.5px} b{font-size: 110px} c{font-size: 9px} d{--fs-10: 10px}")).toEqual([]);
    expect(literals("a{font: 14px/12px var(--mono)} b{font: var(--fs-12) / var(--lh, 12px) var(--mono)} c{font: 9px/calc(10px + 2px) x}")).toEqual([]);
    expect(literals("a{font: var(--x, 12px)/1.4 var(--mono)} b{font: 700 13px/12px x}").length).toBe(2);
    expect(sheets.flatMap(([f, css]) => literals(css).map((d) => `${f}: ${d}`))).toEqual([]);
  });
});
