import { describe, it, expect } from "vitest";
import { hostsForKinds, suggestedEgressHosts } from "./egressSuggest.ts";
import type { EgressCheck } from "../mcp/egressCheck.ts";

const H = "storage.googleapis.com";
const check = (over: Partial<EgressCheck> = {}, v: Partial<{ allowed: boolean; proposed: boolean }> = {}): EgressCheck => ({
  configured: true,
  mode: "enforce",
  enforce: true,
  hosts: { [H]: { host: H, allowed: false, proposed: false, ...v } },
  ...over,
});

describe("suggestedEgressHosts", () => {
  it("suggests the storage host while Antigravity is enabled and the policy refuses it", () => {
    expect(suggestedEgressHosts(new Set(["claude", "agy"]), check())).toEqual([H]);
  });
  it("suggests nothing for other kinds", () => {
    expect(suggestedEgressHosts(new Set(["claude", "codex"]), check())).toEqual([]);
    expect(suggestedEgressHosts(null, check())).toEqual([]);
  });
  it("suggests nothing without the policy's own verdict", () => {
    expect(suggestedEgressHosts(new Set(["agy"]), null)).toEqual([]);
    expect(suggestedEgressHosts(new Set(["agy"]), check({ hosts: {} }))).toEqual([]);
  });
  it("suggests nothing where no gateway is wired, when the policy admits the host, or a request is pending", () => {
    expect(suggestedEgressHosts(new Set(["agy"]), check({ configured: false }))).toEqual([]);
    expect(suggestedEgressHosts(new Set(["agy"]), check({}, { allowed: true }))).toEqual([]);
    expect(suggestedEgressHosts(new Set(["agy"]), check({}, { proposed: true }))).toEqual([]);
  });
  it("names the hosts to ask the policy about", () => {
    expect(hostsForKinds(new Set(["agy", "claude"]))).toEqual([H]);
    expect(hostsForKinds(null)).toEqual([]);
  });
});
