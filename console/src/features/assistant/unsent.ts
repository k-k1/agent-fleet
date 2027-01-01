// The text of a suggestion's launch that may not have reached its session. A draft can lapse between
// the create and the moment its prompt is typed, and the launch form is closed by then: what the
// member wrote is kept here, for them to copy, until it arrived or they discard it.
import { create } from "zustand";
import { getTenant, getUser } from "../../core/api/client.ts";
import { readDraft, saveDraft } from "../../lib/draft.ts";

export interface Unsent {
  session: string;
  text: string;
}

const MOST = 5;

// Without a user it is kept for this page alone: the next one without a name in this browser can be
// someone else.
const key = () => (getUser() ? "af.assistant-unsent." + JSON.stringify([getUser(), getTenant()]) : null);

export const useUnsent = create<{ rev: number }>(() => ({ rev: 0 }));

let unnamed: Unsent[] = [];

export function unsentDrafts(): Unsent[] {
  if (!key()) return unnamed;
  try {
    const list: unknown = JSON.parse(readDraft(key()) || "[]");
    return Array.isArray(list) ? (list as Unsent[]) : [];
  } catch {
    return [];
  }
}

function write(list: Unsent[]) {
  if (!key()) unnamed = list;
  saveDraft(key(), list.length ? JSON.stringify(list) : "");
  useUnsent.setState((s) => ({ rev: s.rev + 1 }));
}

export const holdUnsent = (session: string, text: string) => write([...unsentDrafts().filter((u) => u.session !== session), { session, text }].slice(-MOST));
export const dropUnsent = (session: string) => write(unsentDrafts().filter((u) => u.session !== session));
