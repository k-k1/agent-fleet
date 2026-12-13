// What comes back in the address bar after the authorization server is untrusted text: it is
// read against closed sets and never shown as received.
import { describe, expect, it } from "vitest";
import {
  RETURN_REASONS,
  normalizeStatus,
  parseOAuthReturn,
  safeAuthorizeUrl,
  signInFinished,
  stepUpRequest,
  stripOAuthReturn,
} from "./mcpOAuth.ts";
import { tools as en } from "../../../lib/i18n/locales/en/tools.ts";

describe("stepUpRequest", () => {
  it("adds the challenged scope to what is granted, once", () => {
    expect(stepUpRequest({ scopes: ["mcp:read", "offline_access"], stepUpScope: "mcp:write mcp:read" })).toEqual({
      ok: true, scope: "mcp:read offline_access mcp:write",
    });
  });
  it("copes with nothing granted or nothing challenged", () => {
    expect(stepUpRequest({ scopes: undefined, stepUpScope: "mcp:write" })).toEqual({ ok: true, scope: "mcp:write" });
    expect(stepUpRequest(null)).toEqual({ ok: true, scope: "" });
  });
  it("accepts exactly the Agent's limit and refuses one more, without trimming", () => {
    const at = stepUpRequest({ scopes: ["a".repeat(1000)], stepUpScope: "b".repeat(1023 - 1000) });
    expect(at.ok && at.scope.length).toBe(1024);
    expect(stepUpRequest({ scopes: ["a".repeat(1000)], stepUpScope: "b".repeat(1024 - 1000) })).toEqual({ ok: false, reason: "too_long" });
  });
  it("refuses a union that is too long although each side is valid on its own", () => {
    expect(stepUpRequest({ scopes: ["a".repeat(600)], stepUpScope: "b".repeat(600) })).toEqual({ ok: false, reason: "too_long" });
  });
  it("refuses characters the Agent refuses", () => {
    for (const bad of ['a"b', "a\\b", "caf\u00e9"]) {
      expect(stepUpRequest({ scopes: [], stepUpScope: bad })).toEqual({ ok: false, reason: "invalid" });
    }
  });
});

describe("parseOAuthReturn", () => {
  it("is null for any other URL", () => {
    expect(parseOAuthReturn("")).toBeNull();
    expect(parseOAuthReturn("?mcp_oauth=maybe")).toBeNull();
    expect(parseOAuthReturn("?server=mcp-1")).toBeNull();
  });

  it("reads a success and a failure", () => {
    expect(parseOAuthReturn("?mcp_oauth=ok&server=mcp-1&registration=cimd")).toEqual({
      ok: true, server: "mcp-1", reason: undefined, registration: "cimd",
    });
    expect(parseOAuthReturn("?mcp_oauth=failed&server=mcp-1&reason=iss_mismatch&registration=dcr")).toEqual({
      ok: false, server: "mcp-1", reason: "iss_mismatch", registration: "dcr",
    });
  });

  it("reads the group-changed reason the Agent can end a callback with", () => {
    expect(parseOAuthReturn("?mcp_oauth=failed&server=mcp-1&reason=grant_group_changed")?.reason).toBe("grant_group_changed");
  });

  it("reads anything outside the closed sets as nothing", () => {
    const r = parseOAuthReturn(
      "?mcp_oauth=failed&server=" + encodeURIComponent("<img src=x onerror=1>") +
        "&reason=" + encodeURIComponent("https://evil.example.com") + "&registration=%2F%2Fevil.example.com",
    );
    expect(r).toEqual({ ok: false, server: "", reason: "failed", registration: undefined });
  });

  it("has a text for every reason, in the file the toast reads", () => {
    const src = JSON.stringify(en);
    for (const r of RETURN_REASONS) {
      if (r === "failed") continue; // the generic text is mcp.oauth_return_failed_generic
      expect(src).toContain('"mcp.oauth_return_reason_' + r + '"');
    }
  });
});

describe("stripOAuthReturn", () => {
  it("removes only our four parameters", () => {
    expect(stripOAuthReturn("?mcp_oauth=ok&server=a&reason=x&registration=dcr&keep=1")).toBe("?keep=1");
    expect(stripOAuthReturn("?mcp_oauth=ok&server=a")).toBe("");
  });
});

describe("safeAuthorizeUrl", () => {
  it("navigates only to http(s)", () => {
    expect(safeAuthorizeUrl("https://as.example.com/authorize?x=1")).toBe("https://as.example.com/authorize?x=1");
    expect(safeAuthorizeUrl("javascript:alert(1)")).toBeNull();
    expect(safeAuthorizeUrl("data:text/html,x")).toBeNull();
    expect(safeAuthorizeUrl("//evil.example.com")).toBeNull();
    expect(safeAuthorizeUrl(undefined)).toBeNull();
  });
});

describe("normalizeStatus", () => {
  it("keeps a nonempty grant generation as an opaque string", () => {
    expect(normalizeStatus({ state: "connected", grantGeneration: "first-grant" }, "a").grantGeneration).toBe("first-grant");
    for (const bad of [undefined, null, "", 1]) {
      expect(normalizeStatus({ state: "connected", grantGeneration: bad }, "a").grantGeneration).toBeUndefined();
    }
  });

  it("reads an unknown state as not signed in and drops bad fields", () => {
    const s = normalizeStatus({ state: "weird", registration: "magic", scopes: ["a", 3], expiresAt: "soon" }, "mcp-1");
    expect(s.state).toBe("not_signed_in");
    expect(s.registration).toBeUndefined();
    expect(s.scopes).toEqual(["a"]);
    expect(s.expiresAt).toBeUndefined();
  });

  it("reads the shared sign-in fields, and only true as a set change", () => {
    const s = normalizeStatus({ state: "needs_more_permission", setChange: true, sharedWith: ["Drive", 1, "Docs"] }, "mcp-1");
    expect(s.setChange).toBe(true);
    expect(s.sharedWith).toEqual(["Drive", "Docs"]);
    expect(normalizeStatus({ state: "connected", setChange: "yes", sharedWith: "Drive" }, "mcp-1")).toMatchObject({
      setChange: false,
      sharedWith: undefined,
    });
  });
});

describe("lastRefusal", () => {
  it("is read from the closed set of kinds and text fields only", () => {
    const at = 1893456000;
    expect(normalizeStatus({ state: "connected", lastRefusal: { kind: "service_disabled", service: "docsmcp.googleapis.com", at } }, "a").lastRefusal)
      .toEqual({ kind: "service_disabled", service: "docsmcp.googleapis.com", scope: undefined, at });
    expect(normalizeStatus({ state: "connected", lastRefusal: { kind: "insufficient_scope", scope: "gmail.modify", at } }, "a").lastRefusal?.scope).toBe("gmail.modify");
    // An unknown kind, a missing kind and a non-object read as no refusal; non-text fields are dropped.
    for (const bad of [{ kind: "weird", at }, { service: "x" }, "service_disabled", null, 7]) {
      expect(normalizeStatus({ state: "connected", lastRefusal: bad }, "a").lastRefusal).toBeUndefined();
    }
    expect(normalizeStatus({ state: "connected", lastRefusal: { kind: "permission_denied", service: 5, scope: {}, at: "x" } }, "a").lastRefusal)
      .toEqual({ kind: "permission_denied", service: undefined, scope: undefined, at: 0 });
  });
});

describe("signInFinished", () => {
  const c = (connectedAt?: number, pendingRegistration?: "cimd") => ({ state: "connected" as const, connectedAt, pendingRegistration });
  it("a first sign-in is finished once connected and nothing is pending", () => {
    expect(signInFinished(c(5), undefined)).toBe(true);
    expect(signInFinished(c(5, "cimd"), undefined)).toBe(false);
    expect(signInFinished({ state: "not_signed_in" }, undefined)).toBe(false);
    expect(signInFinished(null, undefined)).toBe(false);
  });
  it("a re-sign-in needs another grant, whatever the old one carried", () => {
    expect(signInFinished(c(100), c(100))).toBe(false);
    expect(signInFinished(c(200), c(100))).toBe(true);
    expect(signInFinished(c(200, "cimd"), c(100))).toBe(false);
    expect(signInFinished(c(), c())).toBe(false);
    expect(signInFinished(c(200), c())).toBe(true);
  });
  it("distinguishes same-second grants and prefers generations when both are present", () => {
    const first = { ...c(100), grantGeneration: "first" };
    const second = { ...c(100), grantGeneration: "second" };
    expect(signInFinished(first, first)).toBe(false);
    expect(signInFinished(second, first)).toBe(true);
    expect(signInFinished({ ...second, pendingRegistration: "cimd" }, first)).toBe(false);
    expect(signInFinished({ ...first, connectedAt: 200 }, first)).toBe(false);
    expect(signInFinished(c(100), first)).toBe(false);
    expect(signInFinished(c(200), first)).toBe(true);
    expect(signInFinished(second, c(100))).toBe(false);
    expect(signInFinished(second, c(50))).toBe(true);
  });
});
