// What the connection status draws and lists (ADR 0162 decision 6): which agent can run on which
// provider, from the live catalogue alone, so what the policy forbids is in neither (ADR 0138 D10a).
import type { MsgKey, t } from "../../../lib/i18n/index.ts";
import { limitRows } from "../../home/glance.ts";
import { loginAccount } from "../parts/loginAccount.ts";
import type { StoredReading } from "../../../app/wsbar/usageReadings.ts";
import { PROVIDER_NAME } from "../items/connections.ts";
import { itemText } from "../items/title.ts";
import { CREDENTIAL_USE } from "../credentials/usableBy.ts";
import { agentRoutes, isNamed, listed, loginRoute, routeState, type AgentAccess, type AgentState } from "./agentAccess.ts";
import { PROVIDER_IDS, type CardKind, type ProviderId } from "./agentPages.ts";
import { payerOf } from "./PayerLabel.tsx";

type Tr = typeof t;

/** One agent and one provider it can run on. */
export interface AgentLink {
  kind: CardKind;
  route: string;
  state: AgentState;
  /** The login or key is kept by this agent alone: another one on the same provider has its own. */
  own: boolean;
  shared: ProviderId | undefined;
}

/** What an agent can run on. Copilot has no login of its own: it runs on the GitHub connection. */
export const linksOf = (kind: CardKind, access: Pick<AgentAccess, "catalog" | "conns">): AgentLink[] =>
  agentRoutes(kind, access.catalog).map(({ route, shared }) => ({
    kind,
    route,
    shared,
    state: routeState(kind, route, access),
    own: !shared && payerOf(route) !== "provided" && route !== "copilot-login",
  }));

/** Agents that share a provider stand next to each other, which keeps the lines apart. */
const MAP_ORDER: readonly CardKind[] = ["codex", "pi", "opencode", "claude", "lcpp", "cursor", "grok", "copilot", "kiro", "agy", "muse"];

export interface MapProvider {
  route: string;
  /** The page its name opens: the shared provider's, or an agent's where the sign-in is its own. */
  page: ProviderId | CardKind;
}

export interface AgentMap {
  agents: CardKind[];
  providers: MapProvider[];
  links: AgentLink[];
}

/** The two sides of the diagram and the lines between them. `sharedOnly` leaves the providers that
 *  two or more agents can use. */
export function agentMap(access: Pick<AgentAccess, "catalog" | "conns">, sharedOnly: boolean): AgentMap {
  const all = MAP_ORDER.filter((k) => listed(k, access.catalog.kinds)).flatMap((k) => linksOf(k, access));
  const takers = (route: string) => all.filter((l) => l.route === route);
  const links = sharedOnly ? all.filter((l) => takers(l.route).length > 1) : all;
  const agents = MAP_ORDER.filter((k) => links.some((l) => l.kind === k));
  const height = (route: string) => {
    const at = links.filter((l) => l.route === route).map((l) => agents.indexOf(l.kind));
    return at.reduce((a, b) => a + b, 0) / at.length;
  };
  const providers = [...new Set(links.map((l) => l.route))]
    .map((route) => ({ route, at: height(route) }))
    .sort((a, b) => a.at - b.at)
    .map(({ route }) => {
      const of = takers(route);
      const shared = of.find((l) => l.shared && isNamed(l.shared, access.catalog))?.shared;
      return { route, page: shared ?? (of.find((l) => l.state === "usable") ?? of[0]).kind };
    });
  return { agents, providers, links };
}

/** A provider by the name its page has, so the diagram, the table and the rail agree. */
export function providerName(tr: Tr, route: string): string {
  const id = PROVIDER_IDS.find((p) => CREDENTIAL_USE[p].routes.includes(route));
  return id ? itemText(tr, PROVIDER_NAME[id]) : tr(("cred.route." + route) as MsgKey);
}

/** What is left of the limit that runs out first, in percent. A subscription's limits say nothing while
 *  its login cannot be used, and a window without a believable figure is not taken for a full one.
 *  `ageSec` dates the figure: some agents report it only with a turn, and a failing read keeps the last
 *  one. It is null when the time is not known. */
export function quotaLeft(
  kind: CardKind,
  access: Pick<AgentAccess, "catalog" | "conns">,
  readings: Record<string, StoredReading>,
  now: number,
  tr: Tr,
): { label: string; pct: number; ageSec: number | null } | null {
  const login = loginRoute(kind);
  if (!login || routeState(kind, login, access) !== "usable") return null;
  const row = limitRows(readings, now, tr).find((r) => r.kind === kind);
  const reading = readings[kind]?.reading;
  // A sign-in elsewhere (an agent's own /login) is known here before the next poll reads its limits.
  const account = loginAccount(access.conns, kind);
  const readFor = (reading?.user ?? reading?.account)?.toLowerCase();
  if (account && readFor && account !== readFor) return null;
  const ageOf = (observedAt: string | undefined) => {
    if (observedAt) return Math.max(0, (now - Date.parse(observedAt)) / 1000);
    // A windowed reading's own age does not date a window: claude's is the last redraw, which repeats
    // old figures, and codex's is the newer of two. agy's and copilot's is the time of the read.
    return reading?.fiveHour || reading?.sevenDay ? null : (row?.ageSec ?? null);
  };
  const left = (row?.windows ?? [])
    .flatMap((w) => (w.pct === null || w.unbacked ? [] : [{ label: w.label, pct: Math.min(100, Math.max(0, 100 - w.pct)), ageSec: ageOf(w.observedAt) }]));
  return left.length > 0 ? left.reduce((a, b) => (b.pct < a.pct ? b : a)) : null;
}
