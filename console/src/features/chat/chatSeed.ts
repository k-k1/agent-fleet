import { getFoldScopeRev } from "../../lib/foldStore.ts";

// A tiny out-of-React handoff for the composer prefill when a chat is opened with a seed
// (e.g. a Files right-click "Open in an assistant", or a memo sent to a chat). openChat stashes
// the seed keyed by conversation id; ChatView takes it once on load and puts it in the
// composer for the member to review and send. A seed never sends a turn by itself: a turn can
// make the model act (it can read other sessions' output and call create_session), so it needs
// an explicit member action. Module-level so it doesn't need to
// thread through context, and one-shot so a re-open doesn't re-seed.
//
// A seed is of the user and tenant it was written under. The chat takes it a little after the pane
// opened, and by then someone else can be signed in: the composer would show, and keep as a draft,
// what the earlier one wrote, even where the conversation itself is refused.
const seeds = new Map<string, { text: string; rev: number; taken?: () => void }>();

/** `taken` is called when the chat takes the seed: only then may its source be given up. */
export function setChatSeed(conversationId: string, seed: string, taken?: () => void): void {
  if (seed) seeds.set(conversationId, { text: seed, rev: getFoldScopeRev(), taken });
}

// takeChatSeed returns the pending seed for a conversation and clears it (one-shot). A seed of
// another stay is cleared and not returned.
export function takeChatSeed(conversationId: string): string | undefined {
  const s = seeds.get(conversationId);
  seeds.delete(conversationId);
  if (s?.rev !== getFoldScopeRev()) return undefined;
  s.taken?.();
  return s.text;
}
