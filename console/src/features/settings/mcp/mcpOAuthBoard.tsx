// The sign-in statuses of every OAuth server on the MCP tab, read in one place, so that servers
// sharing one grant (ADR 0146 decision 4) can be shown as one panel and refreshed together. The
// Agent says which servers share a grant (OAuthStatus.grantGroup); nothing here guesses it from
// the definitions, because whether a group fits one sign-in is the Agent's call.
import { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState } from "react";
import { errText } from "../../../core/api/client.ts";
import type { McpServer } from "./mcpWire.ts";
import { fetchOAuthStatus } from "./mcpOAuthApi.ts";
import type { OAuthStatus } from "./mcpOAuth.ts";

export const isOAuthServer = (s: McpServer) => s.auth === "oauth" && s.transport === "http";

export interface OAuthGroup {
  key: string;
  // Member ids in registry order. Always two or more: a lone member keeps the full per-server panel.
  ids: string[];
}

// groupsOf collects the servers that name the same grant group. A group of one is no group.
export function groupsOf(servers: McpServer[], statuses: Record<string, OAuthStatus>): OAuthGroup[] {
  const byKey = new Map<string, string[]>();
  for (const s of servers) {
    const key = isOAuthServer(s) ? statuses[s.id]?.grantGroup : undefined;
    if (key) byKey.set(key, [...(byKey.get(key) ?? []), s.id]);
  }
  return [...byKey].filter(([, ids]) => ids.length > 1).map(([key, ids]) => ({ key, ids }));
}

// panelServer is the member the group panel acts through (Sign in, Disconnect, step-up): an
// enabled one the grant already covers, because a sign-in asks for the enabled members only and
// the Agent reads the group's state off the member it is asked about.
export function panelServer(members: McpServer[], statuses: Record<string, OAuthStatus>): McpServer {
  const covered = (s: McpServer) => !statuses[s.id]?.setChange;
  return members.find((s) => s.enabled && covered(s)) ?? members.find((s) => s.enabled) ?? members[0]!;
}

export interface OAuthBoard {
  statuses: Record<string, OAuthStatus>;
  errors: Record<string, string>;
  // load reads one server's status. The answer is dropped when a newer read of it began meanwhile.
  load: (id: string) => Promise<OAuthStatus | null>;
  // The ids that share the grant of id (itself included), [] when it signs in on its own.
  groupIds: (id: string) => string[];
}

export const OAuthBoardContext = createContext<OAuthBoard | null>(null);
export const useOAuthBoard = () => useContext(OAuthBoardContext);

// useOAuthBoardState owns the statuses of the OAuth servers in `servers`. It re-reads all of them
// when the set of such servers, or anything of theirs a status depends on, changes: a switched
// on/off definition or a tenant fetch moves a member in or out of its group.
export function useOAuthBoardState(servers: McpServer[], enabled: boolean): OAuthBoard {
  const [statuses, setStatuses] = useState<Record<string, OAuthStatus>>({});
  const [errors, setErrors] = useState<Record<string, string>>({});
  const seq = useRef<Record<string, number>>({});
  const live = useRef(true);
  useEffect(() => {
    live.current = true;
    return () => {
      live.current = false;
    };
  }, []);

  const load = useCallback(async (id: string): Promise<OAuthStatus | null> => {
    const mine = (seq.current[id] = (seq.current[id] ?? 0) + 1);
    const r = await fetchOAuthStatus(id);
    if (!live.current || mine !== seq.current[id]) return null;
    if ("error" in r) {
      setErrors((p) => ({ ...p, [id]: errText(r.error) }));
      return null;
    }
    setErrors((p) => {
      if (!(id in p)) return p;
      const { [id]: _drop, ...rest } = p;
      return rest;
    });
    setStatuses((p) => ({ ...p, [id]: r }));
    return r;
  }, []);

  const active = servers.filter(isOAuthServer);
  // What a status depends on besides the grant: whether the definition is on, where it points, and
  // which client it carries. Re-reading on every registry reload would repeat N reads per toggle.
  const sig = enabled ? active.map((s) => [s.id, s.enabled, s.url, s.origin].join("\u0001")).join("\u0002") : "";
  useEffect(() => {
    if (!sig) return;
    for (const id of sig.split("\u0002").map((x) => x.split("\u0001")[0]!)) void load(id);
  }, [sig, load]);

  const statusesRef = useRef(statuses);
  statusesRef.current = statuses;
  const serversRef = useRef(servers);
  serversRef.current = servers;
  const groupIds = useCallback((id: string) => {
    return groupsOf(serversRef.current, statusesRef.current).find((g) => g.ids.includes(id))?.ids ?? [];
  }, []);

  return useMemo(() => ({ statuses, errors, load, groupIds }), [statuses, errors, load, groupIds]);
}
