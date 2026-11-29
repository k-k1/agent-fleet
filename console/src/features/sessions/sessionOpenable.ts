// Kept apart from open.ts, which pulls in the layout and session stores: a menu item (and its
// node tests) can ask whether a session would open without loading them.
import { agentOf } from "../../agents/registry.ts";
import type { Session } from "../../types/session.ts";

// sessionOpenable — would openSessionFromList lead anywhere? The same conditions without the side
// effect, for a menu item that has to say it is disabled before it is pressed.
export function sessionOpenable(s: Session, running: boolean): boolean {
  if (s.studio || s.alive || agentOf(s.kind).caps.transcript) return true;
  return s.resumable !== false && running;
}
