import { describe, expect, it } from "vitest";
import type { ConnectionsStatus } from "../../../types/session.ts";
import type { ConnectAccess } from "./connectAccess.ts";
import { ADD_CONNECTION, CONNECT_GROUPS, CONNECT_IDS, connectPageFor } from "./connectPages.ts";
import { connectState, isListed, needsAttention } from "./connectState.ts";

describe("where a link from before the services had pages leads", () => {
  it.each([
    ["git", "github", "github", null],
    ["git", "gitlab", "forges", null],
    ["git", "forge", "forges", null],
    ["git", "svn", "svn", null],
    ["git", undefined, ADD_CONNECTION, "connectgit"],
    ["git", "constructor", ADD_CONNECTION, "connectgit"],
    ["chat", "slack", "slack", null],
    ["chat", "teams", "teams", null],
    ["chat", undefined, ADD_CONNECTION, "connecttalk"],
    ["tracker", undefined, "jira", null],
    ["tracker", "jira", "jira", null],
  ])("%s, %s", (section, target, page, to) => {
    expect(connectPageFor(section, target)).toEqual({ section: page, target: to });
  });

  it("leaves every other page alone", () => {
    for (const key of [...CONNECT_IDS, ADD_CONNECTION, "ops", "ssm", "display", "constructor"]) expect(connectPageFor(key, "github")).toBeNull();
  });

  it("has every service in one group", () => {
    expect(Object.values(CONNECT_GROUPS).flat()).toEqual([...CONNECT_IDS]);
  });
});

type Known = Parameters<typeof connectState>[1];
const known = (conns: Record<string, unknown>, over: Partial<ConnectAccess> = {}): Known => ({
  phase: "ok",
  conns: conns as unknown as ConnectionsStatus,
  doubt: null,
  identityPhase: "ok",
  identity: { name: "", email: "" },
  apps: { teams: { configured: true } },
  ...over,
});

describe("the state of a service", () => {
  it.each([
    ["github", { github: { connected: true } }, "connected"],
    ["github", { github: { connected: true, reconnect_needed: true } }, "sign-in"],
    ["github", { github: { connected: false } }, "none"],
    ["github", {}, "none"],
    ["teams", { teams: { connected: true, signInAgain: true } }, "sign-in"],
    ["teams", { teams: { connected: true, signInAgain: true, pending: { signInId: "x" } } }, "confirm"],
    ["teams", { teams: { connected: false } }, "none"],
    ["jira", { jira: { connected: true, authKind: "oauth", softwareScopes: "missing" } }, "permission"],
    ["jira", { jira: { connected: true, authKind: "oauth", confluenceScopes: "outdated" } }, "permission"],
    ["jira", { jira: { connected: true, authKind: "token", softwareScopes: "missing" } }, "connected"],
    ["slack", { slack: { connected: true } }, "connected"],
    ["svn", { svn: [] }, "none"],
  ] as const)("%s %j", (id, conns, is) => {
    expect(connectState(id, known(conns)).is).toBe(is);
  });

  it("counts the entries of a service that holds several", () => {
    const c = known({ svn: [{ urlPrefix: "a" }], forges: [{ host: "a" }, { host: "b" }] });
    expect(connectState("svn", c)).toEqual({ is: "count", n: 1 });
    expect(connectState("forges", c)).toEqual({ is: "count", n: 2 });
  });

  it("never takes what is not read for not connected, and keeps it in the list", () => {
    for (const phase of ["stopped", "checking", "failed"] as const) {
      const access = known({}, { phase, conns: null, identityPhase: phase, identity: null, apps: null });
      for (const id of CONNECT_IDS) {
        const state = connectState(id, access);
        expect(state).toEqual({ is: "unknown", why: phase });
        expect(isListed(state)).toBe(true);
        expect(needsAttention(state)).toBe(false);
      }
    }
  });

  it("says not connected only of a service that no doubt is about, and takes back no connection", () => {
    const conns = { github: { connected: true } };
    const all = { all: true, ids: [], failed: false };
    expect(connectState("jira", known(conns, { doubt: all }))).toEqual({ is: "unknown", why: "checking" });
    expect(connectState("jira", known(conns, { doubt: { ...all, failed: true } }))).toEqual({ is: "unknown", why: "failed" });
    expect(connectState("github", known(conns, { doubt: all })).is).toBe("connected");
    const one = { all: false, ids: ["jira"] as const, failed: false };
    expect(connectState("jira", known(conns, { doubt: one })).is).toBe("unknown");
    expect(connectState("slack", known(conns, { doubt: one })).is).toBe("none");
    const again = { github: { connected: true, reconnect_needed: true }, teams: { pending: { signInId: "x" } } };
    const two = { all: false, ids: ["github", "teams"] as const, failed: false };
    for (const id of two.ids) expect(connectState(id, known(again, { doubt: two })).is).toBe("unknown");
    // Entering the scope doubts only "not connected": a request to sign in again stays in the list.
    expect(connectState("github", known(again, { doubt: all })).is).toBe("sign-in");
  });

  it("leaves Teams out where the tenant has no app, unless it is connected", () => {
    const none = { apps: { teams: { configured: false } } };
    expect(connectState("teams", known({}, none)).is).toBe("absent");
    expect(connectState("teams", known({}, { ...none, phase: "stopped", conns: null })).is).toBe("absent");
    expect(connectState("teams", known({ teams: { connected: true } }, none)).is).toBe("connected");
    // Not known is not "no".
    expect(connectState("teams", known({}, { apps: null })).is).toBe("none");
  });

  it("lists the commit identity whether it is set or not", () => {
    expect(connectState("gitidentity", known({})).is).toBe("unset");
    expect(connectState("gitidentity", known({}, { identity: { name: "", email: "a@example.com" } })).is).toBe("set");
    expect(isListed({ is: "unset" })).toBe(true);
  });
});
