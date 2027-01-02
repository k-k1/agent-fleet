// What the member may launch under the credential policy (ADR 0138 D10a, D11b), from the live,
// policy-filtered kind catalogue (GET /agents/kinds, read by memberCatalog.ts). Pure functions
// over that answer, so the launch dialog, the repo quick-launch, the schedule editor and the
// assistant's backend order all decide the same way. Nothing here imports a store or the API
// client: registry-level code is imported by most screens and their tests.
import { AGENTS, type AvailCtx } from "./registry.ts";
import type { SessionKind } from "./kindTable.ts";

/** One kind of the live catalogue, as far as launching reads it. */
export interface LiveKindAccess {
  kind: string;
  /** Selectable routes the policy allows. */
  routes?: string[];
  /** Routes the kind runs on with no selection, narrowed to the allowed ones. */
  fixedRoutes?: string[];
  /** Allowed routes whose credential the Workspace holds now; absent when the kind cannot tell. */
  usableRoutes?: string[];
  /** The provided routes among `routes` (ADR 0129 Q2). */
  providedRoutes?: ProvidedRouteAccess[];
  /** The kind's assistant chat backend is offered (absent: the kind has none). */
  chat?: boolean;
  /** False for a backend that runs no assistant chat, only the AI-assist one-shots. */
  assistantChat?: boolean;
}

/** What the launch dialog shows of a provided route: the only models it takes, and what is left of
 *  this month's budget in micro-USD at list price (an estimate). */
export interface ProvidedRouteAccess {
  route: string;
  models: string[];
  remainingMicro: number;
  /** When the budget month turns over, RFC3339. */
  reset: string;
  /** Each priced model's smallest one-call reservation; absent from an older Agent or Control
   *  Plane, and then no model is judged. */
  reservations?: { model: string; minMicro: number }[];
  /** The month's budget is used up: the route is not among `routes`, and is listed only to say
   *  when it resets. Never a route to launch on. */
  exhausted?: boolean;
}

/** The least one call of model reserves when that is more than what is left of the budget, so no
 *  call of it can be admitted; undefined when it may still be. */
export function unaffordableMin(p: ProvidedRouteAccess, model: string): number | undefined {
  const min = p.reservations?.find((r) => r.model === model)?.minMicro;
  return min !== undefined && min > p.remainingMicro ? min : undefined;
}

/** The used-up provided routes of one kind. */
export function exhaustedRoutes(k: LiveKindAccess | undefined): ProvidedRouteAccess[] {
  return (k?.providedRoutes ?? []).filter((p) => p.exhausted && !(k?.routes ?? []).includes(p.route));
}

export type LiveKinds = ReadonlyMap<string, LiveKindAccess>;

/** A kind no launch menu offers because nothing of it is usable and a provided route of it is used
 *  up: whoever leaves it out has to say why, or it just disappears. */
export interface UsedUpKind {
  kind: string;
  route: ProvidedRouteAccess;
}

export function usedUpKinds(live: LiveKinds | null | undefined): UsedUpKind[] {
  return Object.keys(AGENTS).flatMap((kind) => {
    const k = live?.get(kind);
    if (k?.usableRoutes?.length !== 0) return [];
    return exhaustedRoutes(k).slice(0, 1).map((route) => ({ kind, route }));
  });
}

/** A saved default route (agentLaunchDefaults[kind].route). */
export interface RouteSel {
  route: string;
  connection?: string;
}

/** A saved default as the Agent reads it (sessionx defaultRouteOf): trimmed, and none at all
 *  without a route. ui-prefs stores whatever was put there. */
export function savedRouteOf(saved: RouteSel | undefined): RouteSel | undefined {
  const route = typeof saved?.route === "string" ? saved.route.trim() : "";
  if (!route) return undefined;
  const connection = typeof saved?.connection === "string" ? saved.connection.trim() : "";
  return connection ? { route, connection } : { route };
}

// The route a create with no selection runs on (AgentDescriptor.noSelectionRoute). A kind without
// one resolves its route from its login (codex, the fixed-route kinds) or per model (opencode), so
// the catalogue's own answer for it is the one to trust.
const noSelectionRoute = (kind: string): string | undefined => AGENTS[kind as SessionKind]?.noSelectionRoute;

// Kinds that run no model are outside the credential policy (the Agent's sessionx.modelKind): a
// policy that cannot be confirmed must not take a shell away.
const MODEL_FREE = new Set(["shell", "ssm"]);

const allowedOf = (k: LiveKindAccess): string[] => [...(k.routes ?? []), ...(k.fixedRoutes ?? [])];

/** Whether the Workspace holds route's credential; true while the kind cannot tell. */
export function routeUsable(k: LiveKindAccess | undefined, route: string): boolean {
  return !k?.usableRoutes || k.usableRoutes.includes(route);
}

/**
 * kindLaunchable: the kind may be offered in a launch menu. A kind that runs no model keeps its own
 * check alone. Without a confirmed catalogue
 * (live null) nothing is: the policy in force is unknown. A kind the catalogue leaves out is
 * forbidden by the policy or switched off by the member. Where the catalogue says which routes
 * are usable, a kind with none is not offered. A kind whose own check is its no-selection login
 * alone (claude) is judged on the usable routes alone, since an Anthropic key or a marked AWS
 * profile launches it as well as the subscription login; every other kind also keeps its own
 * connection check, so nothing is offered that was not before. A kind whose only usable routes are
 * selectable ones (opencode with nothing but a marked Bedrock profile) is offered too, unless its
 * binary is reported unsupported: its own connection check knows nothing of those routes. A caller
 * that cannot carry a route in the request (a session move) passes routeless: a kind that cannot
 * launch with no route chosen (emptyRouteOk) is not offered to it, however it is connected.
 */
export function kindLaunchable(kind: string, ctx: AvailCtx, live: LiveKinds | null, opts?: { routeless?: boolean }): boolean {
  if (MODEL_FREE.has(kind)) return AGENTS[kind as SessionKind].available(ctx);
  if (!live) return false;
  const k = live.get(kind);
  if (!k) return false;
  const own = AGENTS[kind as SessionKind]?.available(ctx) ?? false;
  if (opts?.routeless && !emptyRouteOk(kind, k)) return false;
  if (!k.usableRoutes) return own;
  if (k.usableRoutes.length === 0) return false;
  return !!noSelectionRoute(kind) || own || (!opts?.routeless && selectableOnly(kind, ctx, k));
}

// The kind runs only on a route chosen at the launch: it holds a credential for some selectable
// route, and the kind itself can run here.
function selectableOnly(kind: string, ctx: AvailCtx, k: LiveKindAccess): boolean {
  const conn = (ctx.conns as Record<string, { supported?: boolean } | undefined> | null | undefined)?.[kind];
  return conn?.supported !== false && (k.usableRoutes ?? []).some((r) => (k.routes ?? []).includes(r));
}

/**
 * emptyRouteOk: a launch of kind may leave its route unselected. Not when the kind is known to
 * run on one route with no selection (claude: the subscription login) and that route is not
 * allowed or its credential is not held: the launch would be refused, or start a CLI with no
 * login. The member then chooses a route; the Console never picks one for them (D11b). The same
 * for a kind with no no-selection route whose usable routes are all selectable ones: with nothing
 * else held, a launch with no route has nothing to run on.
 */
export function emptyRouteOk(kind: string, k: LiveKindAccess | undefined): boolean {
  const r = noSelectionRoute(kind);
  if (!r && k?.routes?.length && k.usableRoutes?.length) {
    const fixed = k.fixedRoutes ?? [];
    if (k.usableRoutes.every((u) => k.routes!.includes(u) && !fixed.includes(u))) return false;
  }
  if (!r || (k && declaresNoRoute(k))) return true;
  return !!k && allowedOf(k).includes(r) && routeUsable(k, r);
}

// An entry with no route facts at all is a kind that declares none: nothing to choose from. A
// used-up provided route is a fact: a kind listed only for it has no allowed route left to run on.
const declaresNoRoute = (k: LiveKindAccess): boolean => !k.routes && !k.fixedRoutes && !k.providedRoutes?.length;

/**
 * routelessAllowed: the policy leaves kind some way to run with no route named. False only where
 * the Agent is certain to refuse such a launch, as far as the catalogue shows: a kind it leaves
 * out, one with no allowed route that needs no selection, and, under a restriction, a kind whose
 * login does not prove its route (claude: sessionx judgeNewLaunch asks it to name one). It does not
 * promise that a launch will run.
 */
export function routelessAllowed(kind: string, live: LiveKinds, restricted: boolean): boolean {
  const k = live.get(kind);
  if (!k) return false;
  if (declaresNoRoute(k)) return true;
  const r = noSelectionRoute(kind);
  return r ? !restricted && allowedOf(k).includes(r) : !!k.fixedRoutes?.length;
}

/** routelessOk: kind may be offered to a caller that cannot name a route, from the catalogue alone
 *  (for when the connection state is not known yet). */
export function routelessOk(kind: string, live: LiveKinds | null | undefined): boolean {
  const k = live?.get(kind);
  return !!k && emptyRouteOk(kind, k);
}

/** The per-connection credentials the Workspace holds, as far as the caller has read them. null
 *  means not known yet, and nothing is called gone on an unknown. */
export interface HeldBindings {
  /** Ids of the AWS profiles marked as model routes. */
  profileIds: string[] | null;
  /** The member's llama.cpp connection binding; "" when none is connected. */
  lcppBinding: string | null;
}

/** The profile id of a `<profile id>@<region>` connection; "" for any other shape, which the
 *  Agent refuses (routes.ParseAWSConnection). */
export function awsProfileId(connection = ""): string {
  const at = connection.indexOf("@");
  return at > 0 ? connection.slice(0, at) : "";
}

/**
 * savedBindingGone: the connection a saved default names is certainly not the one held now, so the
 * Agent refuses the create. A Bedrock default is judged on its profile id alone, since the Agent
 * takes the saved region as it is. A llama.cpp default without a connection is refused too
 * (sessionx applyDefaultRoute cannot hold the launch to it).
 */
export function savedBindingGone(saved: RouteSel | undefined, held: HeldBindings | undefined): boolean {
  if (!saved || !held) return false;
  if (saved.route === "bedrock") {
    const id = awsProfileId(saved.connection);
    return !id || (!!held.profileIds && !held.profileIds.includes(id));
  }
  if (saved.route === "member-llamacpp") {
    return !saved.connection || (held.lcppBinding !== null && held.lcppBinding !== saved.connection);
  }
  return false;
}

/**
 * defaultRouteUsable: the saved default route can be launched on now, as far as the catalogue
 * shows: the policy allows it for the kind and its credential is held. A per-connection default
 * is also checked against the connections the caller has read, when it passes them.
 */
export function defaultRouteUsable(k: LiveKindAccess | undefined, saved: RouteSel, held?: HeldBindings): boolean {
  if (!k || !allowedOf(k).includes(saved.route) || !routeUsable(k, saved.route)) return false;
  return !savedBindingGone(saved, held);
}

/** defaultRouteUsable for a default the Agent fills in (sessionx applyDefaultRoute): a custom-api
 *  one is per connection and the Console saves no reference for it, so it is always refused. */
export function filledDefaultUsable(k: LiveKindAccess | undefined, saved: RouteSel, held?: HeldBindings): boolean {
  if (saved.route === "custom-api" && !saved.connection) return false;
  return defaultRouteUsable(k, saved, held);
}

/**
 * routelessCreateOk: the policy would not refuse a create that names no route, so a caller with no
 * route picker (the image studio's attach, a message queue's run) may offer kind, beside its own
 * checks. With no restriction nothing is refused, and nothing is taken away here (an Agent too old
 * to say it restricts counts as none). Under one the Agent fills the saved default in and refuses
 * the create when it cannot be used (sessionx applyDefaultRoute), so a saved default decides.
 */
export function routelessCreateOk(
  kind: string,
  live: LiveKinds | null,
  saved: RouteSel | undefined,
  restricted: boolean,
  held?: HeldBindings,
): boolean {
  const k = live?.get(kind);
  if (!live || !k) return false;
  if (!restricted) return true;
  return saved ? filledDefaultUsable(k, saved, held) : routelessAllowed(kind, live, true);
}

/**
 * runCreateOk is routelessCreateOk for a run that may carry a route of its own (a memo queue's or a
 * note's). Under a restriction a carried one has to be a route the kind offers for selection and
 * the policy allows (a fixed route of the same name cannot be asked for: the Control Plane refuses
 * the save), and a used-up one still counts, since it returns.
 */
export function runCreateOk(
  kind: string,
  live: LiveKinds | null,
  carried: string | undefined,
  saved: RouteSel | undefined,
  restricted: boolean,
  held?: HeldBindings,
): boolean {
  if (!carried) return routelessCreateOk(kind, live, saved, restricted, held);
  const k = live?.get(kind);
  return !!k && (!restricted || !!k.routes?.includes(carried) || exhaustedRoutes(k).some((p) => p.route === carried));
}

/**
 * usedUpRunKinds: the used-up kinds such a caller has to explain. A provided route is only ever
 * run when named, and a caller with no route picker names only the one it carries, or, under a
 * restriction, the saved default the Agent fills in. A kind is named when that route is the
 * used-up one: the reset brings it back, and only then.
 */
export function usedUpRunKinds(
  live: LiveKinds | null | undefined,
  restricted: boolean,
  carriedOf: (kind: string) => string | undefined,
  savedOf: (kind: string) => string | undefined,
): UsedUpKind[] {
  return Object.keys(AGENTS).flatMap((kind) => {
    const route = carriedOf(kind) ?? (restricted ? savedOf(kind) : undefined);
    return exhaustedRoutes(live?.get(kind))
      .filter((p) => p.route === route)
      .map((p) => ({ kind, route: p }));
  });
}

/** What a quick launch (no dialog) sends as its route, or "dialog" when the member has to choose. */
export type QuickRoute = { route?: RouteSel } | "dialog";

/**
 * quickLaunchRoute decides a repo row's one-click launch. The saved default route is sent when it
 * is selectable and usable, and held to by the Agent when it is a fixed one. A default that
 * cannot be used now, or a kind that cannot run without a route choice, opens the launch dialog
 * instead: a quick launch never runs on a route the member did not choose. A selectable default
 * on Bedrock, the member's or a provided one, opens it too: the route needs a model of its own (a
 * Bedrock id for claude, an amazon-bedrock/ model for opencode), which only the dialog asks for.
 */
export function quickLaunchRoute(kind: string, live: LiveKinds | null, saved: RouteSel | undefined): QuickRoute {
  const k = live?.get(kind);
  if (!k) return "dialog";
  if (saved) {
    if (!defaultRouteUsable(k, saved)) return "dialog";
    if (!(k.routes ?? []).includes(saved.route)) return {};
    if (saved.route === "bedrock" || saved.route === "bedrock-deployment") return "dialog";
    return { route: saved };
  }
  return emptyRouteOk(kind, k) ? {} : "dialog";
}

/**
 * kindOfferedForRuns: a kind a schedule or a memo queue may be pointed at, from the catalogue.
 * Absent (forbidden, switched off) is out, and so is a kind whose usable routes are known and
 * empty: the policy allows it but nothing it could run on is held, so every run would be refused.
 * No connection check: a run starts later, and its login may be added meanwhile. A run that may
 * name no route (a memo queue's) also needs routelessCreateOk.
 */
export function kindOfferedForRuns(kind: string, live: LiveKinds | null): boolean {
  const k = live?.get(kind);
  return !!k && (!k.usableRoutes || k.usableRoutes.length > 0);
}

/** Whether kind's assistant chat backend may be offered: only when the catalogue says so. */
export function chatOffered(kind: string, live: LiveKinds | null): boolean {
  return live?.get(kind)?.chat === true;
}

/** chatOffered for assistant chats, which the Agent may offer less of than the AI assist. */
export function assistantChatOffered(kind: string, live: LiveKinds | null): boolean {
  return chatOffered(kind, live) && live?.get(kind)?.assistantChat !== false;
}

/**
 * mergeVisibleOrder writes a reordering of the visible entries back into the full stored order:
 * each visible slot takes the next entry of the new order, and hidden entries keep their places.
 * A hidden backend is never shown, and never moved by a reorder of the ones around it.
 */
export function mergeVisibleOrder(full: string[], visible: string[]): string[] {
  const shown = new Set(visible);
  let i = 0;
  return full.map((k) => (shown.has(k) ? visible[i++] : k));
}
