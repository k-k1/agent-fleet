import { useCallback, useEffect, useRef, useState } from "react";

import { getAgentKinds } from "./credentialsApi.ts";
import { useTenantStore } from "../../../core/store/tenant.ts";
import type { LiveKindAccess } from "../../../agents/launchAccess.ts";

/** One kind of the live GET /agents/kinds answer, as far as these pages read it. */
export type LiveKind = LiveKindAccess;

/** What the member's settings pages may show (ADR 0138 D10a): the kinds the policy allows and the
 *  member has not switched off, and whether the member's own switches hide something. */
export interface MemberCatalog {
  /** Allowed, switched-on kinds by name; null while there is no fresh answer. */
  kinds: Map<string, LiveKind> | null;
  /** The member's own switches hide at least one kind the policy allows. */
  hiddenByOwn: boolean;
  /** No harness has a route the policy allows (access.noRouteAvailable). */
  noRoute: boolean;
  /** The policy allows some harness and the member's own switches turned every one off. */
  allOff: boolean;
  /** The policy restricts routes (access.restricted): a launch with no route runs on the saved
   *  default or is refused. Absent from an older Agent, and then taken as false. */
  restricted?: boolean;
  /** No answer has been taken yet for this principal: "checking", not "nothing". */
  pending?: boolean;
  /** Per-connection routes the policy would allow on a host it approves, though not on the
   *  connection stored now (access.addableRoutes): their entry is offered. Names no host. */
  addable: Set<string>;
  /** The kinds the policy allows and the member switched off (access.offByOwnSettings), so that each
   *  can be switched on again. Empty from an older Agent, which only says that there are some. */
  off: Set<string>;
}

const EMPTY: MemberCatalog = { kinds: null, hiddenByOwn: false, noRoute: false, allOff: false, addable: new Set(), off: new Set() };
const PENDING: MemberCatalog = { ...EMPTY, pending: true };

/** parseMemberCatalog reads a GET /agents/kinds answer; null when it is not one, or when it does
 *  not prove itself filtered by the policy in force: an older Agent sends the same `kinds` with no
 *  `access.policyConfirmed`, and a current one sends it false while the policy is unconfirmed. */
export function parseMemberCatalog(raw: unknown): MemberCatalog | null {
  const r = raw as { kinds?: unknown; access?: { allOffByOwnSettings?: unknown; someOffByOwnSettings?: unknown } } | null;
  if (!r || typeof r !== "object" || !Array.isArray(r.kinds)) return null;
  if (!r.access || typeof r.access !== "object") return null;
  // A catalogue the Agent cannot vouch for: no policy recorded yet, or one past its freshness
  // limit (D12). Its kinds may be unfiltered or filtered by a stale policy.
  if ((r.access as { policyConfirmed?: unknown }).policyConfirmed !== true) return null;
  const kinds = new Map<string, LiveKind>();
  for (const k of r.kinds as LiveKind[]) {
    if (k && typeof k.kind === "string") kinds.set(k.kind, k);
  }
  const a = r.access as { noRouteAvailable?: unknown; allOffByOwnSettings?: unknown; someOffByOwnSettings?: unknown; addableRoutes?: unknown; offByOwnSettings?: unknown; restricted?: unknown };
  const names = (x: unknown) => new Set(Array.isArray(x) ? x.filter((v): v is string => typeof v === "string") : []);
  return {
    kinds,
    hiddenByOwn: a.someOffByOwnSettings === true || a.allOffByOwnSettings === true,
    noRoute: a.noRouteAvailable === true,
    allOff: a.allOffByOwnSettings === true,
    addable: names(a.addableRoutes),
    off: names(a.offByOwnSettings),
    restricted: a.restricted === true,
  };
}

/** A request and its place in the order of sending, which is what "newer" means across readers:
 *  answers arrive in any order. */
type Asked = { answer: Promise<unknown>; sent: number };
// Requests in flight, per principal: the screens that read the catalogue are often mounted
// together (the repo rail's three containers, a dialog over them), and one answer serves them
// all. Only a request still in flight is shared, never a settled answer, so every mount still asks
// the Agent afresh; a refresh the page asks for (after a reset, a stored credential) never rides
// one already out, which may have been answered before the change.
const inflight = new Map<string, Asked>();
let sentSoFar = 0;

function fetchKinds(identity: string, fresh: boolean): Asked {
  let asked = fresh ? undefined : inflight.get(identity);
  if (!asked) {
    const one = { answer: getAgentKinds(), sent: ++sentSoFar };
    inflight.set(identity, one);
    const drop = () => {
      if (inflight.get(identity) === one) inflight.delete(identity);
    };
    one.answer.then(drop, drop);
    asked = one;
  }
  return asked;
}

// The mounted readers. When one sends a request, the others take the catalogue it brings: a list
// that filters by it (the settings search) must not go on showing an older one beside the page
// that just asked again. They take nothing else: a request that fails closes its sender only, or
// opening the search could take down the cards of the page behind it, with what was typed in them.
type Follow = (asked: Asked) => void;
const readers = new Set<Follow>();

// CATALOG_REFRESH_MS bounds how long a policy change takes to reach an open page: the Agent pulls
// the policy at least every 30 s (ADR 0138 D12), and this adds at most one more such period.
export const CATALOG_REFRESH_MS = 30_000;

/**
 * useMemberCatalog asks the Agent afresh on every mount, on every tenant or member switch, every
 * CATALOG_REFRESH_MS, and on refresh(); it also takes the catalogue another mounted reader's
 * request brings. The catalogue these pages filter by must be the policy and the member layer as
 * they are now: an answer never replaces one to a request sent later. While the workspace is
 * stopped, the first answer is out, its own latest request failed, or no answer has been taken for
 * a whole refresh period, kinds is null and the caller shows no kind at all.
 */
export function useMemberCatalog(running: boolean): MemberCatalog & { refresh: () => Promise<void> } {
  const [cat, setCat] = useState<MemberCatalog>(PENDING);
  const seq = useRef(0);
  const deadline = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  const identity = useTenantStore((s) => `${s.tenant}|${s.identityRev}`);
  const who = useRef(identity);
  who.current = identity;
  // The places in the sending order of this reader's own newest request and of the newest answer
  // it has taken: nothing older than either may set it.
  const own = useRef(0);
  const taken = useRef(0);
  const follow = useCallback(async ({ answer, sent }: Asked) => {
    let next: MemberCatalog | null = null;
    try {
      next = parseMemberCatalog(await answer);
    } catch {
      return;
    }
    if (!next || sent < own.current || sent <= taken.current) return;
    taken.current = sent;
    clearTimeout(deadline.current);
    deadline.current = undefined;
    setCat(next);
  }, []);
  const load = useCallback(async (fresh = false) => {
    const id = ++seq.current;
    // Fails closed when no answer is taken for a whole period from the oldest open request.
    if (deadline.current === undefined) {
      deadline.current = setTimeout(() => {
        deadline.current = undefined;
        if (id <= seq.current) setCat(EMPTY);
      }, CATALOG_REFRESH_MS);
    }
    let next: MemberCatalog | null = null;
    let sent = 0;
    try {
      // A request older than `own` was sent before this reader stopped or changed principal, and
      // answers for how things were: it is not ridden. The others follow only a request this call
      // sends; riding one tells them nothing.
      const held = inflight.get(who.current);
      const sends = fresh || !held || held.sent < own.current;
      const asked = fetchKinds(who.current, sends);
      sent = own.current = asked.sent;
      if (sends) for (const other of readers) if (other !== follow) other(asked);
      next = parseMemberCatalog(await asked.answer);
    } catch {
      next = null;
    }
    // Not the newest call here, or older than a catalogue another reader's request has brought.
    if (id !== seq.current || sent < taken.current) return;
    taken.current = sent;
    clearTimeout(deadline.current);
    deadline.current = undefined;
    setCat(next ?? EMPTY);
  }, []);
  // A refresh the page asks for (after the reset, after a credential is stored) keeps what is
  // drawn until the answer replaces it: clearing would unmount the cards, and a card in the middle
  // of a sign-in would lose it.
  const refresh = useCallback(() => load(true), [load]);
  useEffect(() => {
    // A new principal starts from nothing: the previous one's catalogue is never shown for it.
    setCat(running ? PENDING : EMPTY);
    taken.current = 0;
    if (!running) {
      seq.current++;
      return;
    }
    void load();
    readers.add(follow);
    const timer = setInterval(() => void load(), CATALOG_REFRESH_MS);
    return () => {
      readers.delete(follow);
      seq.current++;
      // Nor what another reader asked before now.
      own.current = ++sentSoFar;
      clearInterval(timer);
      clearTimeout(deadline.current);
      deadline.current = undefined;
    };
  }, [running, load, follow, identity]);
  return { ...cat, refresh };
}

/** The routes a live kind may use at all: its allowed selectable and fixed routes. */
export function allowedRoutesOf(k: LiveKind | undefined): Set<string> {
  return new Set([...(k?.routes ?? []), ...(k?.fixedRoutes ?? [])]);
}
