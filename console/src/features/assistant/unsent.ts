// The text of a suggestion's launch that may not have reached its session. A draft can lapse between
// the create and the moment its prompt is typed, and the launch form is closed by then: what the
// member wrote is kept here, for them to copy, until it arrived or they discard it.
import { create } from "zustand";
import { getTenant, getUser } from "../../core/api/client.ts";
import { readDraft, saveDraft } from "../../lib/draft.ts";
import { getFoldScopeRev } from "../../lib/foldStore.ts";

export interface Unsent {
  session: string;
  text: string;
}

const MOST = 5;

// Names the sign-in this browser is in. A logout removes it with every other `af` key, in every
// tab, and the next one to press a launch makes another.
const SIGN_IN = "af.assistant-signin";

function signIn(): string {
  const now = readDraft(SIGN_IN);
  if (now) return now;
  saveDraft(SIGN_IN, Math.random().toString(36).slice(2));
  return readDraft(SIGN_IN);
}

/** Whose text it is: the member, the tenant and the sign-in it was typed under, fixed when the launch
 *  is pressed, since its answer can come after any of them has changed. Without a user it is kept for
 *  this stay alone, not stored: the next one without a name in this browser can be someone else. */
export interface Owner {
  user: string;
  key: string | null;
  sign: string;
  rev: number;
}

const keyOf = (user: string) => (user ? "af.assistant-unsent." + JSON.stringify([user, getTenant()]) : null);

export function unsentOwner(): Owner {
  const user = getUser();
  return { user, key: keyOf(user), sign: user ? signIn() : "", rev: getFoldScopeRev() };
}

export const useUnsent = create<{ rev: number }>(() => ({ rev: 0 }));

const unnamed = new Map<number, Unsent[]>();

function read(key: string | null, rev: number): Unsent[] {
  if (!key) return unnamed.get(rev) ?? [];
  try {
    const list: unknown = JSON.parse(readDraft(key) || "[]");
    return Array.isArray(list) ? (list as Unsent[]) : [];
  } catch {
    return [];
  }
}

export const unsentDrafts = (): Unsent[] => read(keyOf(getUser()), getFoldScopeRev());

/** The only way the text is written. A stored one is dropped unless its owner is still who is signed
 *  in, under the same sign-in. */
function write(of: Owner, change: (list: Unsent[]) => Unsent[]) {
  if (of.key && (of.user !== getUser() || !of.sign || readDraft(SIGN_IN) !== of.sign)) return;
  const list = change(read(of.key, of.rev));
  if (of.key) saveDraft(of.key, list.length ? JSON.stringify(list) : "");
  else unnamed.set(of.rev, list);
  useUnsent.setState((s) => ({ rev: s.rev + 1 }));
}

export const holdUnsent = (of: Owner, session: string, text: string) =>
  write(of, (list) => [...list.filter((u) => u.session !== session), { session, text }].slice(-MOST));

export const dropUnsent = (session: string) =>
  write(unsentOwner(), (list) => list.filter((u) => u.session !== session));
