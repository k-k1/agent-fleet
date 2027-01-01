import { useCallback, useEffect, useRef, useState } from "react";
import { useTenantStore } from "../../../core/store/tenant.ts";
import { useWorkspaceStore } from "../../../core/store/workspace.ts";
import type { ConnectionsStatus } from "../../../types/session.ts";
import type { AccessPhase } from "../agents/agentAccess.ts";
import { isOk } from "../api.ts";
import { useConnections } from "../parts/useConnections.ts";
import { getGitOAuthAvailability, getGlobalGitIdentity, type GitIdentity, type GitOAuthAvailability } from "./connectApi.ts";
import { ADD_CONNECTION, isConnectPage } from "./connectPages.ts";

/** What the rail and the pages of the Connections scope know. Each part has a read of its own, and none
 *  waits for another. */
export interface ConnectAccess {
  /** Whether the connections are known. */
  phase: AccessPhase;
  /** Set only while `phase` is "ok". */
  conns: ConnectionsStatus | null;
  identityPhase: AccessPhase;
  /** The default commit identity; set only while `identityPhase` is "ok". */
  identity: GitIdentity | null;
  setIdentity: (id: GitIdentity) => void;
  /** The tenant's OAuth apps, which the Control Plane knows with the workspace stopped too. Null while it is
   *  not known, and then nothing may be withheld for the want of an app. */
  apps: Record<string, GitOAuthAvailability> | null;
  /** The answer about the apps is still out. */
  appsPending: boolean;
  /** Reads the connections again after a change. */
  reload: () => void;
  /** Reads everything again. */
  refresh: () => Promise<void>;
}

const RETRY_MS = 1200;

/** Reads once `on`, again when `who` changes and when asked to. An answer for another tenant or member is
 *  never shown, and a failed read keeps an answer already there. */
function useAnswer<T>(on: boolean, who: string, read: () => Promise<T | null>): { value: T | null; phase: "checking" | "failed" | "ok"; set: (v: T) => void; again: () => void } {
  const [got, setGot] = useState<{ who: string; value: T | null; failed: boolean } | null>(null);
  const [n, setN] = useState(0);
  const mine = got?.who === who ? got : null;
  // The read whose answer counts. A value that was just saved counts more than a read that began before it.
  const latest = useRef(0);
  useEffect(() => {
    if (!on) return;
    const me = ++latest.current;
    let timer: ReturnType<typeof setTimeout> | undefined;
    // An Agent that is still starting answers 502 for a moment.
    const attempt = (left: number) =>
      void read()
        .catch(() => null)
        .then((value) => {
          if (latest.current !== me) return;
          if (value !== null) setGot({ who, value, failed: false });
          else if (left > 0) timer = setTimeout(() => attempt(left - 1), RETRY_MS);
          else setGot((cur) => (cur?.who === who && cur.value !== null ? cur : { who, value: null, failed: true }));
        });
    attempt(2);
    return () => {
      if (latest.current === me) latest.current++;
      clearTimeout(timer);
    };
  }, [on, who, n, read]);
  return {
    value: mine?.value ?? null,
    phase: mine?.value ? "ok" : mine?.failed ? "failed" : "checking",
    set: useCallback(
      (value: T) => {
        latest.current++;
        setGot({ who, value, failed: false });
      },
      [who],
    ),
    again: useCallback(() => setN((x) => x + 1), []),
  };
}

const readApps = () => getGitOAuthAvailability().then((d) => (isOk(d) ? d : null));
const readIdentity = () => getGlobalGitIdentity().then((d) => (isOk(d) ? { name: d.name || "", email: d.email || "" } : null));

/** One reader for the rail and the page, so the two cannot disagree. Nothing is asked while `active` is
 *  false (another scope is shown). `section` is the page shown: a sign-in can end in another tab while a
 *  page that does not follow it is open, so each page reads the connections again. */
export function useConnectAccess(active: boolean, section: string): ConnectAccess {
  const running = useWorkspaceStore((s) => s.state) === "running";
  const who = useTenantStore((s) => `${s.tenant}|${s.identityRev}`);
  const { conns, reload, refresh: reread, failed } = useConnections();
  const on = active && running;
  const read = useRef<string | null>(null);
  useEffect(() => {
    if (!on) {
      read.current = null;
      return;
    }
    const first = read.current !== who;
    read.current = who;
    if (section === "ops") return; // the page reads the connections itself
    if (first) reload();
    else if (isConnectPage(section) || section === ADD_CONNECTION) void reread();
  }, [on, who, section, reload, reread]);
  const apps = useAnswer(active, who, readApps);
  const identity = useAnswer(on, who, readIdentity);
  const { again: appsAgain } = apps;
  const { again: identityAgain } = identity;
  const refresh = useCallback(async () => {
    reload();
    appsAgain();
    identityAgain();
  }, [reload, appsAgain, identityAgain]);
  const phase: AccessPhase = !running ? "stopped" : failed ? "failed" : conns ? "ok" : "checking";
  return {
    phase,
    conns: phase === "ok" ? conns : null,
    identityPhase: running ? identity.phase : "stopped",
    identity: running ? identity.value : null,
    setIdentity: identity.set,
    apps: apps.value,
    appsPending: apps.phase === "checking",
    reload,
    refresh,
  };
}
