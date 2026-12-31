// Tells the Agent which sessions the member has on screen, so that the Assistant writes no message
// about one of them during the day (ADR 0159 decision 5). It keeps no workspace running.
import { apiJSON } from "../../core/api/client.ts";
import { useWorkspaceStore } from "../../core/store/workspace.ts";
import { mobileMatches } from "../../lib/device.ts";
import { visiblePanes } from "../../layout/ops.ts";
import { useLayoutStore } from "../../layout/store.ts";
import { currentSessions, useSessionsStore } from "../sessions/store.ts";
import { shownSession } from "../sessions/shown.ts";

/** Well within the 90 seconds for which the Agent takes a report as true. */
const EVERY_MS = 40_000;
/** A tab that was left open shows its sessions to nobody. */
const PRESENT_MS = 5 * 60_000;
const GESTURES = ["pointerdown", "keydown", "wheel", "touchstart"] as const;

export function sessionsOnScreen(): string[] {
  const sessions = currentSessions();
  const { layout } = useLayoutStore.getState();
  return [...new Set(visiblePanes(layout, mobileMatches()).map((p) => shownSession(p, sessions, layout)))].filter(Boolean);
}

export function wireAssistantScreen(): () => void {
  let acted = Date.now();
  let told: { at: number; names: string[] } = { at: 0, names: [] };
  const tell = () => {
    if (document.hidden || Date.now() - acted > PRESENT_MS || useWorkspaceStore.getState().state !== "running") return;
    const sessions = sessionsOnScreen();
    // A lost report costs at most a message too many, and an older Agent has no such route.
    if (sessions.length) told = { at: Date.now(), names: sessions };
    if (sessions.length) void apiJSON("api/assistant/screen", "POST", { sessions }).catch(() => null);
  };
  // One that comes on screen is told at once: the Agent may be about to write of it.
  const changed = () => {
    if (Date.now() - told.at >= EVERY_MS || sessionsOnScreen().some((n) => !told.names.includes(n))) tell();
  };
  const onGesture = () => {
    const away = Date.now() - acted > PRESENT_MS;
    acted = Date.now();
    if (away) changed();
  };
  const offs = [useLayoutStore.subscribe(changed), useSessionsStore.subscribe(changed), useWorkspaceStore.subscribe(changed)];
  document.addEventListener("visibilitychange", changed);
  for (const g of GESTURES) window.addEventListener(g, onGesture, { capture: true, passive: true });
  const timer = setInterval(tell, EVERY_MS);
  return () => {
    clearInterval(timer);
    offs.forEach((off) => off());
    document.removeEventListener("visibilitychange", changed);
    for (const g of GESTURES) window.removeEventListener(g, onGesture, { capture: true });
  };
}
