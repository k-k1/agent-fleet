// Apart from the view, so that the command table and the rail do not pull it in.
import { create } from "zustand";
import { useLayoutStore } from "../../layout/store.ts";
import type { OpenTarget } from "../../layout/types.ts";

export const assistantTarget: OpenTarget = { content: { kind: "assistant" } };

/** `n` goes up when the conversation is asked for: a view that is open goes to it and loads again. */
export const useAssistantAsked = create<{ n: number }>(() => ({ n: 0 }));

export function openAssistantMain(): void {
  useAssistantAsked.setState((s) => ({ n: s.n + 1 }));
  useLayoutStore.getState().openTarget(assistantTarget);
}
