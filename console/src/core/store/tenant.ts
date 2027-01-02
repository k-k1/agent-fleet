// Tenant / identity store (zustand). Replaces the identity slice of the old
// God-context (state.tsx): whoami + memberships + active-tenant selection.
//
// Selection rules mirror the old initTenants (P3-2): a single-membership user
// never sees a picker; with several memberships the persisted choice wins if
// still valid, else the first membership. The chosen slug is persisted via
// core/api setTenant() so the global fetch wrapper stamps X-AF-Tenant.
import { create } from "zustand";
import { api, getTenant, getUser, isTransientErr, setTenant, setUser } from "../api/client.ts";
import type { Whoami, Tenant } from "../../types/app.ts";
import { invalidateJiraProjects } from "../../features/workitems/jiraProjects.ts";
import { claimStore } from "../../lib/storeOwner.ts";
import { confirmDirtyNavigation } from "../../features/editor/dirtyRegistry.ts";
import { forgetPushOwner, recordPushOwner } from "../../features/push/pushOwner.ts";
import { isTenantItemId } from "../../features/settings/items/linkUrl.ts";

/** The scope a pending, scope-bound piece of UI state belongs to: the active tenant and the
 *  signed-in identity, named the way this store names it (email first, then user: the real
 *  whoami carries the email and no user key). A switch of either changes the string. */
export function identityScope(s: { tenant: string; whoami: Whoami | null }): string {
  return s.tenant + "|" + memberOf(s);
}

/** How many times the tenant or the account was switched in this page. Work that answers late
 *  compares the count it started with: the scope alone looks unchanged after a switch away and
 *  back. An identity or a tenant that was not known yet and resolves is no switch. */
export const useScopeSwitches = create<{ n: number }>(() => ({ n: 0 }));

/** The signed-in member as this store names them, "" while unknown. */
const memberOf = (s: { whoami: Whoami | null }): string => s.whoami?.email || s.whoami?.user || "";

/** The member named last after nobody was: a new object each time, so work begun before can tell. */
let named = { member: "" };

/** Holds the scope some work begins in: the returned check says whether requests and the screen
 *  still belong to it. The API client stamps a request with the tenant selected when it is SENT, so
 *  whatever writes after a late answer asks this first. Unlike useScopeSwitches, a switch away and
 *  back counts as the same scope, since a write then goes where it belongs. A member not known at the
 *  start may become known: the first one named afterwards is the one the scope then belongs to. */
export function holdScope(): () => boolean {
  const { tenant, whoami } = useTenantStore.getState();
  const sent = getTenant();
  const member = memberOf({ whoami });
  const before = named;
  return () => {
    const now = useTenantStore.getState();
    if (now.tenant !== tenant || getTenant() !== sent) return false;
    return memberOf(now) === (member || (named === before ? "" : named.member));
  };
}

/** The answer IdentityGate already has, which init() takes instead of asking again. */
// Kept: StrictMode replays the start, and the second init() takes it too.
let handedOver: Awaited<ReturnType<typeof api>> | null = null;
export function handOverWhoami(who: Awaited<ReturnType<typeof api>>): void {
  handedOver = who;
}

/** An identity read in the page itself: another member's ends it (lib/storeOwner.ts). */
async function ofAnotherMember(who: Awaited<ReturnType<typeof api>>): Promise<boolean> {
  if (await claimStore(who)) return false;
  location.reload();
  return true;
}

interface TenantStore {
  whoami: Whoami | null;
  tenants: Tenant[];
  /** Active tenant slug ("" until resolved / single-tenant CP without the endpoint). */
  tenant: string;
  /** Show the picker in the top bar (only when the user has ≥2 memberships). */
  showPicker: boolean;
  superAdmin: boolean;
  /** The CP answered `not_provisioned`: this person signed in fine but is on
   *  nobody's roster yet (docs/log/61 §61.10.2). It is a normal state on an
   *  invite-run deployment — the default for new installs since P7-2 — not an
   *  error, so App renders a landing screen for it instead of a Console whose
   *  every request 403s. A super_admin never reaches it: the CP answers 200
   *  with an empty tenant list so the Admin panel stays reachable (decision 23). */
  notProvisioned: boolean;
  /** Bumped whenever the layout-scoping identity (setUser) changes — including a
   *  DELAYED whoami resolution after a transient boot failure. App keys its
   *  per-tenant sync effect on this so load() re-runs under the user-scoped key
   *  (otherwise the layout loaded under the shared no-user key would be persisted
   *  back into the user's key once setUser lands). */
  identityRev: number;
  /** resolved turns true once init() has a terminal answer about the member and the tenant
   *  (the first attempt, or a retry after it failed). Until then the tenant is the one this
   *  browser saved, not necessarily the one asked for. */
  resolved: boolean;
  /** Resolve identity + memberships once at boot. */
  init(): Promise<void>;
  /** Re-read whoami AND the memberships after a CP reconnect (see refreshWhoami). */
  refreshWhoami(): Promise<void>;
  /** Switch the active tenant (picker). Callers re-sync their own data. */
  select(slug: string): Promise<void>;
}

// whoami used to be read once at boot. It carries deployment capabilities
// (scheduler_enabled) as well as the identity, so a CP restarted with changed settings left
// the browser on stale values until a reload — one reason scheduled execution could be
// enabled and still show no schedule in the left pane. A push-stream reconnect is read as a
// signal that the CP restarted; the tab going visible/hidden also reconnects, so re-reads
// are throttled to a minimum interval.
const WHOAMI_MIN_INTERVAL_MS = 30000;
let lastWhoamiAt = 0;

// tenantHintFromURL reads the ?tenant= the Control Plane appends after a sign-in
// that started at /login/<slug>. Read once at boot and never trusted beyond
// picking among memberships the server itself returned.
//
// A push link's tenant arrives differently: sessionDeepLink.ts strips it from the URL at once and
// hands it over here, so a reload after the person switched tenants is not pulled back to it.
// It is dropped once the memberships have been resolved, so it serves the retries of one boot only.
let landingHint = "";
export function setLandingTenantHint(slug: string): void {
  landingHint = slug;
}
function tenantHintFromURL(): string {
  if (landingHint) return landingHint;
  try {
    const q = new URLSearchParams(location.search);
    // A link to a tenant's setting names whose settings to open; the member stays where they work.
    return isTenantItemId(q.get("settings")) ? "" : q.get("tenant") || "";
  } catch {
    return "";
  }
}

// A refused storage write (quota, private mode) must not reject init(): `resolved` would stay false
// for good and every launch is held on it. Nor may it stop a switch half way. setTenant has moved
// the request side before it throws, so the store follows it, and with it the screen and
// useScopeSwitches.
function persistTenant(slug: string): void {
  try {
    setTenant(slug);
  } catch {
    /* not remembered for the next load */
  }
}

// loadTenants reads GET /api/tenants and applies the membership state (superAdmin /
// tenants / notProvisioned / selection). Returns true on a TERMINAL result (success or a
// genuine app error — stop), false on a backend failure worth retrying.
//
// One code path for the boot read and the reconnect re-read, because these two facts must
// not drift apart: superAdmin used to be written at boot and never again, so a single failed
// read left the account menu without its Admin / Tenant-admin items (「管理」/「テナント管理」)
// — with no error shown anywhere — until the person happened to reload.
//
// `boot` gates the ?tenant= hint: it is a landing preselection, so re-applying it on
// every reconnect would yank somebody back out of the tenant they picked afterwards.
const loadTenants = async (set: (p: Partial<TenantStore>) => void, boot: boolean): Promise<boolean> => {
  let data;
  try {
    data = await api("api/tenants");
  } catch {
    return false; // network drop — retry
  }
  if (data?.error) {
    // not_provisioned is not a failure — the person is signed in and simply
    // not on a roster yet. Flag it so App can land them on a page that says so
    // (docs/log/61 §61.10.2); without this they get the full Console with an empty
    // tenant and every subsequent request 403ing one toast at a time.
    set({ notProvisioned: data.error.code === "not_provisioned" });
    // Signed in, but with no membership a push could be for: any push here is somebody else's.
    if (data.error.code === "not_provisioned") void recordPushOwner("");
    // Keep the current (persisted) selection either way: a 5xx is the CP/gateway still
    // booting or its database being unwell (retry); anything else is a CP without the
    // endpoint (dev/single-tenant) — terminal.
    return !isTransientErr(data);
  }
  // A later attempt succeeding clears it (an admin added them while the tab
  // was open, and the retry loop or a reconnect re-read /api/tenants).
  set({ notProvisioned: false });
  // Absent from an older CP.
  if (typeof data.identity === "string" && data.identity) void recordPushOwner(data.identity);
  else void forgetPushOwner();
  const hint = boot ? tenantHintFromURL() : "";
  if (boot) landingHint = "";
  const list: Tenant[] = data.tenants || [];
  set({ superAdmin: !!data.super_admin, tenants: list });
  if (list.length <= 1) {
    const slug = list[0] ? list[0].slug : "";
    persistTenant(slug);
    set({ tenant: slug, showPicker: false });
    return true;
  }
  // ?tenant=<slug> is the hint the per-tenant login URL leaves behind
  // (/login/<slug> → docs/log/61 §61.10.4), so somebody who opened their
  // department's link lands in that department rather than in whichever
  // tenant this browser last used. It is only ever a preselection: it is
  // honoured only when the server already listed that tenant among this
  // person's memberships, and every request is authorized server-side
  // regardless (ADR0043 decision 14).
  let cur = hint || getTenant();
  if (!list.some((t) => t.slug === cur)) cur = list[0].slug;
  persistTenant(cur);
  set({ tenant: cur, showPicker: true });
  return true;
};

export const useTenantStore = create<TenantStore>((set) => ({
  whoami: null,
  tenants: [],
  tenant: getTenant(),
  showPicker: false,
  superAdmin: false,
  notProvisioned: false,
  identityRev: 0,
  resolved: false,

  async init() {
    // One resolution attempt. Returns true on a terminal result (success or a
    // genuine app error — stop), false on a transient failure (gateway/CP booting:
    // api() resolves a plain-text 5xx as {error:{code:"http_5xx"}}, it does NOT
    // throw — see isTransientErr) so the caller retries. Crucially a transient
    // failure must NOT be treated as "no tenants": that used to run setTenant("")
    // and wipe the persisted tenant selection on every CP restart.
    const attempt = async (): Promise<boolean> => {
      let who = null;
      try {
        who = (tries === 0 && handedOver) || (await api("api/whoami"));
      } catch {
        return false; // network drop — retry
      }
      lastWhoamiAt = Date.now();
      if (who?.error) {
        if (isTransientErr(who)) return false;
        /* terminal whoami error: identity stays unresolved (display-only) — keep
           going, but never setUser("") from an {error} payload: that would degrade
           the layout key to the shared no-user key. */
      } else {
        if (await ofAnotherMember(who)) return true;
        set({ whoami: who });
        // Scope the persisted layout to this identity (email preferred, user as
        // fallback) so the next account on this browser gets a clean layout. Fast
        // path: resolved before load() runs (init awaits the first attempt → App
        // sets booted → load). Slow path (CP was down at boot, a retry resolved
        // this late): load() already ran under the shared no-user key — bump
        // identityRev so App re-runs load() under the user key instead of
        // persisting the shared-key layout into it.
        const uid = who?.email || who?.user || "";
        if (uid !== getUser()) {
          setUser(uid);
          set((s) => ({ identityRev: s.identityRev + 1 }));
        }
      }
      return loadTenants(set, true);
    };
    // First attempt is awaited (boot fast-path unchanged); on a transient failure
    // boot proceeds and retries continue in the background with capped backoff,
    // mirroring useRetryLoad.
    let tries = 0;
    const loop = async (): Promise<void> => {
      if (await attempt()) {
        set({ resolved: true });
        return;
      }
      const delay = Math.min(5000, 700 * 2 ** Math.min(tries, 3));
      tries++;
      setTimeout(() => void loop(), delay);
    };
    await loop();
  },

  async refreshWhoami() {
    if (Date.now() - lastWhoamiAt < WHOAMI_MIN_INTERVAL_MS) return;
    lastWhoamiAt = Date.now();
    let who;
    try {
      who = await api("api/whoami");
    } catch {
      return; // network drop — the next reconnect tries again
    }
    // Never clobber a resolved identity with an error payload (same rule as the
    // boot path): a 5xx during a CP restart must not blank the account chip.
    if (who && !who.error) {
      if (await ofAnotherMember(who)) return;
      set({ whoami: who });
      // Identity can legitimately change here (re-login as another account in the
      // same tab) — keep the layout scoping key in step, exactly as init() does.
      const uid = who.email || who.user || "";
      if (uid !== getUser()) {
        setUser(uid);
        set((s) => ({ identityRev: s.identityRev + 1 }));
      }
    }
    // Re-read the memberships too, independently of how whoami went. They carry the
    // deployment role (super_admin) and the roster, which gate the Admin / Tenant-admin
    // items (「管理」/「テナント管理」) in the account menu, and nothing re-read them after
    // boot: a Console that booted while the CP's database was down kept superAdmin=false for
    // the life of the tab and dropped both items silently. A reconnect is precisely the
    // moment the answer may have changed (CP restarted, an administrator edited the roster).
    await loadTenants(set, false);
  },

  async select(slug: string) {
    if (slug === getTenant()) return;
    if (!(await confirmDirtyNavigation("tenant"))) return;
    persistTenant(slug);
    set({ tenant: slug });
  },
}));

/** Resolves once a request can name its tenant: a slug is known, or init() has answered that there
 *  is none. A request sent earlier goes to whatever the Control Plane picks, which the caller
 *  cannot learn: something that must stay tied to one workspace waits for this first. With
 *  `withinMs` the wait is given up after that long and answers false, leaving nothing subscribed. */
export function tenantNamed(withinMs?: number): Promise<boolean> {
  return storeHas((s) => !!s.tenant || s.resolved, withinMs);
}

/** Resolves once init() has answered who is signed in and under which tenant. What belongs to one
 *  person waits for this: the answer changes the scope, and by the scope alone the same person would
 *  look like another. `withinMs` as in tenantNamed. */
export function memberKnown(withinMs?: number): Promise<boolean> {
  return storeHas((s) => s.resolved, withinMs);
}

/** The member's name for what is kept under it, "" while nobody is named. Without a login (the dev
 *  auth mode) the Control Plane names a fixed user. */
export function memberName(): string {
  const who = useTenantStore.getState().whoami;
  return getUser() || (who?.auth_mode === "dev" && typeof who.resolved_user === "string" ? who.resolved_user : "");
}

/** Whose settings the prefs sync works on, as "tenant|user"; "" while nobody is named. */
export function prefsOwner(): string {
  const name = memberName();
  return name ? `${getTenant()}|${name}` : "";
}

/** Calls `fn` when a late whoami says who this is. identityRev alone does not tell: it stays where
 *  it is without a login, where the layout has no user in its key. Returns the stop function. */
export function onPrefsOwnerKnown(fn: () => void): () => void {
  let known = !!prefsOwner();
  return useTenantStore.subscribe(() => {
    const was = known;
    known = !!prefsOwner();
    if (known && !was) fn();
  });
}

function storeHas(named: (s: TenantStore) => boolean, withinMs?: number): Promise<boolean> {
  if (named(useTenantStore.getState())) return Promise.resolve(true);
  return new Promise((done) => {
    let timer: ReturnType<typeof setTimeout> | undefined;
    const finish = (ok: boolean) => {
      stop();
      clearTimeout(timer);
      done(ok);
    };
    const stop = useTenantStore.subscribe((s) => {
      if (named(s)) finish(true);
    });
    if (withinMs !== undefined) timer = setTimeout(() => finish(false), withinMs);
  });
}

useTenantStore.subscribe((s, prev) => {
  const was = memberOf(prev);
  const now = memberOf(s);
  if (!was && now) named = { member: now };
  if ((s.tenant !== prev.tenant && (prev.tenant || prev.resolved)) || (was && was !== now)) {
    useScopeSwitches.setState((c) => ({ n: c.n + 1 }));
  }
});

// Per-member data cached outside this store must not outlive the member or tenant it was read for
// (the Jira project keys: jiraProjects.ts).
useTenantStore.subscribe((s, prev) => {
  if (s.tenant !== prev.tenant || s.identityRev !== prev.identityRev) invalidateJiraProjects();
});
