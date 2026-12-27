// Chat store (zustand): rail-list refresh tick + per-conversation busy flags
// (in-progress chips published by ChatView, read by the AssistantSection rail).
// Replaces the old chatListKey / chatBusy context slices.
//
// It also parks the state of an *in-flight* streaming turn keyed by conversation id
// (`live` accumulating text, `snapshots` final conversation). A streaming turn is a
// floating fetch that outlives the ChatView that started it, so if the pane is closed
// mid-answer the turn still finishes on the backend — but its result would otherwise be
// delivered to an unmounted component and dropped. Publishing here lets a pane that is
// re-opened on the same conversation re-attach to the live turn and pick up the final
// answer instead of a stale pre-turn snapshot (docs/log/19: "close pane mid-stream" fix).
//
// Everything kept here is one user's in one tenant, and the tab outlives both: a change of either
// empties it (bottom of this file). That turn goes on streaming afterwards, so what a turn writes
// names the scope it began under (getFoldScopeRev()), and under any other scope it is dropped.
import { useMemo } from "react";
import { create } from "zustand";
import { chatList } from "./api.ts";
import { isTransientErr } from "../../core/api/client.ts";
import { getFoldScopeRev, subscribeFoldScope } from "../../lib/foldStore.ts";
import type { Conversation, ConversationMeta, ChatStep } from "../../types/chat.ts";
import type { SessionKind } from "../../types/session.ts";

// Live in-flight turn state: the tentative answer text plus the working steps committed so
// far (docs/log/19 separation), so a re-opened pane re-attaches to both the process and the answer.
export interface LiveTurn {
  text: string;
  steps: ChatStep[];
  agent?: SessionKind;
}

interface ChatStore {
  listTick: number;
  bumpList(): void;
  // Conversation list (light metas), shared app-wide so surfaces other than the
  // left-rail AssistantSection can resolve a conversation slug ("a…") — the
  // markdown auto-linkifier gates conv-slug links on existence here, the same way
  // session slugs gate on the sessions store. null = never loaded (distinguishes
  // "no chats yet" from "haven't asked"); AssistantSection keeps it fresh while
  // mounted, ensureConvs() covers surfaces that render before/without it.
  convs: ConversationMeta[] | null;
  setConvs(convs: ConversationMeta[]): void;
  /** Forgets all that belongs to a user and tenant. Runs by itself on a change of either. */
  reset(): void;
  // Conversation id → title, published by whichever ChatView has that conversation
  // loaded. `convs` alone can't label a chat pane: it is only refreshed by the rail's
  // 15s poll (so a title the backend just auto-generated for a brand-new conversation
  // is missing) and in a pop-out window the rail never mounts at all. See useChatTitles.
  titles: Record<string, string>;
  setConvTitle(id: string, title: string): void;
  busy: Record<string, boolean>;
  markBusy(id: string, busy: boolean, scope: number): void;
  // Accumulating assistant reply + working steps of an in-flight turn, so a re-opened pane
  // can show the live answer/process rather than an empty spinner.
  live: Record<string, LiveTurn>;
  setLive(id: string, turn: LiveTurn, scope: number): void;
  clearLive(id: string, scope: number): void;
  // Latest conversation after a turn completes. Published even when the ChatView that ran
  // the turn is gone, so any pane still showing this conversation picks up the final answer.
  snapshots: Record<string, Conversation>;
  publishSnapshot(c: Conversation, scope: number): void;
}

export const useChatStore = create<ChatStore>((set) => ({
  listTick: 0,
  bumpList: () => set((s) => ({ listTick: s.listTick + 1 })),
  convs: null,
  setConvs: (convs) => set({ convs }),
  reset: () => {
    convsLoading = null;
    set({ convs: null, titles: {}, busy: {}, live: {}, snapshots: {} });
  },
  titles: {},
  setConvTitle: (id, title) =>
    set((s) => (s.titles[id] === title ? s : { titles: { ...s.titles, [id]: title } })),
  busy: {},
  markBusy: (id, b, scope) =>
    set((s) => {
      if (scope !== getFoldScopeRev()) return s;
      if (b) return s.busy[id] ? s : { busy: { ...s.busy, [id]: true } };
      if (!s.busy[id]) return s;
      const n = { ...s.busy };
      delete n[id];
      return { busy: n };
    }),
  live: {},
  setLive: (id, turn, scope) =>
    set((s) => (scope === getFoldScopeRev() ? { live: { ...s.live, [id]: turn } } : s)),
  clearLive: (id, scope) =>
    set((s) => {
      if (scope !== getFoldScopeRev() || !(id in s.live)) return s;
      const n = { ...s.live };
      delete n[id];
      return { live: n };
    }),
  snapshots: {},
  publishSnapshot: (c, scope) =>
    set((s) => (scope === getFoldScopeRev() ? { snapshots: { ...s.snapshots, [c.id]: c } } : s)),
}));

// ensureConvs loads the conversation list into the store once, for surfaces that
// need slug lookup before AssistantSection has fetched (or when it isn't mounted).
// A single in-flight promise dedups concurrent callers. A transport failure or a
// transient gateway error (api() resolves those as {error: http_5xx} while the
// agent boots — the ws-boot-view-stuck class of bug), or any other error body, leaves convs = null instead
// of confirming an empty list, so a later caller retries.
let convsLoading: Promise<void> | null = null;

/** The conversations out of a chatList() answer, or null when it is not a good one. api() RESOLVES
 * an error body (a 429, a 502) and an empty 200 body as `{}` instead of throwing, and none of them
 * is "no conversations": written into the shared list as one, they would call every existing
 * conversation missing. Only an answer without an error whose `conversations` is an array counts;
 * the Agent always sends one (`[]` for none). */
export function convsOf(r: unknown): ConversationMeta[] | null {
  const body = r as { error?: unknown; conversations?: unknown } | null;
  if (!body || body.error || isTransientErr(r) || !Array.isArray(body.conversations)) return null;
  return body.conversations as ConversationMeta[];
}

export function ensureConvs(): Promise<void> {
  if (useChatStore.getState().convs !== null) return Promise.resolve();
  if (!convsLoading) {
    const scope = getFoldScopeRev();
    const p: Promise<void> = chatList()
      .then((r) => {
        // An answer for the user and tenant it was asked under must not land after a change.
        const list = convsOf(r);
        if (list && getFoldScopeRev() === scope) useChatStore.getState().setConvs(list);
      })
      .catch(() => {})
      .finally(() => {
        if (convsLoading === p) convsLoading = null;
      });
    convsLoading = p;
  }
  return convsLoading;
}

/** Conversation id → current title. The rail's list wins where it has the
 * conversation — a rename refreshes it right away — and the per-view `titles` fill
 * in the ones it hasn't seen yet (a thread created after the last list fetch, or a
 * pop-out window where no rail ever mounts). */
export function mergeChatTitles(
  convs: ConversationMeta[] | null,
  titles: Record<string, string>,
): Map<string, string> {
  const m = new Map<string, string>(Object.entries(titles).filter(([, t]) => !!t));
  for (const c of convs ?? []) if (c.title) m.set(c.id, c.title);
  return m;
}

/** mergeChatTitles as a subscription, for surfaces that label a chat by its own
 * name (pane tab strips, the pop-out title bar) rather than the generic kind word. */
export function useChatTitles(): Map<string, string> {
  const convs = useChatStore((s) => s.convs);
  const titles = useChatStore((s) => s.titles);
  return useMemo(() => mergeChatTitles(convs, titles), [convs, titles]);
}

/** Poll every 15s while the tab is visible: bump listTick so AssistantSection's
 * useRetryLoad re-fetches. Unlike sessions/repos, chats are edited from any
 * browser on the account with no push channel between them — without this, a
 * tab open before a chat was created elsewhere never learns about it. No
 * immediate call: AssistantSection already fetches once on its own mount. */
export function startChatPolling(): () => void {
  const t = setInterval(() => {
    if (!document.hidden) useChatStore.getState().bumpList();
  }, 15000);
  return () => clearInterval(t);
}

// In the same call as the change, so nothing is drawn or read in between.
subscribeFoldScope(() => useChatStore.getState().reset());
