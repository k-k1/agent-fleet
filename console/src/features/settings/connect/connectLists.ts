import { useCallback, useEffect, useRef } from "react";
import { useAwsLoginStore } from "../../awslogin/store.ts";
import { useGcpLoginStore } from "../../gcplogin/store.ts";
import { isOk } from "../api.ts";
import { getMcpRegistry } from "../mcp/mcpApi.ts";
import { fetchOAuthStatus } from "../mcp/mcpOAuthApi.ts";
import type { OAuthStatus } from "../mcp/mcpOAuth.ts";
import { isOAuthServer } from "../mcp/mcpOAuthBoard.tsx";
import type { Registry } from "../mcp/mcpWire.ts";
import type { GcpProfile } from "../workspace/GcpTab.tsx";
import { useReloginMarks } from "../workspace/reloginMarks.ts";
import { getLoginStates, listSsmHosts, listSsmProfiles, type SsmHost, type SsmProfile } from "../workspace/ssmApi.ts";
import { getGcpLoginStates, listGcpProfileRows } from "../workspace/workspaceApi.ts";
import { listMcpOAuthGrants, listPats, type McpOAuthGrants, type PatToken, type SshDevice } from "./connectApi.ts";
import { ADD_CONNECTION } from "./connectPages.ts";
import { fetchSshDevices, isNotServed, useSshServed } from "./sshServed.ts";
import { useAnswer, type Answer } from "./useAnswer.ts";

/** The login state of each profile, by its name in the workspace. */
export type LoginStates = Readonly<Record<string, string>>;
/** The sign-in state of the MCP servers that have one. `unread`: of some of them it could not be read. */
export interface McpSignIns {
  states: Readonly<Record<string, OAuthStatus>>;
  unread: boolean;
}

/** What the services that are lists of their own hold. The Control Plane has the profiles, hosts, tokens, apps
 *  and devices, with the workspace stopped too. The workspace has the logins and the MCP servers, and those
 *  are not known while it is stopped. */
export interface ConnectLists {
  awsProfiles: Answer<SsmProfile[]>;
  awsLogins: Answer<LoginStates>;
  /** The AWS profiles that changed since their last login (reloginMarks.ts). */
  relogin: ReadonlySet<string>;
  ssmHosts: Answer<SsmHost[]>;
  gcpProfiles: Answer<GcpProfile[]>;
  gcpLogins: Answer<LoginStates>;
  mcpServers: Answer<Registry>;
  mcpSignIns: Answer<McpSignIns>;
  tokens: Answer<PatToken[]>;
  apps: Answer<McpOAuthGrants>;
  sshDevices: Answer<SshDevice[]>;
  /** False where the deployment serves no Workspace SSH; null while that is not known. */
  sshServed: boolean | null;
}

/** By name. No prototype: a profile named "__proto__" would otherwise set it instead of a key. */
export function loginStates(rows: readonly { name?: unknown; state?: unknown }[]): LoginStates {
  const out: Record<string, string> = Object.create(null);
  for (const r of rows) out[String(r.name)] = String(r.state ?? "");
  return out;
}

const array = <T>(d: unknown): T[] | null => (Array.isArray(d) ? (d as T[]) : null);
const readAwsProfiles = () => listSsmProfiles().then((d) => array<SsmProfile>(d));
const readSsmHosts = () => listSsmHosts().then((d) => array<SsmHost>(d));
const readGcpProfiles = () => listGcpProfileRows().then((d) => array<GcpProfile>(d));
const readAwsLogins = () => getLoginStates().then((d) => (isOk(d) && Array.isArray(d.profiles) ? loginStates(d.profiles) : null));
const readGcpLogins = () => getGcpLoginStates().then((d) => (Array.isArray(d?.profiles) ? loginStates(d.profiles) : null));
const readMcp = () => getMcpRegistry().then((d) => (isOk(d) && Array.isArray(d.servers) ? d : null));
const readTokens = () => listPats().then((d) => (isOk(d) ? (d.tokens ?? []) : null));
const readApps = () => listMcpOAuthGrants().then((d) => (isOk(d) && typeof d.enabled === "boolean" ? { enabled: d.enabled, grants: d.grants ?? [] } : null));
const readDevices = () => fetchSshDevices().then((d) => (isNotServed(d) ? [] : isOk(d) ? array<SshDevice>(d.devices) : null));

/** Each list has a read of its own, and none waits for another. The page of a list reads it itself and puts
 *  what it read in here, so that the two agree. */
export function useConnectLists(active: boolean, running: boolean, who: string, section: string): ConnectLists & { again: () => void } {
  const on = active && running;
  const awsProfiles = useAnswer(active, who, readAwsProfiles);
  const awsLogins = useAnswer(on, who, readAwsLogins);
  const ssmHosts = useAnswer(active, who, readSsmHosts);
  const gcpProfiles = useAnswer(active, who, readGcpProfiles);
  const gcpLogins = useAnswer(on, who, readGcpLogins);
  const mcpServers = useAnswer(on, who, readMcp);
  const tokens = useAnswer(active, who, readTokens);
  const apps = useAnswer(active, who, readApps);
  const sshDevices = useAnswer(active, who, readDevices);

  // A server the member switched off asks for nothing.
  const signedIn = (mcpServers.value?.servers ?? []).filter((s) => s.enabled && isOAuthServer(s)).map((s) => s.id).join("\u0001");
  const readSignIns = useCallback(async (): Promise<McpSignIns | null> => {
    const ids = signedIn ? signedIn.split("\u0001") : [];
    const got = await Promise.all(ids.map((id) => fetchOAuthStatus(id).catch(() => null)));
    const states: Record<string, OAuthStatus> = Object.create(null);
    got.forEach((r, i) => {
      if (r && !("error" in r)) states[ids[i]] = r;
    });
    const read = Object.keys(states).length;
    return ids.length > 0 && read === 0 ? null : { states, unread: read < ids.length };
  }, [signedIn]);
  const mcpSignIns = useAnswer(on && mcpServers.value !== null, `${who}\u0002${signedIn}`, readSignIns);

  const every = [awsProfiles, awsLogins, ssmHosts, gcpProfiles, gcpLogins, mcpServers, mcpSignIns, tokens, apps, sshDevices];
  const latest = useRef({ every, section });
  latest.current = { every, section };
  const again = useCallback(() => latest.current.every.forEach((a) => a.again()), []);
  // What can be added is offered from the lists, and another tab may have added to one since.
  const offered = useRef(section);
  useEffect(() => {
    const was = offered.current;
    offered.current = section;
    if (active && section === ADD_CONNECTION && was !== section) again();
  }, [active, section, again]);

  // A sign-in ends in another browser tab, and the member comes back from there. The page shown follows its
  // own, and the bar asks for the Google Cloud ones (below).
  const { again: awsAgain, set: setAws } = awsLogins;
  const { set: setGcp } = gcpLogins;
  const { again: mcpAgain } = mcpSignIns;
  useEffect(() => {
    if (!on) return;
    const back = () => {
      const at = latest.current.section;
      if (at !== "awsprofiles") awsAgain();
      if (at !== "mcp") mcpAgain();
    };
    window.addEventListener("focus", back);
    return () => window.removeEventListener("focus", back);
  }, [on, awsAgain, mcpAgain]);
  // What the bar reads: a login begun from there or from a notice ends outside the settings.
  useEffect(() => {
    if (!on) return;
    const offAws = useAwsLoginStore.subscribe((s, prev) => {
      if (s.profiles && s.profiles !== prev.profiles) setAws(loginStates(s.profiles));
    });
    const offGcp = useGcpLoginStore.subscribe((s, prev) => {
      if (s.profiles && s.profiles !== prev.profiles) setGcp(loginStates(s.profiles));
    });
    return () => {
      offAws();
      offGcp();
    };
  }, [on, setAws, setGcp]);

  return { awsProfiles, awsLogins, relogin: useReloginMarks(), ssmHosts, gcpProfiles, gcpLogins, mcpServers, mcpSignIns, tokens, apps, sshDevices, sshServed: useSshServed(), again };
}
