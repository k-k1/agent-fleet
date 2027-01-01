import { describe, expect, it } from "vitest";
import type { ConnectionsStatus } from "../../../types/session.ts";
import type { ConnectAccess } from "./connectAccess.ts";
import type { ConnectLists } from "./connectLists.ts";
import { ADD_CONNECTION, CONNECT_GROUPS, CONNECT_IDS, connectPageFor } from "./connectPages.ts";
import { connectState, isListed, needsAttention, unreadWhy } from "./connectState.ts";
import type { Answer } from "./useAnswer.ts";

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
    ["ops", "grafana", "grafana", null],
    ["ops", "aws", "awstoolkit", null],
    ["ops", undefined, ADD_CONNECTION, "connectops"],
    ["ssm", undefined, "awsprofiles", null],
  ])("%s, %s", (section, target, page, to) => {
    expect(connectPageFor(section, target)).toEqual({ section: page, target: to });
  });

  it("leaves every other page alone", () => {
    for (const key of [...CONNECT_IDS, ADD_CONNECTION, "display", "constructor"]) expect(connectPageFor(key, "github")).toBeNull();
  });

  it("has every service in one group", () => {
    expect(Object.values(CONNECT_GROUPS).flat()).toEqual([...CONNECT_IDS]);
  });
});

type Known = Parameters<typeof connectState>[1];
const NOT_USED = () => {};
const answer = <T,>(value: T | null, over: Partial<Answer<T>> = {}): Answer<T> => ({ value, phase: value === null ? "checking" : "ok", doubt: null, set: NOT_USED, begin: () => ({ ok: NOT_USED, failed: NOT_USED }), again: NOT_USED, ...over });
// Typed as a whole: an `Answer` of nothing is not an answer of something.
const EMPTY = {
  awsProfiles: answer([]),
  awsLogins: answer({}),
  relogin: new Set(),
  ssmHosts: answer([]),
  gcpProfiles: answer([]),
  gcpLogins: answer({}),
  mcpServers: answer({ servers: [] }),
  mcpSignIns: answer({ states: {}, unread: false }),
  tokens: answer([]),
  apps: answer({ enabled: true, grants: [] }),
  sshDevices: answer([]),
  sshServed: true,
} as unknown as ConnectLists;
const UNREAD = Object.fromEntries(Object.entries(EMPTY).map(([k, v]) => [k, v && typeof v === "object" && "phase" in v ? answer(null) : v])) as unknown as ConnectLists;
const known = (conns: Record<string, unknown>, over: Partial<ConnectAccess> = {}): Known => ({
  phase: "ok",
  conns: conns as unknown as ConnectionsStatus,
  doubt: null,
  identityPhase: "ok",
  identity: { name: "", email: "" },
  apps: { teams: { configured: true } },
  lists: EMPTY,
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
    ["pagerduty", { pagerduty: { connected: true } }, "connected"],
    ["grafana", { grafana: { connected: true, url: "https://g.example.com" } }, "count"],
    ["awstoolkit", { aws: { connected: true, profile: "p" } }, "count"],
    ["awstoolkit", { cloudwatch: { connected: true, profile: "p" } }, "none"],
  ] as const)("%s %j", (id, conns, is) => {
    expect(connectState(id, known(conns)).is).toBe(is);
  });

  it("counts the entries of a service that holds several", () => {
    const c = known({ svn: [{ urlPrefix: "a" }], forges: [{ host: "a" }, { host: "b" }] });
    expect(connectState("svn", c)).toEqual({ is: "count", n: 1 });
    expect(connectState("forges", c)).toEqual({ is: "count", n: 2 });
    const two = known({ zabbix: { connected: true, connections: [{ id: "a", label: "a" }, { id: "b", label: "b" }] } });
    expect(connectState("zabbix", two)).toEqual({ is: "count", n: 2 });
  });

  it("never takes what is not read for not connected, and keeps it in the list", () => {
    for (const phase of ["stopped", "checking", "failed"] as const) {
      const access = known({}, { phase, conns: null, identityPhase: phase, identity: null, apps: null });
      for (const id of [...CONNECT_GROUPS.connectgit, ...CONNECT_GROUPS.connecttalk, ...CONNECT_GROUPS.connectops]) {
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

describe("the state of a service that is a list of its own", () => {
  type Lists = Partial<Record<keyof ConnectLists, unknown>>;
  const at = (id: Parameters<typeof connectState>[0], lists: Lists, phase: ConnectAccess["phase"] = "ok") =>
    connectState(id, known({}, { phase, ...(phase !== "ok" && { conns: null }), lists: { ...EMPTY, ...lists } as ConnectLists }));
  const OWN = ["awsprofiles", "ssmhosts", "gcp", "mcp", "tokens", "connectedapps", "ssh"] as const;

  it("is none only when the list was read and is empty", () => {
    for (const id of OWN) {
      expect(at(id, {})).toEqual({ is: "none" });
      expect(at(id, UNREAD).is).toBe("unknown");
      const failed = Object.fromEntries(Object.entries(UNREAD).map(([k, v]) => [k, v && typeof v === "object" && "phase" in v ? { ...v, phase: "failed" } : v]));
      expect(at(id, failed)).toEqual({ is: "unknown", why: "failed" });
      const doubted = (why: string) => Object.fromEntries(Object.entries(EMPTY).map(([k, v]) => [k, v && typeof v === "object" && "phase" in v ? { ...v, doubt: why } : v]));
      expect(at(id, doubted("checking"))).toEqual({ is: "unknown", why: "checking" });
      expect(at(id, doubted("failed"))).toEqual({ is: "unknown", why: "failed" });
    }
  });

  it("is known with the workspace stopped where the Control Plane holds the list", () => {
    for (const id of OWN) expect(at(id, {}, "stopped")).toEqual(id === "mcp" ? { is: "unknown", why: "stopped" } : { is: "none" });
  });

  const p = (name: string, over = {}) => ({ id: "id-" + name, name, accountId: "1", roleName: "r", ...over });
  it.each([
    ["signed in", [p("a"), p("b")], { a: "signed_in", b: "renew" }, [], { is: "count", n: 2 }],
    ["one without a login", [p("a"), p("b")], { a: "signed_in", b: "none" }, [], { is: "login" }],
    ["changed since its login", [p("a")], { a: "signed_in" }, ["id-a"], { is: "login" }],
    ["a role, whose login is another profile's", [p("a"), p("b", { kind: "assume_role" })], { a: "signed_in", b: "none" }, [], { is: "count", n: 2 }],
    ["one the workspace cannot log in with", [p("a", { roleName: "" })], { a: "none" }, [], { is: "count", n: 1 }],
  ])("AWS profiles: %s", (_what, profiles, logins, relogin, state) => {
    expect(at("awsprofiles", { awsProfiles: answer(profiles), awsLogins: answer(logins), relogin: new Set(relogin) })).toEqual(state);
  });

  it("says of a count why it does not know whether one of them needs the member", () => {
    const aws = { awsProfiles: answer([p("a")]) };
    expect(unreadWhy(at("awsprofiles", { ...aws, awsLogins: answer(null) }))).toBe("checking");
    expect(unreadWhy(at("awsprofiles", { ...aws, awsLogins: answer(null, { phase: "failed" }) }))).toBe("failed");
    expect(at("awsprofiles", { ...aws, awsLogins: answer(null) }, "stopped")).toEqual({ is: "count", n: 1, unread: "stopped" });
    expect(unreadWhy(at("awsprofiles", aws))).toBeNull();
    // Read once, and not since.
    expect(unreadWhy(at("awsprofiles", { ...aws, awsLogins: answer({ a: "signed_in" }, { doubt: "failed" }) }))).toBe("failed");
    expect(at("tokens", { tokens: answer([{}], { doubt: "failed" }) })).toEqual({ is: "count", n: 1, unread: "failed" });
    expect(unreadWhy(at("gcp", { gcpProfiles: answer([p("a")]), gcpLogins: answer(null) }, "stopped"))).toBe("stopped");
    expect(at("gcp", { gcpProfiles: answer([p("a")]), gcpLogins: answer({ a: "none" }) })).toEqual({ is: "login" });
  });

  it("does not ask for what an old answer asked for", () => {
    const old = { doubt: "failed" } as const;
    const unsure = { is: "count", n: 1, unread: "failed" };
    const aws = (over: object) => at("awsprofiles", { awsProfiles: answer([p("a")]), awsLogins: answer({ a: "none" }, old), ...over });
    expect(aws({})).toEqual(unsure);
    // Of a changed profile this browser itself knows that it needs a login.
    expect(aws({ relogin: new Set(["id-a"]) })).toEqual({ is: "login" });
    expect(at("gcp", { gcpProfiles: answer([p("a")]), gcpLogins: answer({ a: "none" }, old) })).toEqual(unsure);
    expect(at("gcp", { gcpProfiles: answer([p("a")], old), gcpLogins: answer({ a: "none" }) })).toEqual(unsure);
    const signIns = answer({ states: { a: { state: "sign_in_again" } }, unread: false }, old);
    expect(at("mcp", { mcpServers: answer({ servers: [server("a")] }), mcpSignIns: signIns })).toEqual(unsure);
  });

  const server = (id: string, over = {}) => ({ id, origin: "user", transport: "http", auth: "oauth", enabled: true, ready: true, ...over });
  const mcp = (servers: unknown[], states: Record<string, unknown> = {}, unread = false) => at("mcp", { mcpServers: answer({ servers }), mcpSignIns: answer({ states, unread }) });
  it("counts the MCP servers that are not built in, and takes the sign-in of those that are on", () => {
    expect(mcp([server("af", { origin: "builtin" })])).toEqual({ is: "none" });
    const two = [server("a"), server("b"), server("af", { origin: "builtin" })];
    expect(mcp(two, { a: { state: "connected" }, b: { state: "connected" } })).toEqual({ is: "count", n: 2 });
    expect(mcp(two, { a: { state: "not_signed_in" }, b: { state: "sign_in_again" } })).toEqual({ is: "sign-in" });
    expect(mcp(two, { a: { state: "not_signed_in" } })).toEqual({ is: "login" });
    expect(mcp(two, { a: { state: "needs_more_permission" } })).toEqual({ is: "permission" });
    // The tenant does not give this permission out: signing in again changes nothing.
    expect(mcp(two, { a: { state: "needs_more_permission", lastRefusal: { kind: "scope_not_distributed" } } })).toEqual({ is: "count", n: 2 });
    expect(mcp([server("a", { enabled: false })], { a: { state: "sign_in_again" } })).toEqual({ is: "count", n: 1 });
    expect(mcp(two, {}, true)).toEqual({ is: "count", n: 2, unread: "failed" });
  });

  it("counts what still lets somebody in", () => {
    const past = new Date(Date.now() - 1000).toISOString();
    const later = new Date(Date.now() + 60_000).toISOString();
    expect(at("tokens", { tokens: answer([{ expires_at: later }, { expires_at: later, revoked: true }, { expires_at: past }, {}]) })).toEqual({ is: "count", n: 2 });
    expect(at("tokens", { tokens: answer([{ expires_at: past }]) })).toEqual({ is: "none" });
    expect(at("ssh", { sshDevices: answer([{ revoked: true }, { idle_expires_at: 1 }, { idle_expires_at: 0, abs_expires_at: 0 }]) })).toEqual({ is: "count", n: 1 });
  });

  it("is absent where the deployment does not have it, and out of the list until that is known", () => {
    const off = { enabled: false, grants: [] };
    expect(at("connectedapps", { apps: answer(off) })).toEqual({ is: "absent" });
    // It may have been turned on since. While that is read nothing appears, and a failure is said.
    expect(isListed(at("connectedapps", { apps: answer(off, { doubt: "checking" }) }))).toBe(false);
    expect(at("connectedapps", { apps: answer(off, { doubt: "failed" }) })).toEqual({ is: "unknown", why: "failed" });
    expect(at("ssh", { sshServed: false })).toEqual({ is: "absent" });
    expect(isListed(at("connectedapps", UNREAD as Lists))).toBe(false);
    expect(isListed(at("ssh", { sshServed: null }))).toBe(false);
    expect(isListed(at("tokens", UNREAD as Lists))).toBe(true);
  });
});
