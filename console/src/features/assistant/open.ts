// Apart from the view, so that the command table and the rail do not pull it in.
import { create } from "zustand";
import { useLayoutStore } from "../../layout/store.ts";
import type { SourceChoice } from "./api.ts";
import type { OpenTarget } from "../../layout/types.ts";

export const assistantTarget: OpenTarget = { content: { kind: "assistant" } };

/** `n` goes up when the conversation is asked for: a view that is open goes to it, to `message` if one
 *  is named, and loads again. */
export const useAssistantAsked = create<{ n: number; message: string }>(() => ({ n: 0, message: "" }));

export function openAssistantMain(message = ""): void {
  useAssistantAsked.setState((s) => ({ n: s.n + 1, message }));
  useLayoutStore.getState().openTarget(assistantTarget);
}

/** Counts the changes of the settings, so that a view that is open reads them. `sources` are those of the
 *  last answer. */
export const useSettingsChanged = create<{ n: number; sources?: SourceChoice[] }>(() => ({ n: 0 }));
