// outcomeText is what the member reads on the return tab and in the toast: every outcome must
// resolve to a finished sentence, never a raw template or a doubled prefix.
import { beforeEach, describe, expect, it } from "vitest";
import { RETURN_REASONS } from "./mcpOAuth.ts";
import { labelByName, outcomeKind, outcomeText, signInSubject } from "./mcpOAuthSignal.ts";
import type { OAuthStatus } from "./mcpOAuth.ts";
import { setLocale, t } from "../../../lib/i18n/index.ts";

const PREFIX = { ja: "サインインが完了しませんでした: ", en: "Sign-in did not finish: " };

describe.each(["ja", "en"] as const)("outcomeText (%s)", (loc) => {
  beforeEach(() => setLocale(loc));

  it("ok reads as the success sentence", () => {
    expect(outcomeText(t, "ok")).toBe(t("mcp.oauth_return_ok_generic"));
  });

  it("failed shows the wrapper once, with the generic reason", () => {
    const s = outcomeText(t, "failed");
    expect(s).toBe(PREFIX[loc] + t("mcp.oauth_return_failed_generic"));
    expect(s).not.toContain("{reason}");
  });

  it("an unknown reason falls back to the generic reason", () => {
    // @ts-expect-error not a ReturnReason on purpose
    expect(outcomeText(t, "no_such_reason")).toBe(PREFIX[loc] + t("mcp.oauth_return_failed_generic"));
  });

  it("a known reason shows its own text", () => {
    const s = outcomeText(t, "iss_mismatch");
    expect(s).toBe(PREFIX[loc] + t("mcp.oauth_return_reason_iss_mismatch"));
  });

  it.each(RETURN_REASONS)("%s never leaks a template or doubles the prefix", (r) => {
    const s = outcomeText(t, r);
    expect(s).not.toContain("{reason}");
    expect(s.startsWith(PREFIX[loc])).toBe(true);
    expect(s.indexOf(PREFIX[loc], 1)).toBe(-1);
  });
});

describe.each(["ja", "en"] as const)("a named outcome (%s)", (loc) => {
  beforeEach(() => setLocale(loc));

  it("ok names what was signed in to; failures keep the reason and name it too", () => {
    expect(outcomeText(t, "ok", "Calendar")).toBe(t("mcp.oauth_return_ok", { name: "Calendar" }));
    expect(outcomeText(t, "ok", "Calendar")).toContain("Calendar");
    const f = outcomeText(t, "iss_mismatch", "Calendar");
    expect(f).toBe(t("mcp.oauth_return_failed_named", { name: "Calendar", reason: t("mcp.oauth_return_reason_iss_mismatch") }));
    expect(f).not.toContain("{");
  });

  it("without a name the generic sentences stay", () => {
    expect(outcomeText(t, "ok")).toBe(t("mcp.oauth_return_ok_generic"));
    expect(outcomeText(t, "failed")).toBe(t("mcp.oauth_return_failed", { reason: t("mcp.oauth_return_failed_generic") }));
  });
});

describe("outcomeKind", () => {
  it("is success only for a finished sign-in", () => {
    expect(outcomeKind("ok")).toBe("success");
    expect(outcomeKind("failed")).toBe("error");
    expect(outcomeKind("iss_mismatch")).toBe("error");
  });
});

describe("signInSubject", () => {
  beforeEach(() => setLocale("en"));
  const st = (over: Partial<OAuthStatus>): OAuthStatus => ({ serverId: "a", state: "connected", ...over });

  it("a server on its own is named by itself", () => {
    expect(signInSubject(t, "Calendar", null)).toBe("Calendar");
    expect(signInSubject(t, "Calendar", st({}))).toBe("Calendar");
    expect(signInSubject(t, "Calendar", st({ groupLabel: "Google" }))).toBe("Calendar"); // a label without peers names no group
  });

  it("a shared sign-in is named by the tenant's name for it, else by its members", () => {
    expect(signInSubject(t, "Calendar", st({ sharedWith: ["Drive"], groupLabel: "Google" }))).toBe("Google");
    expect(signInSubject(t, "Calendar", st({ sharedWith: ["Drive", "Gmail"] }))).toBe("Calendar, Drive, Gmail");
  });

  it("a group nobody has signed in to yet is named by the tenant's name, not its representative", () => {
    expect(signInSubject(t, "Calendar", st({ state: "not_signed_in", grantGroup: "g", groupLabel: "Google" }))).toBe("Google");
    expect(signInSubject(t, "Calendar", st({ state: "not_signed_in", grantGroup: "g" }))).toBe("Calendar");
  });

  it("more than three members are cut to two and a count", () => {
    const s = st({ sharedWith: ["Drive", "Gmail", "Docs", "Sheets", "Meet", "Chat", "Keep", "Tasks"] });
    expect(signInSubject(t, "Calendar", s)).toBe("Calendar, Drive and 7 more");
    setLocale("ja");
    expect(signInSubject(t, "Calendar", s)).toBe("Calendar, Drive ほか 7 件");
  });

  it("shows the row label of a covered server, and ignores itself and blanks", () => {
    const label = labelByName([{ name: "drive", label: "Google Drive" }, { name: "mail" }]);
    expect(signInSubject(t, "Calendar", st({ sharedWith: ["drive", "mail", "Calendar", ""] }), label)).toBe("Calendar, Google Drive, mail");
  });
});
