import { describe, expect, it } from "vitest";
import { matchesSearchText, parseSearchQuery } from "./searchQuery.ts";

describe("Console search terms", () => {
  it("requires each positive term and no excluded term, regardless of spacing or order", () => {
    const mixed = parseSearchQuery("　日本語  RELEASE\t-draft　-legacy ");
    expect(mixed).toEqual(parseSearchQuery("日本語 RELEASE -draft -legacy"));
    expect(matchesSearchText(mixed, "release for 日本語")).toBe(true);
    expect(matchesSearchText(mixed, "release for 日本語 LEGACY")).toBe(false);
    expect(matchesSearchText(mixed, "日本語")).toBe(false);
  });

  it("handles exclusion alone, a bare minus, literal leading hyphens and ticket keys", () => {
    expect(matchesSearchText(parseSearchQuery("-draft"), "published")).toBe(true);
    expect(matchesSearchText(parseSearchQuery("-draft"), "draft")).toBe(false);
    expect(parseSearchQuery(" -　 ")).toEqual([]);
    const literal = parseSearchQuery("\\-draft　PROJ-123");
    expect(matchesSearchText(literal, "PROJ-123 -draft")).toBe(true);
    expect(matchesSearchText(literal, "PROJ-123 draft")).toBe(false);
  });
});
