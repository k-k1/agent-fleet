// Work item inbox store (docs/log/80). Fed by two sources with the same shape: the SSE
// `workitems` frame (core/push/wire) and a slow poll while the section is mounted, which
// takes over whenever the stream is down (the fallback rule every other store follows).
//
// A failed load never blanks `payload`. The rail's whole point is to still show
// something while the Workspace is stopped; committing an empty list on a transient
// error would make it look like the tickets went away.
import { create } from "zustand";
import { errText } from "../../core/api/client.ts";
import { pushHealthy } from "../../core/push/events.ts";
import { useTenantStore } from "../../core/store/tenant.ts";
import { t } from "../../lib/i18n/index.ts";
import { workItemList, workItemRefresh } from "./api.ts";
import { readWorkItems, type WorkItemPayload } from "./read.ts";

interface WorkItemState {
  payload: WorkItemPayload | null;
  loaded: boolean;
  /** "" = fine. Kept alongside the last good payload, never instead of it. */
  loadErr: string;
  /** True while the refresh button's forced refresh is in flight. */
  refreshing: boolean;
  applyPush(d: unknown): void;
  /** True when the read applied a fresh payload. */
  refresh(): Promise<boolean>;
  forceRefresh(): Promise<void>;
  reset(): void;
}

/** Bumped by every payload the store applies, push frame or REST answer. A GET captures it when
 * it starts: if it moved by the time the answer lands, something was applied in between and the
 * answer's order against it is unknown, so the GET is not applied as it stands but sent again
 * (see `readCache`). Without any guard, a GET sent while the stream was down can land after the
 * reconnecting stream's first frame and put the older cache back, and the stream (changes only)
 * never sends that value again. */
let revision = 0;
/** Bumped by `reset` (logout, Workspace switch). Anything started under an older generation
 * belongs to the previous Workspace and must change nothing when it finishes. */
let generation = 0;
/** The latest forced refresh; only it may clear `refreshing`. */
let forceSeq = 0;
/** A GET that keeps being overtaken is given up after this many tries: pushes then arrive faster
 * than reads, and the stream is carrying the data. */
const MAX_READS = 3;
/** Delay before the one read that follows a given-up GET. While the stream is healthy no poll
 * runs, so without it the last overtaken frame (possibly an old one) would stay until the next
 * change. One pending read at a time bounds the load even under continuous pushes. */
export const SETTLE_MS = 5000;
let settleTimer: ReturnType<typeof setTimeout> | null = null;

export const useWorkItemStore = create<WorkItemState>((set) => {
  /** Read the cache and apply it, unless something newer is applied first. A read that starts
   * after a payload was applied sees the server at least as new as that payload (a push frame is
   * emitted from the same cache), so a conflict is answered by reading again, not by dropping a
   * possibly newer answer for an older frame. */
  async function readCache(gen: number, settle = false): Promise<boolean> {
    for (let i = 0; i < (settle ? 1 : MAX_READS); i++) {
      const started = revision;
      let res: unknown;
      try {
        res = await workItemList();
      } catch {
        if (gen === generation && revision === started) set({ loadErr: t("wi.load_failed") });
        return false;
      }
      if (gen !== generation) return false;
      if (revision !== started) continue;
      const { payload, error } = readWorkItems(res);
      if (!payload) {
        set({ loadErr: errText(error) || t("wi.load_failed") });
        return false;
      }
      revision++;
      set({ payload, loaded: true, loadErr: "" });
      return true;
    }
    // Overtaken every time: read once more later, when the pushes have settled. That read is a
    // single try and never schedules another, so sustained pushes cost three GETs plus one per
    // give-up, never a loop; a hidden tab skips it, as the poll does.
    if (!settle && settleTimer === null) {
      settleTimer = setTimeout(() => {
        settleTimer = null;
        if (gen === generation && !document.hidden) void readCache(gen, true);
      }, SETTLE_MS);
    }
    return false;
  }
  return {
    payload: null,
    loaded: false,
    loadErr: "",
    refreshing: false,
    applyPush(d) {
      const { payload } = readWorkItems(d);
      if (payload) {
        revision++;
        set({ payload, loaded: true, loadErr: "" });
      }
    },
    refresh: () => readCache(generation),
    async forceRefresh() {
      const gen = generation;
      const id = ++forceSeq;
      const started = revision;
      set({ refreshing: true });
      try {
        const res = await workItemRefresh();
        if (gen !== generation) return;
        const { payload, error } = readWorkItems(res);
        // A failure is news only while nothing newer was applied since this call began.
        if (!payload) {
          if (revision === started) set({ loadErr: errText(error) || t("wi.load_failed") });
        } else if (revision === started) {
          revision++;
          set({ payload, loaded: true, loadErr: "" });
        } else await readCache(gen); // something else was applied meanwhile: order unknown
      } catch {
        if (gen === generation && revision === started) set({ loadErr: t("wi.load_failed") });
      } finally {
        if (gen === generation && id === forceSeq) set({ refreshing: false });
      }
    },
    reset: () => {
      generation++;
      if (settleTimer !== null) clearTimeout(settleTimer);
      settleTimer = null;
      revision++;
      set({ payload: null, loaded: false, loadErr: "", refreshing: false });
    },
  };
});

export const POLL_MS = 60000;

let pending: Promise<void> | null = null;
let lastTry = 0;

// The inbox is one member's in one tenant. Dropped here, synchronously with the switch, and not by a view's
// effect: a surface without the rail (a pop-out, the lane view) would keep the previous tenant's
// rows, and an effect that ran after a view's own load would throw that load away.
useTenantStore.subscribe((s, prev) => {
  if (s.tenant === prev.tenant && s.identityRev === prev.identityRev) return;
  useWorkItemStore.getState().reset();
  pending = null;
  lastTry = 0;
});

/** Load the cache once for a surface that only reads it (the mirror's ticket links, #1659). The
 * rail normally has it loaded already; a pop-out or a phone layout without the rail does not.
 * Every rendered message asks, so a failing read is not retried more than once a minute. */
export function ensureWorkItems(): Promise<void> {
  if (useWorkItemStore.getState().loaded) return Promise.resolve();
  if (!pending && Date.now() - lastTry < POLL_MS) return Promise.resolve();
  lastTry = Date.now();
  if (!pending) {
    const read: Promise<void> = useWorkItemStore
      .getState()
      .refresh()
      .then(() => undefined)
      .finally(() => {
        // A read from before a switch must not clear the one made after it.
        if (pending === read) pending = null;
      });
    pending = read;
  }
  return pending;
}

/** Poll while the section is mounted and the push stream is NOT carrying the data.
 * Returns the cleanup (StrictMode-safe). */
export function startWorkItemPolling(): () => void {
  const load = () => {
    if (document.hidden || pushHealthy()) return;
    void useWorkItemStore.getState().refresh();
  };
  void useWorkItemStore.getState().refresh(); // first load regardless of the stream
  const id = setInterval(load, POLL_MS);
  return () => clearInterval(id);
}
