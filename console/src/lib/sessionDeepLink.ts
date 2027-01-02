// Session deep link: ?session=<name> opens that session's pane directly. The
// producer is the chat bridge (docs/log/37) — its Discord notifications carry
// <base>/?session=<slug> so a tap on the phone lands IN the session, not on the
// Console home. Consumed once at boot: the param is stripped from the URL
// immediately (so reloads/back don't re-trigger), then we wait for the sessions
// store to learn the session (the list loads async; the workspace may still be
// starting) and open it the way a rail click would — chat-capable kinds get the
// mirror, others the terminal. Unknown/never-appearing names give up silently.
//
// A link may also name the tenant the session belongs to (a push does: ?tenant=<slug>, or the
// `tenant` of the hand-off message). A session name is only unique within a tenant, so a link that
// names one opens the session only while that tenant is the active one; it never falls back to a
// same-named session of another tenant.
import { api, getTenant, getUser, isTransientErr } from "../core/api/client.ts";
import { pushStamp } from "../core/push/events.ts";
import { foldScopeKey } from "./foldStore.ts";
import { isSignedOutElsewhere } from "./memberStore.ts";
import { setLandingTenantHint, useTenantStore } from "../core/store/tenant.ts";
import { useSessionsStore } from "../features/sessions/store.ts";
import { useLayoutStore } from "../layout/store.ts";
import { activePane } from "../layout/ops.ts";
import type { Layout } from "../layout/types.ts";
import { agentOf } from "../agents/registry.ts";
import { openSessionChat, openSessionTerminal } from "../features/sessions/open.ts";
import { readCoordinatedProject } from "../features/projects/open.ts";
import { openAssistantMain } from "../features/assistant/open.ts";

export function consumeSessionDeepLink(): void {
  let name = "";
  let view = "";
  let tenant = "";
  try {
    const u = new URL(location.href);
    name = u.searchParams.get("session") || "";
    // ?view=assistant: a tapped push about the Assistant, which is no session.
    view = u.searchParams.get("view") === "assistant" ? "assistant" : "";
    if (!name && !view) return;
    // The tenant store takes the tenant as its landing hint (kept in memory, so the retries of one
    // boot share it); the URL loses it now, or a reload after the person switched away would pull
    // the tab back to it.
    tenant = u.searchParams.get("tenant") || "";
    u.searchParams.delete("session");
    u.searchParams.delete("view");
    u.searchParams.delete("tenant");
    history.replaceState(history.state, "", u.toString());
  } catch {
    return;
  }
  if (tenant) setLandingTenantHint(tenant);
  if (view) openAssistantWhenReady(tenant);
  else openSessionByName(name, tenant);
}

/** Opens the Assistant's view once the layout on screen is the current user's and tenant's: a layout
 *  loaded later (at boot, or right after a switch of tenant) would replace the pane. A link that
 *  names a tenant also waits for that one. Gives up after ~90 s, or when a later link arrived. */
export function openAssistantWhenReady(tenant = "", link = ++latestLink): void {
  const deadline = Date.now() + 90_000;
  const tick = () => {
    if (link !== latestLink) return;
    const here = !tenant || (useTenantStore.getState().tenant === tenant && getTenant() === tenant);
    const { hydrated, owner } = useLayoutStore.getState();
    if (here && hydrated && owner?.tenant === getTenant() && owner.user === getUser()) openAssistantMain();
    else if (Date.now() < deadline) setTimeout(tick, 500);
  };
  tick();
}

/** How long a link waits for the projects before the session opens as any other. */
export const PROJECTS_WAIT_MS = 5_000;
/** Links are ordered by when they arrived: a later one supersedes an earlier one that still waits
 *  for its tenant, its session list or its projects, whichever answers first. */
let latestLink = 0;

const place = (l: Layout): string => {
  const v = activePane(l);
  return JSON.stringify([l.activeCellId, v?.id, v?.session, v?.content]);
};

/** Opens after `read`, or after PROJECTS_WAIT_MS, whichever is first, and once. The request is
 *  dropped when by then the member went somewhere else, changed tenant, or followed a later link:
 *  a slow answer must not take over the pane. */
function openWhenRead(read: Promise<void>, link: number, go: () => void): void {
  const scope = foldScopeKey();
  let moved = false;
  // The first load of a layout, at boot or for another owner, is not a navigation.
  const unsubscribe = useLayoutStore.subscribe((st, prev) => {
    if (prev.hydrated && st.owner === prev.owner && place(st.layout) !== place(prev.layout)) moved = true;
  });
  let done = false;
  const finish = () => {
    if (done) return;
    done = true;
    clearTimeout(timer);
    unsubscribe();
    if (!moved && link === latestLink && foldScopeKey() === scope) go();
  };
  const timer = setTimeout(finish, PROJECTS_WAIT_MS);
  void read.then(finish, finish);
}

/** Opens a session's pane once it is in the list (a workspace still coming up is waited for, up to
 *  ~90 s).
 *
 *  With `tenant`, the session is looked up only in that tenant's own list: the tenant must be the
 *  active one (the store's and the API client's selection both; a pop-out pins the client first),
 *  and the list is read from the server for it rather than taken from the store, whose rows may
 *  still be the previous tenant's. An answer is used only when no list was published while it was
 *  out and the tenant did not move: then it is the freshest list there is, it is published, and the
 *  pane is opened from the store it just filled (the pane looks the session's studio up there). A
 *  request that hangs is given up on after 10 s and asked again. */
export function openSessionByName(name: string, tenant = "", link?: number): void {
  if (!/^[A-Za-z0-9_-]{1,40}$/.test(name)) return;
  const order = link ?? ++latestLink;
  const open = (kind: string) => {
    const go = () => (agentOf(kind).caps.chat ? openSessionChat : openSessionTerminal)(name);
    const read = readCoordinatedProject(name);
    if (read) openWhenRead(read, order, go);
    else go();
  };
  const deadline = Date.now() + 90_000;
  let timer: ReturnType<typeof setTimeout> | undefined;
  let done = false;
  if (!tenant) {
    const plain = () => {
      if (order !== latestLink) return;
      const s = useSessionsStore.getState().sessions.find((x) => x.name === name);
      if (s) return open(s.kind);
      if (Date.now() < deadline) setTimeout(plain, 1000);
    };
    return plain();
  }
  const here = () => useTenantStore.getState().tenant === tenant && getTenant() === tenant;
  let busyUntil = 0;
  let seq = 0;
  const tick = () => {
    if (done) return;
    if (Date.now() >= deadline || order !== latestLink) {
      done = true;
      return;
    }
    timer = setTimeout(tick, 1000);
    if (!here() || busyUntil > Date.now()) return;
    busyUntil = Date.now() + 10_000;
    const mine = ++seq;
    const stamp = pushStamp("sessions");
    const rows = useSessionsStore.getState().sessions;
    // The fold scope the request goes out under: the list answers for it, whoever is signed in
    // when it lands.
    const scope = foldScopeKey();
    void (async () => {
      let list: { name: string; kind: string }[] | null = null;
      try {
        const d = await api("api/sessions");
        if (d && !d.error && !isTransientErr(d)) list = d.sessions || [];
      } catch {
        /* the next tick asks again */
      }
      // A page that was suspended wakes with an answer ahead of the tick that would have expired the
      // link: past the limit the answer is not used.
      if (done || mine !== seq || order !== latestLink || Date.now() >= deadline) return;
      busyUntil = 0;
      // Any list published meanwhile (a frame, the poll, or this tab archiving the session and
      // re-reading) is newer than this answer: it is not used, and the next tick asks again.
      if (!list || !here() || foldScopeKey() !== scope || pushStamp("sessions") !== stamp || useSessionsStore.getState().sessions !== rows) return;
      const s = list.find((x) => x.name === name);
      if (!s) return;
      done = true;
      clearTimeout(timer);
      useSessionsStore.getState().applyList(list as never, scope);
      open(s.kind);
    })();
  };
  tick();
}

/** A tapped push notification asks an already open Console to open its session (public/sw.js). */
export function listenPushOpen(): void {
  if (!("serviceWorker" in navigator)) return;
  navigator.serviceWorker.addEventListener("message", (e) => {
    // "af-open-tenant-session" is the hand-off that names a tenant; a Console from before this
    // existed ignores it, so the worker's new window (which carries ?tenant=) opens instead of
    // that old tab opening a same-named session of its own tenant.
    const view = e.data?.type === "af-open-view" && e.data.view === "assistant";
    if (!view && e.data?.type !== "af-open-session" && e.data?.type !== "af-open-tenant-session") return;
    // A tab under the signed-out cover cannot act on it; unanswered, the worker opens a new window.
    if (isSignedOutElsewhere()) return;
    // Acknowledge first: the worker opens a new window when no page answers.
    e.ports?.[0]?.postMessage("ok");
    const tenant = typeof e.data.tenant === "string" ? e.data.tenant : "";
    if (view) void openPushTarget("", tenant);
    else if (typeof e.data.session === "string" && e.data.session) void openPushTarget(e.data.session, tenant);
  });
}

/** The tenant store's membership list is empty until the tenants endpoint has answered, which is
 *  not "no memberships": a tap that arrives in that window waits for it (up to ~30 s). */
async function membershipsKnown(): Promise<boolean> {
  for (let i = 0; i < 60; i++) {
    if (useTenantStore.getState().tenants.length > 0) return true;
    await new Promise((r) => setTimeout(r, 500));
  }
  return false;
}

/** An empty name is the Assistant's view. A push belongs to the tenant of the membership it was sent to, which may not be the one this
 *  tab shows: switch to it first when the person is a member there and the switch is not declined. */
async function openPushTarget(name: string, tenant: string): Promise<void> {
  const link = ++latestLink;
  if (tenant && useTenantStore.getState().tenant !== tenant) {
    // A later tap also means no switch of tenant for this one.
    if (!(await membershipsKnown()) || link !== latestLink) return;
    if (!useTenantStore.getState().tenants.some((t) => t.slug === tenant)) return;
    await useTenantStore.getState().select(tenant);
    if (useTenantStore.getState().tenant !== tenant) return;
  }
  if (name) openSessionByName(name, tenant, link);
  else openAssistantWhenReady(tenant, link);
}
