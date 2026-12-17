import { describe, expect, it } from "vitest";
import { savedBindingGone, type LiveKindAccess } from "../../agents/launchAccess.ts";
import { savedModelFits, savedModelRule } from "./savedDefault.ts";

const bedrock: LiveKindAccess = { kind: "claude", routes: ["bedrock"] };
const saved = { route: "bedrock", connection: "p@us-east-1" };

describe("savedModelRule", () => {
  it("asks claude for a Bedrock model id, and opencode for its amazon-bedrock models", () => {
    const rule = savedModelRule("claude", bedrock, saved, true);
    expect(rule).toEqual({ type: "bedrock-id", profileId: "p" });
    expect(savedModelFits(rule, "opus")).toBe(false);
    expect(savedModelFits(rule, "")).toBe(false);
    const oc = savedModelRule("opencode", { ...bedrock, kind: "opencode" }, saved, true);
    expect(savedModelFits(oc, "")).toBe(false);
    expect(savedModelFits(oc, "openai/x")).toBe(false);
    expect(savedModelFits(oc, "amazon-bedrock/x")).toBe(true);
  });

  it("asks nothing without a restriction, for another route or for a route the policy removed", () => {
    expect(savedModelRule("claude", bedrock, saved, false)).toBeNull();
    expect(savedModelRule("claude", { kind: "claude", routes: ["anthropic-api"] }, { route: "anthropic-api" }, true)).toBeNull();
    expect(savedModelRule("claude", { kind: "claude", routes: [] }, saved, true)).toBeNull();
  });
});

describe("savedBindingGone", () => {
  const held = { profileIds: ["p"], lcppBinding: "b1" };
  const lcpp = (connection?: string) => ({ route: "member-llamacpp", connection });
  it("judges the profile and the llama.cpp binding, and nothing unknown", () => {
    expect(savedBindingGone(saved, held)).toBe(false);
    expect(savedBindingGone({ route: "bedrock", connection: "q@us-east-1" }, held)).toBe(true);
    expect(savedBindingGone(lcpp("b1"), held)).toBe(false);
    expect(savedBindingGone(lcpp("b2"), held)).toBe(true);
    expect(savedBindingGone(lcpp(), held)).toBe(true);
    expect(savedBindingGone(lcpp("b2"), { profileIds: null, lcppBinding: null })).toBe(false);
  });
});
