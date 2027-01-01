import type { TeamsConn } from "../chat/chatApi.ts";
import { stepUpHidden, type OAuthStatus } from "../mcp/mcpOAuth.ts";
import { needsMemberSecrets, type McpServer } from "../mcp/mcpWire.ts";
import type { ConnectAccess } from "./connectAccess.ts";
import type { GitHostConn, JiraConn } from "./connectApi.ts";
import type { ConnectId } from "./connectPages.ts";
import { forgeConns, opsEntriesOf, svnServers } from "./connLists.ts";
import { sshDeviceStatus } from "./sshDevice.ts";
import type { Answer } from "./useAnswer.ts";

type Why = Exclude<ConnectAccess["phase"], "ok">;

/** What the list and the page of a service say of it (ADR 0162 decision 8). */
export type ConnectState =
  | { is: "connected" }
  /** A service that holds several. `unread`: why it is not known whether one of them needs the member. */
  | { is: "count"; n: number; unread?: Why }
  /** The sign-in has expired; a permission is missing; a finished sign-in waits for the member. */
  | { is: "sign-in" | "permission" | "confirm" }
  /** One of several entries cannot be used before the member signs in, or gives their own credential. */
  | { is: "login" | "secret" }
  /** The default commit identity, which is a setting and not a connection. */
  | { is: "set" | "unset" }
  | { is: "none" }
  /** Never to be shown as "none". */
  // `maybe`: nor whether the deployment has the service at all.
  | { is: "unknown"; why: Why; maybe?: true }
  /** The tenant does not allow it. */
  | { is: "absent" };

type Known = Pick<ConnectAccess, "phase" | "conns" | "doubt" | "identityPhase" | "identity" | "apps" | "lists">;

const counted = (n: number): ConnectState => (n > 0 ? { is: "count", n } : { is: "none" });

export function connectState(id: ConnectId, access: Known): ConnectState {
  const own = listState(id, access);
  if (own) return own;
  const state = readState(id, access);
  const { doubt } = access;
  // A sign-in of the service itself may also have settled what the kept answer asks the member to do.
  const settled = state.is === "none" || state.is === "sign-in" || state.is === "confirm";
  if (!doubt || !(doubt.ids.includes(id) ? settled : doubt.all && state.is === "none")) return state;
  return { is: "unknown", why: doubt.failed ? "failed" : "checking" };
}

/** Whether "not connected" can be said of the services at all, for what speaks of them together. */
export const listPhase = ({ phase, doubt }: Pick<ConnectAccess, "phase" | "doubt">): ConnectAccess["phase"] =>
  phase !== "ok" || !doubt ? phase : doubt.failed ? "failed" : doubt.all ? "checking" : "ok";

function readState(id: ConnectId, access: Known): ConnectState {
  if (id === "gitidentity") {
    if (access.identityPhase !== "ok" || !access.identity) return { is: "unknown", why: access.identityPhase === "ok" ? "checking" : access.identityPhase };
    return { is: access.identity.name || access.identity.email ? "set" : "unset" };
  }
  const { conns } = access;
  // Teams has no way in but the tenant's app. One that is connected stays, so that it can be taken off.
  const noApp = id === "teams" && !!access.apps && access.apps.teams?.configured !== true;
  if (!conns || access.phase !== "ok") return noApp ? { is: "absent" } : { is: "unknown", why: access.phase === "ok" ? "checking" : access.phase };
  switch (id) {
    case "github": {
      const c = conns.github as GitHostConn | undefined;
      return !c?.connected ? { is: "none" } : { is: c.reconnect_needed ? "sign-in" : "connected" };
    }
    case "forges":
      return counted(forgeConns(conns).length);
    case "svn":
      return counted(svnServers(conns).length);
    case "teams": {
      const c = conns.teams as TeamsConn | undefined;
      if (c?.pending) return { is: "confirm" };
      if (c?.signInAgain) return { is: "sign-in" };
      return c?.connected ? { is: "connected" } : { is: noApp ? "absent" : "none" };
    }
    case "jira": {
      const c = conns.jira as JiraConn | undefined;
      if (!c?.connected) return { is: "none" };
      return { is: jiraLacks(c).length > 0 ? "permission" : "connected" };
    }
    case "grafana":
    case "zabbix":
    case "cloudwatch":
      return counted(opsEntriesOf(conns[id]).entries.length);
    case "awstoolkit":
      return counted(opsEntriesOf(conns.aws).entries.length);
    default:
      return { is: (conns[id] as { connected?: boolean } | undefined)?.connected ? "connected" : "none" };
  }
}

/** The state of a service that is a list of its own, or null for the others. */
function listState(id: ConnectId, { phase, lists }: Known): ConnectState | null {
  const stopped = phase === "stopped";
  switch (id) {
    case "awsprofiles": {
      const { awsProfiles, awsLogins, relogin } = lists;
      const logins = confirmed(awsLogins);
      // A chained profile uses its source's login, and one the workspace cannot log in with is not helped by it.
      const needs = awsProfiles.value?.some(
        (p) => p.kind !== "assume_role" && !p.nameCollides && !!p.accountId && !!p.roleName && (relogin.has(p.id) || logins?.[p.name] === "none"),
      );
      return ofList(awsProfiles, (v) => v.length, needs && "login", unread(awsLogins, stopped));
    }
    case "ssmhosts":
      return ofList(lists.ssmHosts, (v) => v.length);
    case "gcp": {
      const { gcpProfiles, gcpLogins } = lists;
      const logins = confirmed(gcpLogins);
      const needs = gcpProfiles.value?.some((p) => !p.conflict && logins?.[p.name] === "none");
      return ofList(gcpProfiles, (v) => v.length, needs && "login", unread(gcpLogins, stopped));
    }
    case "mcp": {
      if (stopped) return { is: "unknown", why: "stopped" };
      const { mcpServers, mcpSignIns } = lists;
      // The built-in ones are always there and need nothing of their own.
      const own = (v: McpServer[]) => v.filter((s) => s.origin !== "builtin");
      const read = confirmed(mcpSignIns);
      const on = own(mcpServers.value?.servers ?? []).filter((s) => s.enabled);
      const signIns = on.flatMap((s) => read?.states[s.id] ?? []);
      const at = (state: OAuthStatus["state"]) => signIns.some((st) => st.state === state);
      const needs = at("sign_in_again")
        ? "sign-in"
        : at("not_signed_in")
          ? "login"
          : signIns.some((st) => st.setChange || (st.state === "needs_more_permission" && !stepUpHidden(st)))
            ? "permission"
            : on.some(needsMemberSecrets) && "secret";
      return ofList(mcpServers, (v) => own(v.servers).length, needs, mcpSignIns.value?.unread ? "failed" : unread(mcpSignIns, false));
    }
    case "tokens":
      return ofList(lists.tokens, (v) => v.filter((x) => !x.revoked && !(x.expires_at && Date.parse(x.expires_at) <= Date.now())).length);
    case "connectedapps":
      if (lists.apps.phase === "checking") return { is: "unknown", why: "checking", maybe: true };
      if (lists.apps.value?.enabled === false) {
        if (!lists.apps.doubt) return { is: "absent" };
        return lists.apps.doubt === "failed" ? { is: "unknown", why: "failed" } : { is: "unknown", why: "checking", maybe: true };
      }
      return ofList(lists.apps, (v) => v.grants.length);
    case "ssh":
      if (lists.sshServed === false) return { is: "absent" };
      if (lists.sshServed === null) return { is: "unknown", why: "checking", maybe: true };
      return ofList(lists.sshDevices, (v) => v.filter((d) => sshDeviceStatus(d) === "active").length);
    default:
      return null;
  }
}

type Need = Extract<ConnectState["is"], "sign-in" | "login" | "permission" | "secret">;

function ofList<T>(list: Answer<T>, count: (v: T) => number, needs?: Need | false | undefined, unread?: Why): ConnectState {
  if (list.value === null) return { is: "unknown", why: list.phase === "failed" ? "failed" : "checking" };
  const n = count(list.value);
  if (n === 0) return list.doubt ? { is: "unknown", why: list.doubt } : { is: "none" };
  const why = unread ?? list.doubt;
  return needs && !list.doubt ? { is: needs } : { is: "count", n, ...(why && { unread: why }) };
}
/** What a service may ask the member to do on account of. An old answer may ask for what has been done since. */
const confirmed = <T>(a: Answer<T>): T | null => (a.doubt ? null : a.value);
const unread = (logins: Pick<Answer<unknown>, "phase" | "doubt">, stopped: boolean): Why | undefined =>
  stopped ? "stopped" : logins.phase === "ok" ? (logins.doubt ?? undefined) : logins.phase;

/** Why it is not known whether the service needs the member, or null. */
export const unreadWhy = (s: ConnectState): Why | null => (s.is === "unknown" ? s.why : s.is === "count" ? (s.unread ?? null) : null);

/** The permissions the connection is known to lack. Only one made with OAuth that the Agent has a verdict on
 *  says so: an API token or an unrecorded authorization carries none. */
export function jiraLacks(c: JiraConn): ("software" | "confluence" | "confluence-outdated")[] {
  if (c.authKind !== "oauth") return [];
  return [
    ...(c.softwareScopes === "missing" ? (["software"] as const) : []),
    ...(c.confluenceScopes === "missing" ? (["confluence"] as const) : c.confluenceScopes === "outdated" ? (["confluence-outdated"] as const) : []),
  ];
}

/** Whether the rail lists it. What is not connected is on the page that adds a connection instead, and only
 *  once that is known. What the deployment may not have at all is left out until that is known, so that nothing
 *  appears and goes again. */
export const isListed = (s: ConnectState): boolean => s.is !== "none" && s.is !== "absent" && !(s.is === "unknown" && s.maybe);
export const needsAttention = (s: ConnectState): boolean => s.is === "sign-in" || s.is === "permission" || s.is === "confirm" || s.is === "login" || s.is === "secret";
