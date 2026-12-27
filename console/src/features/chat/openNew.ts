import { getFoldScopeRev } from "../../lib/foldStore.ts";
import { memberKnown, useTenantStore } from "../../core/store/tenant.ts";
import type { Conversation } from "../../types/chat.ts";
import { dropUnopened } from "./dropUnopened.ts";
import { openChatAsked } from "./open.ts";

/** How long an action waits for the Console to learn who is signed in. */
const KNOWN_WITHIN_MS = 10_000;

/** "failed": no conversation was made. "kept": the member kept an unsaved editor the chat would have
 *  replaced. "left": another user or tenant came meanwhile, and there is nobody to tell. */
export type NewChat = "opened" | "failed" | "kept" | "left";

/** Makes a conversation and opens it with a text in its composer. The text is of the user and tenant
 *  the action began under, and the chat opens only for them: `create` can take seconds, and the
 *  confirmation of an unsaved editor as long as the member likes. An action that began before the
 *  Console knew who is signed in is of whoever that turns out to be. */
export async function openNewChat(create: () => Promise<Conversation>, seedOf: (c: Conversation) => string | undefined): Promise<NewChat> {
  let rev = getFoldScopeRev();
  if (!useTenantStore.getState().resolved) {
    if (!(await memberKnown(KNOWN_WITHIN_MS))) return "failed";
    rev = getFoldScopeRev();
  }
  const mine = () => getFoldScopeRev() === rev;
  const c = await create().catch(() => null);
  if (!mine()) return "left";
  if (!c?.id) return "failed";
  if (await openChatAsked(c.id, seedOf(c) ?? "", mine)) return "opened";
  if (!mine()) return "left";
  void dropUnopened(c, rev);
  return "kept";
}
