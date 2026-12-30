import { afterEach, describe, expect, it } from "vitest";
import { setLocale, t } from "../../../lib/i18n/index.ts";
import { SETTINGS_ITEMS, SETTINGS_SECTIONS } from "../items/index.ts";
import type { ItemText } from "../items/types.ts";
import { foldText, queryWords } from "./normalize.ts";
import { searchSettings, type Offered } from "./search.ts";

const ALL: Offered = { section: () => true, item: () => true };
const ids = (query: string, offered = ALL) => searchSettings(query, offered).map((h) => (h.kind === "page" ? `page:${h.section.key}` : h.item.id));

afterEach(() => setLocale("ja"));

describe("foldText", () => {
  it("ignores width, case and kana", () => {
    expect(foldText("ＡＷＳ　Ｓｓｏ")).toBe("aws sso");
    expect(foldText("ﾌｫﾝﾄ")).toBe(foldText("フォント"));
    expect(foldText("ふぉんと")).toBe(foldText("フォント"));
    expect(foldText("ｶﾞﾒﾝ")).toBe(foldText("がめん"));
  });

  it("splits words at either width of space", () => {
    expect(queryWords(" 文字　サイズ ")).toEqual(["文字", "サイズ"]);
    expect(queryWords("　 ")).toEqual([]);
  });
});

describe("searchSettings", () => {
  it("finds nothing for a blank query", () => {
    expect(ids("")).toEqual([]);
    expect(ids("  　")).toEqual([]);
  });

  it("finds by label, page name and search words in either language, whatever the display language", () => {
    for (const locale of ["ja", "en"]) {
      setLocale(locale);
      expect(ids("テーマ")).toContain("display.theme");
      expect(ids("theme")).toContain("display.theme");
      // A page by its name, and an item by the name of its page.
      expect(ids("読み上げ")[0]).toBe("page:tts");
      expect(ids("Image generation")[0]).toBe("page:imagegen");
      expect(ids("Display wrap")).toContain("display.wrap");
      expect(ids("表示 折り返し")).toContain("display.wrap");
      // Search words only.
      expect(ids("dark mode")).toContain("display.theme");
      expect(ids("ダークモード")).toContain("display.theme");
    }
  });

  it("counts width, case and kana as the same", () => {
    expect(ids("ＴＨＥＭＥ")).toEqual(ids("theme"));
    expect(ids("てーま")).toEqual(ids("テーマ"));
    expect(ids("ﾃｰﾏ")).toEqual(ids("テーマ"));
  });

  it("asks for every word", () => {
    const both = ids("font terminal");
    expect(both).toContain("display.terminal-font");
    expect(both).not.toContain("display.viewer-font");
    expect(ids("font　ターミナル")).toEqual(both);
    expect(ids("font zzzz")).toEqual([]);
  });

  it("finds the new place by a former name", () => {
    expect(ids("model credentials")[0]).toBe("page:credentials");
    expect(ids("agent connections")).toContain("page:credentials");
    for (const [vendor, kind] of [["anthropic", "claude"], ["openai", "codex"], ["google", "agy"], ["xai", "grok"], ["meta", "muse"]]) {
      expect(ids(vendor)).toContain(`credentials.${kind}`);
      expect(ids(vendor)).toContain(`agents.${kind}.enabled`);
    }
  });

  it("finds every item of the list by its own label", () => {
    const name = (x: ItemText) => (typeof x === "string" ? t(x) : x.name);
    for (const locale of ["ja", "en"]) {
      setLocale(locale);
      const lost = SETTINGS_ITEMS.filter((i) => !ids(name(i.label)).includes(i.page ? `page:${i.section}` : i.id));
      expect(lost.map((i) => i.id)).toEqual([]);
    }
  });

  it("shows no two results under the same words", () => {
    const name = (x: ItemText | undefined) => (x === undefined ? "" : typeof x === "string" ? t(x) : x.name);
    for (const locale of ["ja", "en"]) {
      setLocale(locale);
      const shown = SETTINGS_ITEMS.filter((i) => !i.page).map((i) => [i.section, name(i.under), name(i.label)].join(" | "));
      expect(shown.filter((x, n) => shown.indexOf(x) !== n)).toEqual([]);
    }
  });

  it("finds a page once, not beside the item that stands for it", () => {
    for (const i of SETTINGS_ITEMS.filter((x) => x.page)) {
      const found = ids(t(SETTINGS_SECTIONS.find((s) => s.key === i.section)!.label));
      expect(found.filter((x) => x === `page:${i.section}`)).toHaveLength(1);
      expect(found).not.toContain(i.id);
    }
  });

  it("leaves out what is not offered", () => {
    expect(ids("テーマ", { section: (k) => k !== "display", item: () => true }).filter((x) => x === "page:display" || x.startsWith("display."))).toEqual([]);
    const some = ids("テーマ", { section: () => true, item: (i) => i.id !== "display.theme" });
    expect(some).not.toContain("display.theme");
    expect(some).toContain("display.session-theme");
  });
});
