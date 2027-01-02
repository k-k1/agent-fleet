// Session-open helpers: the navigation verbs the rail (and later the mirror /
// modals) use to put a session on screen. Old showTerminal/showTerminalSplit.
//
// TODO(P5): the old console opened chat-capable sessions (claude) in the chat
// mirror by default (showChat/showChatSplit). Until MirrorView is ported, every
// open lands on the terminal; a stopped session shows the resume mask instead of
// read-only history.
import { sessionOpenable } from "./sessionOpenable.ts";
import { useLayoutStore } from "../../layout/store.ts";
import { activeCell, activePane, allCells, bringForward, openActive, openInNew } from "../../layout/ops.ts";
import { mobileMatches } from "../../lib/device.ts";
import { popoutMode } from "../../lib/popoutMode.ts";
import { closeNavDrawer } from "../../app/useNavDrawer.ts";
import { reconnectSession } from "../../terminal/service.ts";
import { agentOf } from "../../agents/registry.ts";
import { getSettings } from "../../lib/settings.ts";
import { activeWorkingSet } from "../../lib/workingSetsStore.ts";
import { useSessionsStore } from "./store.ts";
import { useSchedulesStore } from "../schedules/store.ts";
import { railOrder, rotatableSessions, rotateTarget, rotationCurrent, sessionsElsewhere } from "./rotate.ts";
import type { RotateTarget } from "./rotate.ts";
import type { Session } from "../../types/session.ts";
import { openImagegen } from "../imagegen/open.ts";
import { coordinatedProject, openProject } from "../projects/open.ts";
import { useReposStore } from "../repos/store.ts";

// Where opening a session by name means another pane than its own. Every ordinary opener asks
// here: a session bound to an image studio opens in the studio pane (ADR 0100 decision 10), and a
// project's coordinator in the project's pane (ADR 0158 decision 12). Both embed the mirror, and a
// second mirror on the same session would fight it over the composer draft, the attachments and
// the send echo. True when it was routed there.
function openHostOf(name: string, { split = false, studio, byKeyboard = false }: { split?: boolean; studio?: string; byKeyboard?: boolean } = {}): boolean {
  const studioId = studio ?? useSessionsStore.getState().sessions.find((s) => s.name === name)?.studio;
  if (studioId) {
    void openImagegen({ studioId, newPane: split });
    return true;
  }
  const projectId = coordinatedProject(name);
  if (!projectId) return false;
  openProject(projectId, { split, byKeyboard });
  return true;
}

const ownPane = (name: string) => ({ content: { kind: "terminal" as const, chat: true }, session: name });

/** The session's own pane on purpose, for a coordinator that would otherwise open its project. The
 *  pane it has already can sit in a column that a phone hides, and is brought forward. */
export function openSessionOwnPane(name: string): void {
  const { layout, commit } = useLayoutStore.getState();
  let next = openActive(layout, ownPane(name));
  if (mobileMatches()) next = bringForward(next, layout.activeCellId);
  if (JSON.stringify(next) === JSON.stringify(layout)) closeNavDrawer();
  commit(next);
}

export function openSessionTerminal(name: string): void {
  useLayoutStore.getState().openTarget({ content: { kind: "terminal", chat: false }, session: name });
  // Re-clicking an already-open but disconnected session doesn't change the
  // pane's props (the declarative attach won't re-run) — revive its dropped
  // socket here so clicking a "[disconnected]" row reconnects it.
  reconnectSession(name);
}

export function openSessionTerminalSplit(name: string): void {
  const { layout, commit } = useLayoutStore.getState();
  const target = { content: { kind: "terminal" as const, chat: false }, session: name };
  const phone = mobileMatches();
  // A minimal pop-out tab has one pane by design (openTargetInNew).
  let next = popoutMode() === "popout" ? openActive(layout, target) : openInNew(layout, target, { mobile: phone });
  // The terminal it has already can sit in a column that a phone hides.
  if (phone) next = bringForward(next, layout.activeCellId);
  commit(next);
  reconnectSession(name);
}

// Chat-mirror opens: a chat-capable session (claude) opens the Markdown mirror
// by default — alive: the PTY still attaches in the background; stopped: the
// history shows read-only without resuming ("resume and continue" resumes explicitly).
export function openSessionChat(name: string): void {
  if (openHostOf(name)) return;
  useLayoutStore.getState().openTarget(ownPane(name));
}

export function openSessionChatSplit(name: string): void {
  if (openHostOf(name, { split: true })) return;
  useLayoutStore.getState().openTargetInNew({ content: { kind: "terminal", chat: true }, session: name });
}

// openSessionDefault — the ordinary way to open a running session: a chat-capable kind
// (claude and friends) opens the mirror, anything else the terminal. Same rule as clicking
// a row in the left rail (SessionRow), so that other routes in — rotating by swipe — do not
// land on a different surface. A coordinator stays in its own pane here: rotation swaps the
// session of the active pane, and the project's pane has none to rotate from.
export function openSessionDefault(s: Session): void {
  if (s.studio && openHostOf(s.name, { studio: s.studio })) return;
  if (agentOf(s.kind).caps.chat) useLayoutStore.getState().openTarget(ownPane(s.name));
  else openSessionTerminal(s.name);
}

// openSessionFromList — where a row from a list opens. The destination depends on whether
// the session is alive, whether the kind has a transcript, and whether its working folder
// still exists, so having the left rail's rows (SessionRow) and the command palette's
// session rows each spell the conditions out would drift. This is the single source of truth.
//
//   alive                    → mirror for a chat-capable kind, terminal otherwise
//   stopped, has transcript  → read-only history (no resume; the transcript lives in the
//                              agent's home, so it opens even when the folder is gone)
//   stopped, no transcript   → terminal replay, but only when the folder still exists
//                              (resumable !== false) and the workspace is running
//
// byKeyboard = a key opened it; a project's pane then takes the focus.
// running = whether the workspace is running. Returns false when nothing could be opened, so
// the caller does not silently let a click do nothing.
export function openSessionFromList(s: Session, split: boolean, running: boolean, byKeyboard = false): boolean {
  if (openHostOf(s.name, { split, studio: s.studio, byKeyboard })) return true;
  if (!sessionOpenable(s, running)) return false;
  const caps = agentOf(s.kind).caps;
  if (s.alive) {
    (caps.chat
      ? split ? openSessionChatSplit : openSessionChat
      : split ? openSessionTerminalSplit : openSessionTerminal)(s.name);
    return true;
  }
  if (caps.transcript) {
    (split ? openSessionChatSplit : openSessionChat)(s.name);
    return true;
  }
  if (s.resumable !== false && running) {
    (split ? openSessionTerminalSplit : openSessionTerminal)(s.name);
    return true;
  }
  return false;
}

/** Rotates the running sessions by delta and opens the result in the active pane — swapping
 * which session the pane shows, not moving between panes (docs/log/29), so a session open in another pane is skipped. Returns the
 * destination, or null when there is no candidate or only one, so the caller can say "there
 * are no others". */
export function rotateRunningSession(delta: number): RotateTarget | null {
  const sessions = useSessionsStore.getState().sessions;
  const order = railOrder(sessions, useReposStore.getState().repos, activeWorkingSet(getSettings()), useSchedulesStore.getState().shownIds);
  const layout = useLayoutStore.getState().layout;
  const list = rotatableSessions(order, sessionsElsewhere(allCells(layout), activeCell(layout)?.id ?? "", sessions));
  const current = rotationCurrent(activePane(layout), sessions);
  const target = rotateTarget(list, current, delta, order);
  if (target) openSessionDefault(target.session);
  return target;
}

// The first prompt is NOT delivered from here. Waiting for alive in the browser only runs
// while the Console is open, and typing a fixed delay after alive (tmux exists) can be eaten
// by the CLI's startup screen. The Agent delivers it from the create request's
// initial_prompt (or /input {when_ready} when there are attachments), with the wait, the
// second Enter and a delivery check, and it runs with the Console closed (useStartWork.ts).

// openSessionByName opens a session the caller knows only by name — a move's target, which the
// list may not have caught up with yet. Every move target can read a transcript (ADR 0115
// decision 9), so the mirror is right even before the list says what kind it is.
export function openSessionByName(name: string): void {
  const s = useSessionsStore.getState().sessions.find((x) => x.name === name);
  if (s) openSessionFromList(s, false, true);
  else openSessionChat(name);
}
