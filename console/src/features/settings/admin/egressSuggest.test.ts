import { describe, it, expect } from "vitest";
import { entryCovers, suggestedEgressHosts } from "./egressSuggest.ts";

describe("suggestedEgressHosts", () => {
  it("suggests the storage host while Antigravity is enabled and nothing admits it", () => {
    expect(suggestedEgressHosts(new Set(["claude", "agy"]), ["github.com"])).toEqual(["storage.googleapis.com"]);
  });
  it("suggests nothing for other kinds, or with no answer from the Agent", () => {
    expect(suggestedEgressHosts(new Set(["claude", "codex"]), [])).toEqual([]);
    expect(suggestedEgressHosts(null, [])).toEqual([]);
  });
  it("stops once an entry admits the host, exactly or by suffix", () => {
    expect(suggestedEgressHosts(new Set(["agy"]), ["storage.googleapis.com"])).toEqual([]);
    expect(suggestedEgressHosts(new Set(["agy"]), [".googleapis.com"])).toEqual([]);
    expect(suggestedEgressHosts(new Set(["agy"]), ["www.googleapis.com", ".example.com"])).toEqual(["storage.googleapis.com"]);
  });
  it("does not read a bare name as a suffix", () => {
    expect(entryCovers("googleapis.com", "storage.googleapis.com")).toBe(false);
    expect(entryCovers("Storage.Googleapis.com", "storage.googleapis.com")).toBe(true);
  });
});
