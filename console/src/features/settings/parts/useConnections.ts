import { useCallback } from "react";
import { create } from "zustand";
import { getConnections } from "../connect/connectApi.ts";
import { isOk } from "../api.ts";
import { loginAccount } from "./loginAccount.ts";
import { useTenantStore } from "../../../core/store/tenant.ts";
import { dropUsageAnswers, refreshUsage } from "../../../app/wsbar/usageAll.ts";
import { dropUsageReadings, readingsFor, useUsageReadings } from "../../../app/wsbar/usageReadings.ts";
import { useWorkspaceStore } from "../../../core/store/workspace.ts";
import { useSettingsUI } from "../store.ts";
import type { ConnectionsStatus, ProviderConn } from "../../../types/session.ts";

// useConnections: the shared api/connections loader for the settings tabs. Keeps a
// local copy (null = loading) and, on reload, notifies global listeners (onboarding
// card, repo launch filter) via bumpConn so they refetch after a connect/disconnect.
// Used by useAgentAccess / useConnectAccess / OpsCards instead of each re-implementing the same fetch.
//
// Failure handling (the "connected but the card still says not connected" bug): a
// transient CP 502 — api() resolves it as {error:{code:http_5xx}} — must NOT become the
// displayed truth of a one-shot fetch (the ws-boot-view lesson). Retry a couple of
// times, and never downgrade an already-loaded snapshot to {}: stale-but-real beats
// wrongly-empty, which flipped every card to "not connected" (「未接続」) right after a
// successful connect.
//
// The last good snapshot lives in a module-level store, not in component state: reopening a
// tab draws from it at once and the refetch replaces it in place, instead of every mount
// starting from null and waiting out the whole GET /connections again. It is only ever
// replaced by a real answer (or set to {} when nothing was ever loaded), never cleared by a
// failure; resetConnectionsCache() is for when the workspace it described is gone.
// answered / failures count the fetches that came back with an answer, and the reloads that gave
// up, so a consumer that must not show a snapshot from before it mounted (the Agents scope: a
// policy may have tightened since) can tell a fresh answer from the cached one.
// lastOk says whether the latest reload to finish came back with an answer.
const useConnectionsCache = create<{
  conns: ConnectionsStatus | null;
  failed: boolean;
  answered: number;
  failures: number;
  lastOk: boolean;
}>(() => ({ conns: null, failed: false, answered: 0, failures: 0, lastOk: false }));

// Request generation, at the same scope as the snapshot: the latest reload from ANY consumer
// wins, and a reset invalidates every request still out, so a slow GET from an earlier mount
// (or from before a workspace stop) can neither overwrite a newer state nor repopulate the
// cleared cache.
let connSeq = 0;
// Snapshots are published in the order their requests started: a reload and a quiet refresh can
// both be out under one generation, and the older answer must not replace the newer one.
let reqSeq = 0;
let publishedSeq = 0;
const publishable = (started: number): boolean => {
  if (started < publishedSeq) return false;
  publishedSeq = started;
  return true;
};

// resetSeq counts the resets alone: a write's answer is put into the snapshot only while no
// reset came after the write started (patch), so the answer of a workspace that is gone cannot
// refill the cleared cache.
let resetSeq = 0;
/** The reset count now, for a writer to mark where its write began (useConnections().patch). */
export const connectionsResetSeq = (): number => resetSeq;

// What writes answered for one entry (patch), each with the request order it took. A GET that
// started before a write and publishes after it carries the state from before the write for that
// entry and current state for the rest: the write's answer is laid over that entry alone. A GET
// that started after a write has seen it, so publishing one drops the write.
const patches = new Map<string, { seq: number; value: ProviderConn }>();
const withPatches = (d: ConnectionsStatus, started: number): ConnectionsStatus => {
  let out = d;
  for (const [key, p] of patches) {
    if (p.seq > started) out = { ...out, [key]: p.value };
    else patches.delete(key);
  }
  return out;
};

export function resetConnectionsCache() {
  connSeq++;
  resetSeq++;
  patches.clear();
  useConnectionsCache.setState({ conns: null, failed: false });
  useConnectionsCache.setState((s) => ({ failures: s.failures + 1, lastOk: false }));
}

// Any path that takes the Agent away (stop, restart, recreate) clears the snapshot, whether or
// not a tab that uses it is mounted. The guard is for tests that stub the store.
useWorkspaceStore.subscribe?.((s, prev) => {
  if (s.state !== "running" && prev.state === "running") resetConnectionsCache();
});

// A subscription's limits belong to one login. When an agent's changes, what was read for the former
// one is dropped, its answers still out included, and the limits are read again. The last login seen
// outlives a cleared snapshot, so a sign-in while the workspace restarted is noticed too. At the first
// one seen there is nothing to compare with, and the login may have changed since the limits were read:
// a reading stays only when it names the same account.
const LIMITED = ["claude", "codex", "muse", "agy", "copilot"] as const;
const lastLogin = new Map<string, string>();
useConnectionsCache.subscribe((s, prev) => {
  if (!s.conns || s.conns === prev.conns) return;
  for (const kind of LIMITED) {
    const c = s.conns[kind];
    if (!c) continue;
    const login = JSON.stringify([!!c.connected, loginAccount(s.conns, kind)]);
    const was = lastLogin.get(kind);
    lastLogin.set(kind, login);
    if (was === login) continue;
    const { tenant } = useTenantStore.getState();
    if (was === undefined) {
      const r = readingsFor(useUsageReadings.getState(), tenant)[kind]?.reading;
      const readFor = (r?.user ?? r?.account ?? "").toLowerCase();
      if (!r?.ok || (readFor && readFor === loginAccount(s.conns, kind))) continue;
    }
    dropUsageAnswers(kind);
    dropUsageReadings(kind);
    void refreshUsage(tenant, kind);
  }
});

// Switching tenant or member does not reload the page: the old snapshot (account emails and
// all) must not show under the new one, and its requests still out must not land.
useTenantStore.subscribe?.((s, prev) => {
  if (s.tenant !== prev.tenant || s.identityRev !== prev.identityRev) {
    resetConnectionsCache();
    lastLogin.clear(); // another member's logins are not a change of these
  }
});

export function useConnections() {
  const bumpConn = useSettingsUI((s) => s.bumpConn);
  const conns = useConnectionsCache((s) => s.conns);
  const failed = useConnectionsCache((s) => s.failed);
  const setConns = useCallback(
    (v: ConnectionsStatus | ((prev: ConnectionsStatus | null) => ConnectionsStatus)) =>
      useConnectionsCache.setState((s) => ({ conns: typeof v === "function" ? v(s.conns) : v, failed: false })),
    [],
  );
  const reload = useCallback(() => {
    const id = ++connSeq; // a newer reload wins over an older retry chain
    // Nothing loaded and every retry failed: consumers still get {} (they treat it as "no
    // data"), but `failed` tells the Agents tab this is not an answer, so it shows a retryable
    // error instead of "not connected".
    // A request that started after this attempt and has already published is a newer answer than
    // this failure: marking the page failed would take every card down under a snapshot that is on
    // screen and fresher than the failure.
    const giveUp = (started: number) => {
      if (publishedSeq > started) return;
      useConnectionsCache.setState((s) => ({ ...(s.conns ? s : { conns: {}, failed: true }), failures: s.failures + 1, lastOk: false }));
    };
    const attempt = (retriesLeft: number) => {
      // A newer reload or a reset came while a retry waited: its answer would be dropped.
      if (id !== connSeq) return;
      const started = ++reqSeq;
      getConnections()
        .then((d) => {
          if (id !== connSeq) return;
          if (isOk(d)) {
            if (!publishable(started)) return;
            setConns(withPatches(d, started));
            useConnectionsCache.setState((s) => ({ answered: s.answered + 1, lastOk: true }));
            return;
          }
          if (retriesLeft > 0) setTimeout(() => attempt(retriesLeft - 1), 1200);
          else giveUp(started);
        })
        .catch(() => {
          if (id !== connSeq) return;
          if (retriesLeft > 0) setTimeout(() => attempt(retriesLeft - 1), 1200);
          else giveUp(started);
        });
    };
    attempt(2);
    bumpConn();
  }, [bumpConn, setConns]);
  // refresh is a quiet, single GET /connections for a card asking again about state that changed
  // on the Agent's side alone: it tells no global listener, and a failure changes nothing on the
  // page (lastOk / failures are what take every card down), it only resolves false. It does not
  // take a new request generation, so a reload already out is not cancelled by it, and its
  // answer is dropped when a reload started after it.
  const refresh = useCallback((): Promise<boolean> => {
    const id = connSeq;
    const started = ++reqSeq;
    return getConnections()
      .then((d) => {
        if (id !== connSeq || !isOk(d)) return false;
        if (!publishable(started)) return true; // a newer answer is already on the page
        setConns(withPatches(d, started));
        useConnectionsCache.setState((s) => ({ answered: s.answered + 1, lastOk: true }));
        return true;
      })
      .catch(() => false);
  }, [setConns]);
  // patch puts what a write answered for one entry into the snapshot at once, unless the snapshot
  // was reset since the write began (`since`, from connectionsResetSeq) or holds nothing. A GET
  // still out from before the write keeps it (withPatches): without that, the state from before
  // the write would come back, and an add's second request may never answer with a list to
  // correct it. Other entries in that GET are published as usual.
  const patch = useCallback(
    (key: string, value: ProviderConn, since: number) => {
      if (since !== resetSeq || !useConnectionsCache.getState().conns) return;
      patches.set(key, { seq: ++reqSeq, value });
      useConnectionsCache.setState((s) => (s.conns ? { conns: { ...s.conns, [key]: value }, failed: false } : s));
    },
    [],
  );
  const answered = useConnectionsCache((s) => s.answered);
  const failures = useConnectionsCache((s) => s.failures);
  const lastOk = useConnectionsCache((s) => s.lastOk);
  return { conns, reload, refresh, patch, failed, answered, failures, lastOk };
}

/** The answered / failures counters now, for a consumer to mark where its mount began. */
export const connectionsProgress = (): { answered: number; failures: number } => {
  const s = useConnectionsCache.getState();
  return { answered: s.answered, failures: s.failures };
};
