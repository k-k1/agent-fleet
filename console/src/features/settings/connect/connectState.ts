import type { TeamsConn } from "../chat/chatApi.ts";
import type { ConnectAccess } from "./connectAccess.ts";
import type { GitHostConn, JiraConn } from "./connectApi.ts";
import type { ConnectId } from "./connectPages.ts";
import { forgeConns, svnServers } from "./connLists.ts";

/** What the list and the page of a service say of it (ADR 0162 decision 8). */
export type ConnectState =
  | { is: "connected" }
  /** A service that holds several. */
  | { is: "count"; n: number }
  /** The sign-in has expired; a permission is missing; a finished sign-in waits for the member. */
  | { is: "sign-in" | "permission" | "confirm" }
  /** The default commit identity, which is a setting and not a connection. */
  | { is: "set" | "unset" }
  | { is: "none" }
  /** Never to be shown as "none". */
  | { is: "unknown"; why: Exclude<ConnectAccess["phase"], "ok"> }
  /** The tenant does not allow it. */
  | { is: "absent" };

type Known = Pick<ConnectAccess, "phase" | "conns" | "doubt" | "identityPhase" | "identity" | "apps">;

const counted = (n: number): ConnectState => (n > 0 ? { is: "count", n } : { is: "none" });

export function connectState(id: ConnectId, access: Known): ConnectState {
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
    default:
      return { is: (conns[id] as { connected?: boolean } | undefined)?.connected ? "connected" : "none" };
  }
}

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
 *  once that is known. */
export const isListed = (s: ConnectState): boolean => s.is !== "none" && s.is !== "absent";
export const needsAttention = (s: ConnectState): boolean => s.is === "sign-in" || s.is === "permission" || s.is === "confirm";
