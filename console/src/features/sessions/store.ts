// Sessions store (zustand): the canonical session list, polled every 4s and
// shared by the rail, pane headers and terminal attach-gating. Replaces the old
// God-context slice + its "bumpSessions" counter — callers just call refresh().
// Only publishes on an actual change (serialized compare) — an unconditional 4s
// repaint flickered the terminal cursor in the old console.
import { createElement, useSyncExternalStore } from "react";
import { create } from "zustand";
import { api, apiJSON, errDetail, getTenant, getUser, isTransientErr } from "../../core/api/client.ts";
import { WRITE_REFUSED_CODE } from "../../core/auth/writeRefused.ts";
import { pushHealthy, pushStamp } from "../../core/push/events.ts";
import { foldScopeKey, subscribeFoldScope } from "../../lib/foldStore.ts";
import { useWorkspaceStore, wsRunning } from "../../core/store/workspace.ts";
import { askConfirm } from "../../ui/confirmBridge.ts";
import { dismissToast, toast } from "../../ui/toast.ts";
import { displayName } from "../../lib/sessionview.ts";
import { t as tr, tMaybe } from "../../lib/i18n/index.ts";
import { noteInitialPromptFailures } from "./initialPromptFailure.ts";
import { noteSessions } from "./waiting.ts";
import type { Session, SessionWorkLink } from "../../types/session.ts";

interface SessionsStore {
  sessions: Session[];
  /** A list has arrived at least once. Before that, a session missing from `sessions` is
   *  "not loaded yet", not "gone" — and an empty workspace is a real, loaded answer. */
  loaded: boolean;
  /** The fold scope (foldScopeKey) the list was asked for; null until a list has arrived. The
   *  list stays on screen for a moment after a tenant or member switch, and a fold pressed on one
   *  of those rows would write into the new scope's stored folds (see useSessionListIsCurrent). */
  owner: string | null;
  /** Global "open the start hub" signal (launch flow Ph2): the WS bar's start button
   * and onboarding bump this; StartHost — which owns the StartModal —
   * watches it. */
  startTick: number;
  /** Where the next hub opens: "ssm" = the SSM host picker, "space" = the places list with the space
   *  section open whatever section is remembered, null = the places list on the remembered one. Set
   *  by openStartAt, and taken by StartHost with the opening it was asked for. */
  startStage: "ssm" | "space" | null;
  openStart(): void;
  /** Open the Start hub at one place: its SSM host picker (the Terminal view's "SSM session") or its
   *  space section (the Spaces section's ＋). */
  openStartAt(stage: "ssm" | "space"): void;
  refresh(): Promise<void>;
  /** refresh() for a caller that must know the outcome: true when a list at least as new as this
   * call is in the store, false when the read failed. */
  reread(): Promise<boolean>;
  /** Publish a session list (poll result or pushed api/events frame) — only on
   * an actual change (serialized compare, see the header note). `owner` is the fold scope the
   * list was asked for; a frame or a caller that does not say is taken to be for the scope now. */
  applyList(list: Session[], owner?: string): void;
  /** Reflect a successful deletion-lock toggle before the next list refresh. */
  setLocked(name: string, locked: boolean): void;
  setKeepAwake(name: string, keepAwakeUntil: string): void;
  /** Reflect a successful work item link before the next list refresh. */
  setLinks(name: string, links: SessionWorkLink[]): void;
  /** Reflect a successful stop-after-turn toggle before the next list refresh. */
  setStopAfterTurn(name: string, stopAfterTurnAt: string): void;
  /** Resume/launch a stopped session (POST start). Resolves true when the backend
   * accepted the resume; false (with a toast already shown) when it did not, so the
   * caller can leave its resume affordance armed instead of waiting forever. */
  start(name: string, opts?: { fresh?: boolean }): Promise<boolean>;
}

/** Which (user, tenant) a request was made for. The lost-log toast outlives a tenant switch, and its
 *  button names a session by slug only, so it must act on the workspace it was raised for. */
const scopeNow = () => `${getUser()}\u0000${getTenant()}`;

let ser = ""; // last published serialization (module-level: not render state)

// Request order of refresh(): the newest fetch that has been applied.
let refreshSeq = 0;
let appliedSeq = 0;
// The newest refresh() the list in the store is at least as new as, for reread()'s answer. Not
// appliedSeq: local writes move that without bringing a list, and pushed lists never do.
let freshSeq = 0;

export const useSessionsStore = create<SessionsStore>((set, get) => ({
  sessions: [],
  loaded: false,
  owner: null,
  startTick: 0,
  startStage: null,
  openStart: () => set((s) => ({ startTick: s.startTick + 1, startStage: null })),
  openStartAt: (stage) => set((s) => ({ startTick: s.startTick + 1, startStage: stage })),

  applyList(list: Session[], owner = foldScopeKey()) {
    // The only place the moment a session starts waiting on a human can be observed —
    // both the poll and the push path go through applyList. It sits before the change
    // comparison below so every arriving list is seen, whether or not it gets published;
    // with no transition nothing is written, so the 4s calls cost only a comparison.
    noteSessions(list);
    noteInitialPromptFailures(list);
    const s = JSON.stringify(list);
    // A pushed list is at least as new as every call made so far; reread() overrides this for the
    // answer of one call. Before set(), so a call a subscriber makes is not counted.
    freshSeq = refreshSeq;
    const changed = s !== ser;
    ser = s;
    // One set: rows published before their owner are taken for the previous scope's. The owner moves
    // without a change too (a tenant whose list serializes the same), or the folds would stay inert
    // for good. `sessions` keeps its identity then.
    if (changed || !get().loaded || get().owner !== owner) set({ loaded: true, owner, ...(changed && { sessions: list }) });
  },

  setLocked(name: string, locked: boolean) {
    const list = get().sessions.map((s) => (s.name === name ? { ...s, locked } : s));
    ser = JSON.stringify(list);
    set({ sessions: list });
  },

  // An accepted POST is authoritative: don't make the UI wait for the next list poll
  // (same as the lock toggle).
  setKeepAwake(name: string, keepAwakeUntil: string) {
    const list = get().sessions.map((s) => (s.name === name ? { ...s, keepAwakeUntil } : s));
    ser = JSON.stringify(list);
    set({ sessions: list });
  },

  setLinks(name: string, links: SessionWorkLink[]) {
    // A refresh still in flight may have read the list before the link was written; applying it
    // would take the new row away again until the next poll.
    appliedSeq = ++refreshSeq;
    const list = get().sessions.map((s) => (s.name === name ? { ...s, links } : s));
    ser = JSON.stringify(list);
    set({ sessions: list });
  },

  setStopAfterTurn(name: string, stopAfterTurnAt: string) {
    const list = get().sessions.map((s) => (s.name === name ? { ...s, stopAfterTurnAt } : s));
    ser = JSON.stringify(list);
    set({ sessions: list });
  },

  async refresh() {
    await get().reread();
  },

  async reread() {
    const stamp = pushStamp("sessions");
    const seq = ++refreshSeq;
    // The scope the request goes out under; the answer is that scope's list even if the member
    // has switched since.
    const owner = foldScopeKey();
    try {
      const d = await api("api/sessions");
      // A pushed frame that arrived while this fetch was in flight is at least
      // as fresh — a slow (mobile) response must not clobber it and stick.
      if (pushStamp("sessions") !== stamp) return freshSeq >= seq;
      // A 5xx is NOT an empty session list. api() RESOLVES an error body rather than
      // throwing (client.ts: `{error:{code:"http_502"}}`), so the catch below never
      // sees it and `d.sessions || []` published [] — wiping every row in the rail.
      // Measured on a production console: one `GET /api/sessions 500` blanked the whole
      // list, and nothing refetched it because the 4s poll stands down while the push
      // channel is healthy. The repos store has guarded this since it wedged the rail on
      // its own empty state; this list needs the same guard for the same reason.
      if (isTransientErr(d)) return freshSeq >= seq;
      // A fetch that started later and has already been applied is newer than this one, however
      // the two responses were ordered on the way back: a poll sent while the workspace was up
      // must not put its alive rows over the list fetched after the stop.
      if (seq < appliedSeq) return freshSeq >= seq;
      appliedSeq = seq;
      get().applyList(d.sessions || [], owner);
      // A body with no sessions array (a refusal, an empty answer) still empties the list above,
      // but it is no list the Agent sent.
      freshSeq = !d.error && Array.isArray(d.sessions) ? seq : 0;
      return freshSeq >= seq;
    } catch {
      // KEEP the last known list. Publishing [] here wiped every row on any transient
      // failure — most reliably in the 502 window while the workspace agent comes up
      // after a restart — and the rows are what every resume affordance is gated on
      // (a pane resolves its session by name out of this list; not finding it hides
      // the resume button entirely). A stale row is recoverable on the next tick; a
      // vanished one is a dead end the user can only escape by reloading.
      return freshSeq >= seq;
    }
  },

  async start(name: string, opts?: { fresh?: boolean }) {
    let ok = true;
    const scope = scopeNow();
    try {
      // api() resolves an HTTP error as `{error}` rather than throwing: a refused start (codex
      // still letting go of its conversation, 409 codex_releasing) must be told apart from one
      // that happened.
      const q = opts?.fresh ? "?fresh=1" : "";
      let r = await api(`api/sessions/${encodeURIComponent(name)}/start${q}`, { method: "POST" });
      if (r?.error?.code === "project_paused" && scopeNow() === scope) {
        // The member alone may start one session while its project is paused, and has to mean it.
        const row = get().sessions.find((s) => s.name === name);
        const go = await askConfirm({
          title: tr("pjx.resume_title", { name: row ? displayName(row) : name }),
          body: tr("pjx.resume_body"),
          confirmLabel: tr("pjx.resume"),
          danger: false,
        });
        if (!go || scopeNow() !== scope) return false;
        r = await apiJSON(`api/projects/resume${q}`, "POST", { session: name });
        // A sign-in page served with a 200 resolves as {}, which has started nothing.
        if (!r?.error && !(r?.ok === true && r.session === name)) throw new Error("no receipt for the resume");
      }
      if (scopeNow() !== scope) return false; // nothing of it concerns the workspace on screen now
      if (r?.error?.code === "transcript_lost") {
        // The conversation log was deleted (claude's retention sweep or by hand). Never start a
        // blank conversation under the old session on our own: say so, and let the user choose.
        ok = false;
        const key = `transcript-lost:${scope}:${name}`;
        // A late answer for a workspace the user has since left must not surface in this one.
        if (scopeNow() === scope) {
          toast(
            createElement(
              "span",
              { className: "update-toast" },
              createElement("span", { className: "update-toast-txt" }, tr("srow.transcript_lost")),
              createElement(
                "button",
                {
                  type: "button",
                  className: "update-toast-btn",
                  onClick: () => {
                    dismissToast(key);
                    if (scopeNow() !== scope) return;
                    void get().start(name, { fresh: true });
                  },
                },
                tr("srow.transcript_lost_fresh"),
              ),
            ),
            { kind: "error", duration: 0, key },
          );
        }
      } else if (r?.error) {
        ok = false;
        // An uncatalogued code (start_failed carrying tmux's stderr, say) keeps the server's
        // message: it is the only clue to why.
        const msg = typeof r.error.message === "string" ? r.error.message.trim() : "";
        // transcript_restore_failed: the catalogue says what failed, the message why (the I/O cause).
        // signed_in_as_other: its line has the user's name in it, which errDetail fills in.
        const head = r.error.code === "transcript_restore_failed" || r.error.code === WRITE_REFUSED_CODE ? errDetail(r.error) : tMaybe("err." + r.error.code);
        toast(head ?? (msg ? `${tr("srow.resume_failed")}: ${msg}` : tr("srow.resume_failed")), {
          kind: "error",
        });
      }
    } catch {
      if (scopeNow() !== scope) return false;
      // Never silent. Swallowing this left the caller to "resume" into a pane that
      // waits on a session nobody started, with no error and no way to retry.
      ok = false;
      toast(tr("srow.resume_failed"), { kind: "error" });
    }
    await useSessionsStore.getState().refresh();
    return ok && scopeNow() === scope;
  },
}));

/** Poll every 4s while the tab is visible AND the workspace is running — a
 * stopped/booting agent only 502s, so polling it is pure waste (docs/log/35 §35.9-9).
 * The running edge is picked up on the next tick (and wireWorkspaceRefresh fires
 * an immediate refetch). Skipped while the push channel covers this stream
 * (api/events — the poll is the fallback). Returns cleanup (StrictMode-safe). */
export function startSessionsPolling(): () => void {
  const load = () => {
    if (document.hidden) return;
    // A list asked for another scope keeps the Active view's folds inert, so until one for the
    // scope now arrives the poll runs whatever push or a stopped workspace would excuse: a frame
    // is sent only on a change, and a read that failed after a switch would never be retried.
    const stale = !sessionListIsCurrent(useSessionsStore.getState().owner, foldScopeKey());
    if (!stale && (pushHealthy() || !wsRunning(useWorkspaceStore.getState().state))) return;
    void useSessionsStore.getState().refresh();
  };
  load();
  const t = setInterval(load, 4000);
  // A tenant or member switch, or a whoami that lands late, changes the scope without a tenant
  // change the App effect would see: ask for the list of the new scope at once. A hidden tab
  // asks when it is shown again (the poll above).
  const unScope = subscribeFoldScope(() => {
    if (!document.hidden) void useSessionsStore.getState().refresh();
  });
  return () => {
    clearInterval(t);
    unScope();
  };
}

/** True when the list on screen was asked for the scope the fold keys are in now. Right after a
 *  tenant or member switch it is the previous scope's until the next list arrives, and a fold
 *  pressed on one of its rows must change nothing that is stored. Nothing received yet counts as
 *  current: there are no rows to press. */
export function useSessionListIsCurrent(): boolean {
  const scope = useSyncExternalStore(subscribeFoldScope, foldScopeKey);
  const owner = useSessionsStore((s) => s.owner);
  return sessionListIsCurrent(owner, scope);
}

/** The list, or nothing while it is still the previous scope's: for what acts on a row by itself. */
export const currentSessions = (): Session[] => {
  const { owner, sessions } = useSessionsStore.getState();
  return sessionListIsCurrent(owner, foldScopeKey()) ? sessions : [];
};

export const sessionListIsCurrent = (owner: string | null, scope: string): boolean => owner === null || owner === scope;
