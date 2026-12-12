import { describe, expect, it } from "vitest";
import { changeKinds, featuredEntry } from "./mcpFeaturedWire.ts";
import type { FeaturedChange, FeaturedRemote } from "./mcpFeaturedWire.ts";

const fr = (extra: Partial<FeaturedRemote> = {}): FeaturedRemote => ({
  name: "a", version: "1", remoteIndex: 0, url: "https://a.example/mcp", tier: "first-party", listedBy: {}, ...extra,
});

describe("featuredEntry", () => {
  const remote = { index: 0, url: "https://a.example/mcp", badge: { kind: "official" }, hidden: false, addable: true, hasVariables: false } as never;
  it("makes a read remote the catalog's entry with that one remote", () => {
    expect(featuredEntry({ name: "a", version: "1", remoteIndex: 0, title: "A", status: "deprecated", official: true, remote })).toEqual({
      name: "a", version: "1", title: "A", status: "deprecated", official: true, remotes: [remote],
    });
  });
  it("keeps the registry the backend read from: another registry is never official", () => {
    expect(featuredEntry({ name: "a", version: "1", remoteIndex: 0, official: false, remote })?.official).toBe(false);
    expect(featuredEntry({ name: "a", version: "1", remoteIndex: 0, remote })?.official).toBe(false);
  });
  it("leaves out what could not be read now or is over the bounds", () => {
    expect(featuredEntry({ name: "a", version: "1", remoteIndex: 0, unavailable: true })).toBeNull();
    expect(featuredEntry({ name: "a", version: "1", remoteIndex: 0, overBound: true, remote })).toBeNull();
    expect(featuredEntry({ name: "a", version: "1", remoteIndex: 0 })).toBeNull();
  });
});

describe("changeKinds", () => {
  const c = (extra: Partial<FeaturedChange>): FeaturedChange => ({ before: fr(), after: fr(), ...extra });
  it("lists what changed in a fixed order", () => {
    expect(changeKinds(c({ position: true, issuerHost: true, relativeTo: true, tier: true, url: true, version: true }))).toEqual([
      "version", "url", "tier", "relative", "issuer", "position",
    ]);
  });
  it("says an unproven address equality, never as no change", () => {
    expect(changeKinds(c({ urlMayHaveChanged: true }))).toEqual(["url_maybe"]);
    expect(changeKinds(c({ url: true, urlMayHaveChanged: true }))).toEqual(["url"]);
  });
});
