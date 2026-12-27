import { getFoldScopeRev } from "../../lib/foldStore.ts";
import type { Conversation } from "../../types/chat.ts";
import { chatDelete, chatGet } from "./api.ts";

/** Deletes a conversation made for an opening that did not happen: it would stay behind, empty and in
 *  no list. Another client can have used it while an editor was being confirmed (a message, a plan),
 *  so it is looked at first. `rev` is the scope it was made under: under another one it is not ours
 *  to touch. */
export async function dropUnopened(c: Pick<Conversation, "id" | "updated_at">, rev: number): Promise<void> {
  if (getFoldScopeRev() !== rev) return;
  const left = await chatGet(c.id).catch(() => null);
  if (left?.id && left.messages?.length === 0 && left.updated_at === c.updated_at && getFoldScopeRev() === rev) await chatDelete(c.id).catch(() => {});
}
