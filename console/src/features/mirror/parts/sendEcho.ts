import { create } from "zustand";
import { CHAT_UNCONFIRMED_KEY, getTenant, getUser } from "../../../core/api/client.ts";
import type { PendingEcho } from "../pendingEcho.ts";
import type { Attachment } from "../../../lib/attachDraft.ts";

export type SendEcho = PendingEcho & { id: number };

const empty: SendEcho[] = [];
export const sendEchoKey = (session: string) => JSON.stringify([getUser(), getTenant(), session]);
let echoSeqCounter = 0;

function restoreUnconfirmed(): Map<string, SendEcho[]> {
  const restored = new Map<string, SendEcho[]>();
  try {
    const saved: unknown = JSON.parse(sessionStorage.getItem(CHAT_UNCONFIRMED_KEY) ?? "[]");
    if (!Array.isArray(saved)) return restored;
    for (const entry of saved) {
      if (!Array.isArray(entry) || typeof entry[0] !== "string" || !Array.isArray(entry[1])) continue;
      const rows: SendEcho[] = [];
      for (const echo of entry[1] as SendEcho[]) {
        if (!echo || !Number.isSafeInteger(echo.id) || !Number.isSafeInteger(echo.sinceIdx) ||
          typeof echo.text !== "string" || typeof echo.resend?.prompt !== "string" ||
          (echo.attachmentPaths !== undefined && !Array.isArray(echo.attachmentPaths))) continue;
        rows.push({ ...echo, requireUserTurn: true, resend: { prompt: echo.resend.prompt } });
        echoSeqCounter = Math.max(echoSeqCounter, echo.id);
      }
      if (rows.length) restored.set(entry[0], rows);
    }
  } catch {
    // An unavailable store must not prevent opening the conversation.
  }
  return restored;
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

/** What a refused send gives back when the view that sent it is gone (the conversation moved to
 *  another pane, or the pane was closed): the next view of the session takes it into its composer.
 *  In memory only, like the attachments' bytes. */
export interface Refused {
  draft: string;
  staged: Attachment[];
}
const useRefusedStore = create<ReadonlyMap<string, Refused[]>>(() => new Map());
export const useRefused = (key: string): Refused[] | undefined => useRefusedStore((s) => s.get(key));
export const holdRefused = (key: string, refused: Refused): void =>
  useRefusedStore.setState((s) => new Map(s).set(key, [...(s.get(key) ?? []), refused]), true);
export function takeRefused(key: string): Refused[] {
  const held = useRefusedStore.getState().get(key) ?? [];
  if (held.length) {
    useRefusedStore.setState((s) => {
      const next = new Map(s);
      next.delete(key);
      return next;
    }, true);
  }
  return held;
}

/** Next echo id. The counter is module-scoped, so a remount cannot collide with stashed ids. */
export const nextEchoId = (): number => ++echoSeqCounter;
