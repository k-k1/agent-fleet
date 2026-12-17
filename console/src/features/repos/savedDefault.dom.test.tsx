import { afterEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { savedBindingGone, type LiveKindAccess } from "../../agents/launchAccess.ts";
import { savedModelFits, savedModelRule, useHeldBindings } from "./savedDefault.ts";

let answers: Record<string, unknown> = {};
vi.mock("../../core/api/client.ts", () => ({
  apiJSON: async () => ({}),
  api: async (path: string) => {
    if (answers[path] instanceof Error) throw answers[path];
    return answers[path];
  },
}));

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
  it("calls a Bedrock default the Agent cannot parse gone, profiles read or not", () => {
    const unread = { profileIds: null, lcppBinding: null };
    for (const connection of [undefined, "", "p", "@us-east-1"]) {
      expect(savedBindingGone({ route: "bedrock", connection }, unread)).toBe(true);
      expect(savedModelRule("claude", bedrock, { route: "bedrock", connection }, true)).toBeNull();
    }
  });

  it("judges the profile and the llama.cpp binding, and nothing unknown", () => {
    expect(savedBindingGone(saved, held)).toBe(false);
    expect(savedBindingGone({ route: "bedrock", connection: "q@us-east-1" }, held)).toBe(true);
    expect(savedBindingGone(lcpp("b1"), held)).toBe(false);
    expect(savedBindingGone(lcpp("b2"), held)).toBe(true);
    expect(savedBindingGone(lcpp(), held)).toBe(true);
    expect(savedBindingGone(lcpp("b2"), { profileIds: null, lcppBinding: null })).toBe(false);
  });
});

describe("useHeldBindings", () => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  let root: Root;
  let seen: ReturnType<typeof useHeldBindings>;
  function Probe({ routes, identity }: { routes: string[]; identity: string }) {
    seen = useHeldBindings(routes, identity);
    return null;
  }
  const show = async (routes: string[], identity = "a") => {
    await act(async () => root.render(<Probe routes={routes} identity={identity} />));
  };
  const read = async (connections: unknown) => {
    answers = { "api/connections": connections };
    root = createRoot(document.createElement("div"));
    await show(["member-llamacpp"]);
    return seen.lcppBinding;
  };
  afterEach(() => act(() => root.unmount()));

  it("reads a disconnected llama.cpp as none held", async () => {
    expect(await read({ lcpp: { connected: false } })).toBe("");
  });
  it("leaves a connection with no binding unknown", async () => {
    expect(await read({ lcpp: { connected: true } })).toBeNull();
  });
  it("leaves a failed read unknown", async () => {
    expect(await read(new Error("502"))).toBeNull();
  });
  it("hands out no answer for another principal or an unwanted route", async () => {
    expect(await read({ lcpp: { connected: true, binding: "b" } })).toBe("b");
    await show([]);
    expect(seen.lcppBinding).toBeNull();
    answers = {};
    await show(["member-llamacpp"], "other");
    expect(seen.lcppBinding).toBeNull();
  });
});
