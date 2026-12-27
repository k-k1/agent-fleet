// Apart from the view, so that the command table and the rail do not pull it in.
import { useLayoutStore } from "../../layout/store.ts";
import type { OpenTarget } from "../../layout/types.ts";

export const assistantTarget: OpenTarget = { content: { kind: "assistant" } };

export function openAssistantMain(): void {
  useLayoutStore.getState().openTarget(assistantTarget);
}
