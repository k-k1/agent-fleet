// Chat pane-open helpers (old openChat / openAssistantDraft). A conversation is
// identified by id, a not-yet-created draft by its assistant — sameTarget dedups
// so a split-open focuses an existing pane instead of duplicating (docs/log/19).
import { useLayoutStore } from "../../layout/store.ts";
import { openActive } from "../../layout/ops.ts";
import { setChatSeed } from "./chatSeed.ts";
import type { OpenTarget } from "../../layout/types.ts";

export const convTarget = (id: string): OpenTarget => ({
  content: { kind: "chat", conversationId: id, draftAssistantId: null },
});
export const draftTarget = (assistantId: string): OpenTarget => ({
  content: { kind: "chat", conversationId: null, draftAssistantId: assistantId },
});

// openChat opens (or focuses) the chat pane for a conversation. With a seed it also
// prefills the composer with a one-shot prompt; the member reviews it and presses Send.
export function openChat(conversationId: string, seed?: string): void {
  if (seed) setChatSeed(conversationId, seed);
  useLayoutStore.getState().openTarget(convTarget(conversationId));
}

// openChatAsked is openChat for a caller that keeps the text until the chat has it: `taken` is called
// then. False when the chat did not open, because the member kept an unsaved editor that it would
// have replaced, or because `wanted` no longer holds once that was answered. The seed is left only
// for a chat that opens.
export async function openChatAsked(conversationId: string, seed: string, wanted: () => boolean, taken: () => void): Promise<boolean> {
  const { layout, commitAction } = useLayoutStore.getState();
  return commitAction(openActive(layout, convTarget(conversationId)), true, () => {
    if (!wanted()) return false;
    setChatSeed(conversationId, seed, taken);
    return true;
  });
}

// openChatSplit opens the conversation in a NEW pane (split), leaving the current
// pane alone — the conv twin of openSessionChatSplit, used by Ctrl/Cmd / middle
// click on an auto-linked conversation slug.
export function openChatSplit(conversationId: string): void {
  useLayoutStore.getState().openTargetInNew(convTarget(conversationId));
}

export function openAssistantDraft(assistantId: string): void {
  useLayoutStore.getState().openTarget(draftTarget(assistantId));
}
