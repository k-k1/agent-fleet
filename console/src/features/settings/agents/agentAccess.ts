import { useEffect, useMemo, useState } from "react";
import { exhaustedRoutes } from "../../../agents/launchAccess.ts";
import { useTenantStore } from "../../../core/store/tenant.ts";
import { useWorkspaceStore } from "../../../core/store/workspace.ts";
import type { ConnectionsStatus, ProviderConn } from "../../../types/session.ts";
import { CARD_ROUTES, KEY_CARDS, storedKeysOf } from "../credentials/cardTables.ts";
import { allowedRoutesOf, useMemberCatalog, type MemberCatalog } from "../credentials/memberCatalog.ts";
import { connectionsProgress, useConnections } from "../parts/useConnections.ts";
import { CREDENTIAL_USE, usableBy } from "../credentials/usableBy.ts";
import type { EngineMemberRow } from "../../engines/wire.ts";
import { isAgentPage, isProviderPage, PROVIDER_IDS, type CardKind, type ProviderId } from "./agentPages.ts";

export type AccessPhase = "stopped" | "checking" | "failed" | "ok";

/** What the pages of the Agents scope know about the agents: the live catalogue (which the policy and
 *  the member's own switches filter, ADR 0138 D10a) and the connections. */
export interface AgentAccess {
  running: boolean;
  /** Whether the catalogue is known. With no answer no agent is named, rather than every one. */
  phase: AccessPhase;
  catalog: MemberCatalog;
  /** Whether the connections are known. */
  connsPhase: AccessPhase;
  /** Set only while connsPhase is "ok". */
  conns: ConnectionsStatus | null;
  /** Counts the answers of GET /connections, for what has to be asked again with it. */
  answered: number;
  /** The tenant and member the answers are for. */
  identity: string;
  /** Asks for both again. What is drawn stays until the answers are in, or a sign-in under way in a
   *  card would be lost. */
  refresh: () => Promise<void>;
}

/** One reader for the rail and the page, so the two cannot disagree. Nothing is asked while `active`
 *  is false (another scope is shown). */
export function useAgentAccess(active: boolean): AgentAccess {
  const running = useWorkspaceStore((s) => s.state) === "running";
  const { conns, reload, answered, failures, lastOk } = useConnections();
  // Only an answer fetched since this scope opened counts: the shared snapshot may be from before a
  // policy tightened or the member switched an agent off, and a reload that fails keeps it.
  const [base, setBase] = useState(connectionsProgress);
  const [was, setWas] = useState(active);
  if (was !== active) {
    setWas(active);
    setBase(connectionsProgress());
  }
  const on = running && active;
  const { refresh: refreshCatalog, ...cat } = useMemberCatalog(on);
  const identity = useTenantStore((st) => `${st.tenant}|${st.identityRev}`);
  useEffect(() => {
    if (on) reload();
  }, [on, reload, identity]);

  const fresh = on && answered > base.answered && lastOk && !!conns;
  const connsFailed = on && failures > base.failures && !lastOk;
  const refresh = useMemo(
    () => async () => {
      reload();
      await refreshCatalog();
    },
    [reload, refreshCatalog],
  );
  return {
    running,
    phase: !running ? "stopped" : cat.kinds ? "ok" : cat.pending ? "checking" : "failed",
    catalog: cat,
    connsPhase: !running ? "stopped" : fresh ? "ok" : connsFailed ? "failed" : "checking",
    conns: fresh ? conns : null,
    answered,
    identity,
    refresh,
  };
}

/** Agents that are offered only while the policy leaves them a selectable route. */
const NEEDS_A_ROUTE: ReadonlySet<string> = new Set(["pi"]);

/** Whether the catalogue lists the agent with something to show. */
export function listed(kind: string, kinds: MemberCatalog["kinds"]): boolean {
  const live = kinds?.get(kind);
  return !!live && (!NEEDS_A_ROUTE.has(kind) || !!live.routes?.length);
}

/** Whether the agent or the shared provider has a page. "off" is an agent the policy allows and the member
 *  switched off: its page is the switch alone. "absent" covers what the policy forbids, and says no more
 *  than that (D10a); a provider is absent when no agent can use it. */
export type PageOffer = "on" | "off" | "absent" | "unknown";

export function pageOffer(key: CardKind | ProviderId, catalog: Pick<MemberCatalog, "kinds" | "addable" | "off">): PageOffer {
  if (!catalog.kinds) return "unknown";
  if (isProviderPage(key)) return usableBy(CREDENTIAL_USE[key], catalog.kinds).length > 0 ? "on" : "absent";
  const kind = key;
  if (listed(kind, catalog.kinds)) return "on";
  if (catalog.off.has(kind)) return "off";
  // A connection the policy allows only on an approved host is offered before one is stored there.
  return (CARD_ROUTES[kind] ?? []).some((r) => catalog.addable.has(r)) ? "on" : "absent";
}

/** Whether the agent or provider may be named: only once the catalogue says that the policy allows it (D10a). */
export const isNamed = (key: CardKind | ProviderId, catalog: Pick<MemberCatalog, "kinds" | "addable" | "off">): boolean =>
  ["on", "off"].includes(pageOffer(key, catalog));

export type AgentState = "usable" | "connected" | "attention" | "used-up" | "none" | "off" | "unknown";

/** The route of the agent's own login, which is what `expired` of its connection is about. Pi has none
 *  here: GET /connections does not know its login, and the Agent checks it before it counts the route
 *  as usable. */
export const loginRoute = (kind: CardKind) => CARD_ROUTES[kind]?.find((r) => /-(login|subscription)$/.test(r));
const connOf = (kind: CardKind, conns: ConnectionsStatus | null) => conns?.[kind as keyof ConnectionsStatus] as ProviderConn | undefined;

/** The shared provider a route's credential is on, when the agent does not keep its own copy (Codex and
 *  its OpenAI key). */
export const sharedProviderOf = (kind: string, route: string): ProviderId | undefined =>
  PROVIDER_IDS.find((id) => CREDENTIAL_USE[id].kinds.includes(kind) && CREDENTIAL_USE[id].routes.includes(route));

/** What an agent can run on, out of the live catalogue: one the policy forbids is not among them (ADR 0138
 *  D10a). The agent's own come first; the order is otherwise the catalogue's. */
export function agentRoutes(kind: CardKind, catalog: Pick<MemberCatalog, "kinds">): { route: string; shared: ProviderId | undefined }[] {
  const live = catalog.kinds?.get(kind);
  return [...new Set([...allowedRoutesOf(live), ...exhaustedRoutes(live).map((p) => p.route)])]
    .map((route) => ({ route, shared: sharedProviderOf(kind, route) }))
    .sort((a, b) => Number(!!a.shared) - Number(!!b.shared));
}

/** The state of one route of an agent. The Agent counts a login as usable while its file is there, so
 *  whether it has expired is only in the connections, and the login says nothing before they are in. */
export function routeState(kind: CardKind, route: string, access: Pick<AgentAccess, "catalog" | "conns">): AgentState {
  const live = access.catalog.kinds?.get(kind);
  const login = route === loginRoute(kind);
  if (login && connOf(kind, access.conns)?.expired) return "attention";
  if (exhaustedRoutes(live).some((p) => p.route === route)) return "used-up";
  if (!live?.usableRoutes || (login && !access.conns)) return "unknown";
  return live.usableRoutes.includes(route) ? "usable" : "none";
}

/** Whether the rail lists the agent apart from those in use. The connections do not have to be in for
 *  it, or most agents would move from one group to the other as they arrive. */
export function isIdle(kind: CardKind, access: Pick<AgentAccess, "catalog" | "conns">): boolean {
  const state = agentState(kind, access);
  return state === "none" || state === "off" || (state === "unknown" && access.catalog.kinds?.get(kind)?.usableRoutes?.length === 0);
}

/** What the rail and the overview say of an agent that has a page. */
export function agentState(kind: CardKind, access: Pick<AgentAccess, "catalog" | "conns">): AgentState {
  const offer = pageOffer(kind, access.catalog);
  if (offer === "off") return "off";
  if (offer !== "on") return "unknown";
  const conn = connOf(kind, access.conns);
  if (conn?.expired) return "attention";
  const live = access.catalog.kinds?.get(kind);
  const usable = live?.usableRoutes;
  // A login that may have expired leaves the agent's state open, whatever else it can run on.
  if (usable?.length) return usable.some((r) => routeState(kind, r, access) === "unknown") ? "unknown" : "usable";
  // A budget that resets by itself is nothing the member can connect.
  if (usable && exhaustedRoutes(live).length > 0) return "used-up";
  // A sign-in that has expired leaves no usable route either, and only the connections tell the two apart.
  if (usable && !access.conns) return "unknown";
  if (usable || !live) return "none";
  // The Agent could not tell in time: only a connection that is there says anything.
  return conn?.connected ? "usable" : "unknown";
}

/** What the rail says of a shared provider. A key is "connected" once it is stored: which agents run on
 *  it also hangs on their own settings (opencode's billing choice). `engines` is null while not known. */
export function providerState(id: ProviderId, { catalog, conns }: Pick<AgentAccess, "catalog" | "conns">, engines: readonly EngineMemberRow[] | null): AgentState {
  const use = CREDENTIAL_USE[id];
  const takers = usableBy(use, catalog.kinds);
  if (takers.length === 0) return "unknown";
  const key = KEY_CARDS[id];
  if (key) {
    const stored = storedKeysOf(conns);
    if (!stored) return "unknown";
    return key.presets.some((p) => stored.includes(p.env)) ? "connected" : "none";
  }
  // llama.cpp runs on the member's own server instead while one is set, so its usable routes do not say
  // that there is no engine.
  if (id === "af-engine") return engines ? (engines.some((r) => r.api === "chat") ? "usable" : "none") : "unknown";
  const usable = takers.map((k) => catalog.kinds?.get(k)?.usableRoutes);
  if (usable.some((r) => r?.some((x) => use.routes.includes(x)))) return "usable";
  return usable.includes(undefined) ? "unknown" : "none";
}

/** What the rail says of a page of the scope. */
export const pageState = (key: string, access: AgentAccess, engines: readonly EngineMemberRow[] | null): AgentState =>
  isAgentPage(key) ? agentState(key, access) : isProviderPage(key) ? providerState(key, access, engines) : "unknown";
