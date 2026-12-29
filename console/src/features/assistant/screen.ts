// Tells the Agent which sessions the member has on screen, so that the Assistant writes no message
// about one of them during the day (ADR 0159 decision 5). It keeps no workspace running.
import { apiJSON } from "../../core/api/client.ts";
import { useWorkspaceStore } from "../../core/store/workspace.ts";
import { allPanes } from "../../layout/ops.ts";
import { useLayoutStore } from "../../layout/store.ts";
import { useSessionsStore } from "../sessions/store.ts";
import { shownSession } from "../sessions/shown.ts";

/** Well within the 90 seconds for which the Agent takes a report as true. */
const EVERY_MS = 40_000;
/** A tab that was left open shows its sessions to nobody. */
const PRESENT_MS = 5 * 60_000;
const GESTURES = ["pointerdown", "keydown", "wheel", "touchstart"] as const;

export function sessionsOnScreen(): string[] {
  const sessions = useSessionsStore.getState().sessions;
  return [...new Set(allPanes(useLayoutStore.getState().layout).map((p) => shownSession(p, sessions)))].filter(Boolean);
}

export function wireAssistantScreen(): () => void {
  let acted = Date.now();
  const onGesture = () => {
    acted = Date.now();
  };
  const tell = () => {
    if (document.hidden || Date.now() - acted > PRESENT_MS || useWorkspaceStore.getState().state !== "running") return;
    const sessions = sessionsOnScreen();
    // A lost report costs at most a message too many, and an older Agent has no such route.
    if (sessions.length) void apiJSON("api/assistant/screen", "POST", { sessions }).catch(() => null);
  };
  for (const g of GESTURES) window.addEventListener(g, onGesture, { capture: true, passive: true });
  const timer = setInterval(tell, EVERY_MS);
  return () => {
    clearInterval(timer);
    for (const g of GESTURES) window.removeEventListener(g, onGesture, { capture: true });
  };
}
