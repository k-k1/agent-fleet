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

/** Whose text it is: fixed when the launch is pressed, since its answer can come after a switch of
 *  the user or the tenant. Without a user it is kept for this stay alone, not stored: the next one
 *  without a name in this browser can be someone else. */
export interface Owner {
  key: string | null;
  rev: number;
}

export const unsentOwner = (): Owner => ({
  key: getUser() ? "af.assistant-unsent." + JSON.stringify([getUser(), getTenant()]) : null,
  rev: getFoldScopeRev(),
});

export const useUnsent = create<{ rev: number }>(() => ({ rev: 0 }));

const unnamed = new Map<number, Unsent[]>();

export function unsentDrafts(of: Owner = unsentOwner()): Unsent[] {
  if (!of.key) return unnamed.get(of.rev) ?? [];
  try {
    const list: unknown = JSON.parse(readDraft(of.key) || "[]");
    return Array.isArray(list) ? (list as Unsent[]) : [];
  } catch {
    return [];
  }
}

function write(of: Owner, list: Unsent[]) {
  if (of.key) saveDraft(of.key, list.length ? JSON.stringify(list) : "");
  else unnamed.set(of.rev, list);
  useUnsent.setState((s) => ({ rev: s.rev + 1 }));
}

export const holdUnsent = (of: Owner, session: string, text: string) =>
  write(of, [...unsentDrafts(of).filter((u) => u.session !== session), { session, text }].slice(-MOST));

export function dropUnsent(session: string) {
  const of = unsentOwner();
  write(of, unsentDrafts(of).filter((u) => u.session !== session));
}
