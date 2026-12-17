// The sign-in statuses of every OAuth server on the MCP tab, read in one place, so that servers
// sharing one grant (ADR 0146 decision 4) can be shown as one panel and refreshed together. The
// Agent says which servers share a grant (OAuthStatus.grantGroup); nothing here guesses it from
// the definitions, because whether a group fits one sign-in is the Agent's call.
import { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState } from "react";
import { errText } from "../../../core/api/client.ts";
import type { McpServer } from "./mcpWire.ts";
import { fetchOAuthStatus } from "./mcpOAuthApi.ts";
import { EXCHANGE_RECHECKS, EXCHANGE_RECHECK_MS, signInFinished } from "./mcpOAuth.ts";
import type { OAuthStatus } from "./mcpOAuth.ts";
import { onSignInDone } from "./mcpOAuthSignal.ts";
import type { SignInDone } from "./mcpOAuthSignal.ts";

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

// panelServer picks the member the group panel shows the grant through, and says when no member
// can start a sign-in from the panel. A sign-in asks for the enabled members only, and the Agent
// reads the grant's state off the member it is asked about, so Sign in and step-up run through an
// enabled member the grant covers. Without one the panel still shows the state (and offers
// Disconnect): "off" when every member is switched off, "rows" when members are on but none is
// covered, so each uncovered row carries its own fix.
export function panelServer(
  members: McpServer[],
  statuses: Record<string, OAuthStatus>,
): { rep: McpServer; block?: "off" | "rows" } {
  const covered = (s: McpServer) => !statuses[s.id]?.setChange;
  // A member whose own tool asked for more (a step-up) still carries the shared sign-in; one that
  // asked for nothing is the better face of it.
  const ok =
    members.find((s) => s.enabled && covered(s) && statuses[s.id]?.state !== "needs_more_permission") ??
    members.find((s) => s.enabled && covered(s));
  if (ok) return { rep: ok };
  return { rep: members.find(covered) ?? members[0]!, block: members.some((s) => s.enabled) ? "rows" : "off" };
}

export interface SignInNotice {
  server: string;
  outcome: SignInDone["outcome"];
}

export interface OAuthBoard {
  statuses: Record<string, OAuthStatus>;
  errors: Record<string, string>;
  // load reads one server's status. When a newer read of the same server began meanwhile, the
  // answer is the newer one's, so a caller never judges by a read older than its own.
  load: (id: string) => Promise<OAuthStatus | null>;
  // loadAll re-reads every OAuth server: a sign-in or a disconnect can change which servers share a
  // grant, so the readers cannot be picked from the groups drawn before it.
  loadAll: () => Promise<Record<string, OAuthStatus | null>>;
  // A sign-in was started from this tab for `id` and has not been seen to finish: until then a
  // window focus, or a completion notice naming `id`, re-reads everything, whichever row or panel
  // started it (it may be gone by then).
  markPending: (id: string) => void;
  clearPending: (id: string) => void;
  // onNotice is told, after the re-read, what the statuses are now: once per notice for a pending
  // sign-in that has not ended (finished false; a failure notice met during the exchange only once
  // it is over), and once when a read finds the sign-in ended (finished true, outcome "ok", whichever
  // read found it: signInFinished against the grant it started from, since a re-sign-in from a
  // connected server reads "connected" before and after). Notices for any other server are not acted on.
  onNotice: (cb: (n: SignInNotice, all: Record<string, OAuthStatus | null>, finished: boolean) => void) => () => void;
}

export const OAuthBoardContext = createContext<OAuthBoard | null>(null);
export const useOAuthBoard = () => useContext(OAuthBoardContext);

// A sign-in started from this tab: until when it is awaited, and the status it started from.
interface PendingSignIn {
  until: number;
  was?: OAuthStatus;
}

const PENDING_MS = 11 * 60_000; // the Agent keeps a started sign-in for 10 minutes

// useOAuthBoardState owns the statuses of the OAuth servers in `servers`. It re-reads all of them
// when the set of such servers, anything of theirs a status depends on (including the client and
// scopes a tenant fetch can change), or `epoch` (the tenant fetch the list came from) changes: a
// switched on/off definition or a tenant fetch moves a member in or out of its group, or into
// another one. Statuses are kept with the signature they were read for and are not shown for any
// other, so no render pairs a new list with answers about the old one.
export function useOAuthBoardState(servers: McpServer[], enabled: boolean, epoch = 0): OAuthBoard {
  const active = servers.filter(isOAuthServer);
  const sig = enabled
    ? active
        .map((s) => [s.id, s.enabled, s.url, s.origin, s.scopes?.join(" "), s.oauthClient?.issuer, s.oauthClient?.clientId, s.oauthClient?.confidential].join("\u0001"))
        .join("\u0002") +
      "\u0003" +
      epoch
    : "";
  const sigRef = useRef(sig);
  sigRef.current = sig;
  const [store, setStore] = useState<{ sig: string; st: Record<string, OAuthStatus>; err: Record<string, string> }>({ sig, st: {}, err: {} });
  const shown = store.sig === sig ? store : null;

  const live = useRef(true);
  useEffect(() => {
    live.current = true;
    return () => {
      live.current = false;
    };
  }, []);
  const seq = useRef<Record<string, number>>({});
  const newest = useRef<Record<string, Promise<OAuthStatus | null>>>({});

  const load = useCallback((id: string): Promise<OAuthStatus | null> => {
    const forSig = sigRef.current;
    const mine = (seq.current[id] = (seq.current[id] ?? 0) + 1);
    const p = (async (): Promise<OAuthStatus | null> => {
      // A transport failure is this server's read error, shown with its reload button; it must not
      // reject loadAll and take the other servers' answers with it.
      let r: Awaited<ReturnType<typeof fetchOAuthStatus>>;
      try {
        r = await fetchOAuthStatus(id);
      } catch (e) {
        r = { error: e instanceof Error ? e.message : String(e) };
      }
      if (!live.current || forSig !== sigRef.current) return null; // another definition set now
      if (mine !== seq.current[id]) return (await newest.current[id]) ?? null;
      setStore((prev) => {
        const base = prev.sig === forSig ? prev : { sig: forSig, st: {}, err: {} };
        if ("error" in r) return { ...base, err: { ...base.err, [id]: errText(r.error) } };
        const { [id]: _drop, ...err } = base.err;
        return { ...base, st: { ...base.st, [id]: r }, err };
      });
      return "error" in r ? null : r;
    })();
    newest.current[id] = p;
    return p;
  }, []);

  const serversRef = useRef(servers);
  serversRef.current = servers;
  // Keep the starting status so later reads can distinguish a new grant from the old one.
  // One entry per sign-in started from this tab, replaced by the next start: what a notice, a re-read
  // or a timer decides is applied only while its entry is still the one in the map, so an earlier
  // sign-in's late read never ends a later one, and each sign-in ends once.
  const pending = useRef(new Map<string, PendingSignIn>());
  const statusesRef = useRef<Record<string, OAuthStatus>>({});
  const listeners = useRef(new Set<(n: SignInNotice, all: Record<string, OAuthStatus | null>, finished: boolean) => void>());
  const loadAll = useCallback(async () => {
    const ids = serversRef.current.filter(isOAuthServer).map((s) => s.id);
    // Only the sign-ins awaited when the read began are judged by it: one started while it was out
    // began from a grant this answer may already have replaced.
    const began = new Map(pending.current);
    const got = await Promise.all(ids.map((id) => load(id)));
    const all = Object.fromEntries(ids.map((id, i) => [id, got[i] ?? null]));
    // Finished = a connected grant that is not the one it started with, and no sign-in still held by
    // the Agent (a re-sign-in begun from a connected server reads connected + pending until it ends).
    // Whichever read sees it (a notice's, a focus re-read, a regroup) tells the listeners, once: the
    // notice that would have said it may have been dropped as made up, or may never come.
    for (const [id, p] of began) {
      if (pending.current.get(id) !== p || !signInFinished(all[id], p.was)) continue;
      pending.current.delete(id);
      listeners.current.forEach((cb) => cb({ server: id, outcome: "ok" }, all, true));
    }
    return all;
  }, [load]);

  useEffect(() => {
    if (sig) void loadAll();
  }, [sig, loadAll]);

  const markPending = useCallback(
    (id: string) => {
      pending.current.set(id, { until: Date.now() + PENDING_MS, was: statusesRef.current[id] });
    },
    [],
  );
  const clearPending = useCallback((id: string) => void pending.current.delete(id), []);
  const isPending = (id?: string) => {
    const now = Date.now();
    for (const [k, p] of pending.current) if (p.until <= now) pending.current.delete(k);
    return id === undefined ? pending.current.size > 0 : pending.current.has(id);
  };
  const onNotice = useCallback((cb: (n: SignInNotice, all: Record<string, OAuthStatus | null>, finished: boolean) => void) => {
    listeners.current.add(cb);
    return () => void listeners.current.delete(cb);
  }, []);

  // A call made from a CLI session can be refused (or stop being refused) while this tab is open; the
  // status carries the last refusal, so coming back to the tab re-reads it, at most every 10 s.
  const lastFocusRead = useRef(0);
  useEffect(() => {
    if (!enabled) return;
    const wake = () => {
      if (document.visibilityState === "hidden") return;
      const now = Date.now();
      if (isPending() || now - lastFocusRead.current > 10_000) {
        lastFocusRead.current = now;
        void loadAll();
      }
    };
    // A notice is a hint, never proof: acted on only for a sign-in this tab started (anyone can open
    // a made-up return URL), and the answer is the status read after it.
    let listening = true;
    const timers = new Set<ReturnType<typeof setTimeout>>();
    const settle = (d: SignInNotice, entry: PendingSignIn, tries: number) =>
      void loadAll().then((all) => {
        // Gone: this read (or another) ended it, or a later start replaced it.
        if (!listening || pending.current.get(d.server) !== entry) return;
        const st = all[d.server];
        // A failure notice read while the Agent exchanges a code, or with the status unreadable, is
        // not decided yet: the outcome may never be told again (the Control Plane can give up on the
        // callback before the Agent has), so the statuses are read again, while this sign-in is
        // still the one awaited.
        if (d.outcome !== "ok" && (!st || st.exchanging) && tries > 0) {
          const t = setTimeout(() => {
            timers.delete(t);
            if (pending.current.get(d.server) === entry) settle(d, entry, tries - 1);
          }, EXCHANGE_RECHECK_MS);
          timers.add(t);
          return;
        }
        listeners.current.forEach((cb) => cb(d, all, false));
      });
    const off = onSignInDone((d) => {
      if (!isPending(d.server)) return;
      // loadAll drops a finished sign-in from `pending`, so the grant it started from is read first.
      settle(d, pending.current.get(d.server)!, EXCHANGE_RECHECKS);
    });
    window.addEventListener("focus", wake);
    document.addEventListener("visibilitychange", wake);
    return () => {
      listening = false;
      timers.forEach(clearTimeout);
      off();
      window.removeEventListener("focus", wake);
      document.removeEventListener("visibilitychange", wake);
    };
  }, [enabled, loadAll]);

  const statuses = shown?.st ?? EMPTY_ST;
  statusesRef.current = statuses;
  const errors = shown?.err ?? EMPTY_ERR;
  return useMemo(
    () => ({ statuses, errors, load, loadAll, markPending, clearPending, onNotice }),
    [statuses, errors, load, loadAll, markPending, clearPending, onNotice],
  );
}

const EMPTY_ST: Record<string, OAuthStatus> = {};
const EMPTY_ERR: Record<string, string> = {};
