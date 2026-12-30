import { create } from "zustand";
import { api, getTenant, getUser } from "../../core/api/client.ts";
import { useTenantStore } from "../../core/store/tenant.ts";

export interface SharedSession {
  id: string;
  /** The owner's normalised key (`a@x.com` → `a-x-com`), used for grouping and persisted keys. */
  ownerUserKey: string;
  /** The owner's login id (email address). This is what gets displayed — see ownerLabel(). */
  ownerEmail?: string;
  name: string;
  kind: string;
  repo?: string;
  workingCopyId?: string;
  title?: string;
  label?: string;
  createdAt?: string;
  state: "running" | "stopped" | string;
  permission: "ro" | "rw";
  workspaceState: string;
  worktree?: boolean;
  parent?: string;
  /** Branch the working copy currently has checked out (displayed as on the owner's repo row). */
  branch?: string;
  /**
   * Live state of a running session (working | question | plan | permission | blocked |
   * compacting; empty = waiting for input). Empty while stopped. Feeds the same state chip as on
   * the owner side; its freshness depends on the list's sync throttle (60s by default) plus the
   * reload button (docs/log/59 §3).
   */
  activity?: string;
}

/**
 * How an owner is named. People identify themselves by their login id, so prefer email and fall
 * back to the normalised key only for an identity that has none (an admin added it by user_key
 * alone). Never use this for grouping or localStorage keys — those take identity from
 * ownerUserKey.
 */
export function ownerLabel(o: { ownerUserKey: string; ownerEmail?: string }): string {
  return o.ownerEmail || o.ownerUserKey;
}

interface SharedSessionsStore {
  sessions: SharedSession[];
  /** force=true (the section's reload button) also asks the owner for a fresh inventory. */
  refresh(force?: boolean): Promise<void>;
}

export const useSharedSessionsStore = create<SharedSessionsStore>((set) => ({
  sessions: [],
  async refresh(force?: boolean) {
    // The default poll only reads the CP's DB snapshot (it reaches the owner's Workspace at most
    // once a minute). Only ?refresh=1 bypasses that throttle, because "right now" is wanted for a
    // state badge or a deletion only when a person asked for it.
    const d = await api("api/shared-sessions" + (force ? "?refresh=1" : "")).catch(() => ({ sessions: [] }));
    if (!d?.error) set({ sessions: Array.isArray(d.sessions) ? d.sessions : [] });
  },
}));

/** "Show this shared session in the rail" signal; the shell brings the Shared view forward. */
export const useSharedReveal = create<{ id: string | null; n: number; reveal(id: string): void }>((set) => ({
  id: null,
  n: 0,
  reveal: (id) => set((s) => ({ id, n: s.n + 1 })),
}));

export function startSharedSessionsPolling(): () => void {
  const load = () => { if (!document.hidden) void useSharedSessionsStore.getState().refresh(); };
  load();
  const timer = window.setInterval(load, 5000);
  document.addEventListener("visibilitychange", load);
  return () => { window.clearInterval(timer); document.removeEventListener("visibilitychange", load); };
}

// Owner side: the shares (session/repo/worktree) this user created. Both the "shared" badge on
// SessionRow/RepoRow and ShareListModal read it. Lightweight rows only, no conversation bodies.
export interface MyShare {
  id: string;
  recipientUserKey: string;
  scope: { type: string; key: string };
  permission: "ro" | "rw";
}

interface MySharesStore {
  shares: MyShare[];
  /** Resolves true when `shares` is at least as new as this call. A failed read keeps the list, but
   *  never one of another workspace or member. */
  refresh(): Promise<boolean>;
}

// Reads overlap (the poll, the dialogs), and one that began earlier can answer last: only a read
// that began after the one on screen may replace it.
let sharesAsked = 0;
let sharesShown = 0;
let sharesOwner = "";
const sharesOwnerNow = () => getTenant() + "\n" + getUser();

export const useMySharesStore = create<MySharesStore>((set) => ({
  shares: [],
  async refresh() {
    const mine = ++sharesAsked;
    const owner = sharesOwnerNow();
    if (sharesOwner !== owner) {
      // The list on screen is another workspace's: it goes now, not when the answer is here.
      sharesOwner = owner;
      sharesShown = 0;
      set({ shares: [] });
    }
    const d = await api("api/session-shares").catch(() => null);
    // Both: after a switch away and back, the list is the other workspace's until it is read again.
    if (owner !== sharesOwnerNow() || owner !== sharesOwner) return false;
    if (!d?.error && Array.isArray(d?.shares) && mine > sharesShown) {
      sharesShown = mine;
      set({ shares: d.shares });
    }
    return sharesShown >= mine;
  },
}));

// A switch of workspace or account drops the list at once, not at the next poll: an open share
// dialog and the rows' marks would show the previous member's shares until then. Read again rather
// than only cleared, so that the dialog does not say nothing is shared while the poll is awaited.
useTenantStore.subscribe?.((s, prev) => {
  if (s.tenant === prev.tenant && s.identityRev === prev.identityRev) return;
  // Before the first read there is no list to drop, and whoever wants one asks for it.
  if (sharesAsked > 0) void useMySharesStore.getState().refresh();
});

export function startMySharesPolling(): () => void {
  const load = () => { if (!document.hidden) void useMySharesStore.getState().refresh(); };
  load();
  const timer = window.setInterval(load, 5000);
  document.addEventListener("visibilitychange", load);
  return () => { window.clearInterval(timer); document.removeEventListener("visibilitychange", load); };
}
