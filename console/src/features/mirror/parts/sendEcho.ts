import { create } from "zustand";
import { CHAT_UNCONFIRMED_KEY, getTenant, getUser } from "../../../core/api/client.ts";
import type { PendingEcho } from "../pendingEcho.ts";

export type SendEcho = PendingEcho & {
  id: number;
  /** The original wire prompt, kept even when a retry is refused. */
  resend?: { prompt: string; sending?: boolean };
};

const empty: SendEcho[] = [];
export const sendEchoKey = (session: string) => JSON.stringify([getUser(), getTenant(), session]);
let echoSeqCounter = 0;

function restoreUnconfirmed(): Map<string, SendEcho[]> {
  try {
    const saved = sessionStorage.getItem(CHAT_UNCONFIRMED_KEY);
    if (saved) {
      const stored = new Map<string, SendEcho[]>(JSON.parse(saved));
      for (const rows of stored.values()) {
        for (const echo of rows) {
          if (!Number.isSafeInteger(echo.id) || typeof echo.resend?.prompt !== "string") return new Map();
          echoSeqCounter = Math.max(echoSeqCounter, echo.id);
        }
      }
      return stored;
    }
  } catch {
    // An unavailable store must not prevent opening the conversation.
  }
  return new Map();
}

function saveUnconfirmed(echoes: ReadonlyMap<string, SendEcho[]>) {
  try {
    const held: Array<[string, SendEcho[]]> = [];
    for (const [session, rows] of echoes) {
      const unconfirmed = rows.flatMap((e) => e.resend ? [{ ...e, resend: { prompt: e.resend.prompt } }] : []);
      if (unconfirmed.length) held.push([session, unconfirmed]);
    }
    if (held.length) sessionStorage.setItem(CHAT_UNCONFIRMED_KEY, JSON.stringify(held));
    else sessionStorage.removeItem(CHAT_UNCONFIRMED_KEY);
  } catch {
    // The in-memory retry remains usable when storage is full or disabled.
  }
}

// A request can finish after the pane closes or changes sessions. Write to its session's
// echoes directly so the result reaches any pane that shows it now or reopens it later.
const useEchoStore = create<ReadonlyMap<string, SendEcho[]>>(restoreUnconfirmed);
export const useSendEchoes = (key: string): SendEcho[] => useEchoStore((s) => s.get(key) ?? empty);
export const getSendEchoes = (key: string): SendEcho[] => useEchoStore.getState().get(key) ?? empty;

export function updateSendEchoes(key: string, update: (echoes: SendEcho[]) => SendEcho[]) {
  useEchoStore.setState((state) => {
    const prev = state.get(key) ?? empty;
    const next = update(prev);
    if (prev === next) return state;
    const bySession = new Map(state);
    if (next.length) bySession.set(key, next);
    else bySession.delete(key);
    if (prev.some((e) => e.resend) || next.some((e) => e.resend)) saveUnconfirmed(bySession);
    return bySession;
  }, true);
}

// The discard ids whose echoes have been swept (MirrorView, withoutDiscarded), per session and at
// module level like the echoes. A discard stays listed until it is restored or closed, so it is
// swept once, when first seen: sweeping on every poll would also eat the echo of the member
// re-sending the same text after putting it back.
export const sweptDiscards = new Map<string, Set<string>>();

/** Next echo id. The counter is module-scoped, so a remount cannot collide with stashed ids. */
export const nextEchoId = (): number => ++echoSeqCounter;
