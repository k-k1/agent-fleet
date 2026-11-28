// The sign-in statuses of every OAuth server on the MCP tab, read in one place, so that servers
// sharing one grant (ADR 0146 decision 4) can be shown as one panel and refreshed together. The
// Agent says which servers share a grant (OAuthStatus.grantGroup); nothing here guesses it from
// the definitions, because whether a group fits one sign-in is the Agent's call.
import { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState } from "react";
import { errText } from "../../../core/api/client.ts";
import type { McpServer } from "./mcpWire.ts";
import { fetchOAuthStatus } from "./mcpOAuthApi.ts";
import type { OAuthStatus } from "./mcpOAuth.ts";
import { onSignInDone } from "./mcpOAuthSignal.ts";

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

// A group with every member switched off has no member a sign-in can start from (it asks for the
// enabled ones): its panel shows the state and offers Disconnect only.
export const canSignInGroup = (rep: McpServer) => rep.enabled;

export interface OAuthBoard {
  statuses: Record<string, OAuthStatus>;
  errors: Record<string, string>;
  // load reads one server's status. The answer is dropped when a newer read of it began meanwhile.
  load: (id: string) => Promise<OAuthStatus | null>;
  // loadAll re-reads every OAuth server: a sign-in or a disconnect can change which servers share a
  // grant, so the readers cannot be picked from the groups drawn before it.
  loadAll: () => Promise<Record<string, OAuthStatus | null>>;
  // A sign-in was started from this tab and has not been seen to finish: until then a window focus
  // or a completion notice re-reads everything, whichever row or panel started it (it may be gone).
  markPending: () => void;
}

export const OAuthBoardContext = createContext<OAuthBoard | null>(null);
export const useOAuthBoard = () => useContext(OAuthBoardContext);

// useOAuthBoardState owns the statuses of the OAuth servers in `servers`. It re-reads all of them
// when the set of such servers, anything of theirs a status depends on, or `epoch` (the tenant
// fetch the list came from) changes: a switched on/off definition or a tenant fetch moves a member
// in or out of its group, or into another one. The statuses are dropped at that moment, so no
// panel built from the old answers can be acted on while the new ones are on their way.
export function useOAuthBoardState(servers: McpServer[], enabled: boolean, epoch = 0): OAuthBoard {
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

  const serversRef = useRef(servers);
  serversRef.current = servers;
  const loadAll = useCallback(async () => {
    const ids = serversRef.current.filter(isOAuthServer).map((s) => s.id);
    const got = await Promise.all(ids.map((id) => load(id)));
    return Object.fromEntries(ids.map((id, i) => [id, got[i]!]));
  }, [load]);

  const active = servers.filter(isOAuthServer);
  // What a status depends on besides the grant: whether the definition is on, where it points, and
  // the tenant fetch it came from. Re-reading on every registry reload would repeat N reads per toggle.
  const sig = enabled ? active.map((s) => [s.id, s.enabled, s.url, s.origin].join("\u0001")).join("\u0002") + "\u0003" + epoch : "";
  const sigSeen = useRef("");
  useEffect(() => {
    if (sigSeen.current !== sig) {
      sigSeen.current = sig;
      // Reads in flight were asked about the old definitions.
      seq.current = Object.fromEntries(Object.keys(seq.current).map((k) => [k, (seq.current[k] ?? 0) + 1]));
      setStatuses({});
      setErrors({});
    }
    if (sig) void loadAll();
  }, [sig, loadAll]);

  // A sign-in started here finishes in another tab; this is the only thing that tells the board.
  const pendingUntil = useRef(0);
  const markPending = useCallback(() => {
    pendingUntil.current = Date.now() + 11 * 60_000; // the Agent keeps a started sign-in for 10 minutes
  }, []);
  useEffect(() => {
    if (!enabled) return;
    const wake = () => {
      if (Date.now() < pendingUntil.current && document.visibilityState !== "hidden") void loadAll();
    };
    // Only a notice we are waiting for is a hint to read (anyone can open a made-up return URL).
    const off = onSignInDone(() => {
      if (Date.now() < pendingUntil.current) void loadAll();
    });
    window.addEventListener("focus", wake);
    document.addEventListener("visibilitychange", wake);
    return () => {
      off();
      window.removeEventListener("focus", wake);
      document.removeEventListener("visibilitychange", wake);
    };
  }, [enabled, loadAll]);

  return useMemo(() => ({ statuses, errors, load, loadAll, markPending }), [statuses, errors, load, loadAll, markPending]);
}
