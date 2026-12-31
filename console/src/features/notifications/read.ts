import type { FleetNotification } from "./store.ts";
import type { Layout, View } from "../../layout/types.ts";
import { wasMessageShown } from "../assistant/talk.ts";
import { shownSession } from "../sessions/shown.ts";

const unreadFor = (n: FleetNotification, sessionName: string): boolean =>
  !n.seen && n.target.type === "session" && n.target.id === sessionName;

/** A session report's destination is the operator CONVERSATION, not the reporting session
 *  (docs/log/30) — the conversation id rides the payload. So is each chat-* notice's. */
export const opensConversation = (n: FleetNotification): boolean =>
  (n.kind === "session-report" || n.kind === "chat-auto-paused" || n.kind === "chat-context-pressure" || n.kind === "chat-context-overflow") &&
  typeof n.payload.conversation_id === "string" && !!n.payload.conversation_id;

/** Unseen events a pane showing this session acknowledges: its own, minus those whose
 *  destination is a conversation (they are acknowledged where they point). */
export function unseenSessionEventIDs(items: FleetNotification[], sessionName: string): string[] {
  if (!sessionName) return [];
  return items.filter((n) => unreadFor(n, sessionName) && !opensConversation(n)).map((n) => n.id);
}

/** Unseen events whose destination is this conversation. */
export function unseenConversationEventIDs(items: FleetNotification[], conversationId: string): string[] {
  if (!conversationId) return [];
  return items.filter((n) => !n.seen && opensConversation(n) && n.payload.conversation_id === conversationId).map((n) => n.id);
}

/** The Assistant's message that n is about: the Control Plane puts "agent:" before its id. */
export const assistantMessageOf = (n: FleetNotification): string => (n.kind === "assistant-message" ? n.id.replace(/^agent:/, "") : "");

/** The unseen events of the Assistant's messages that `shown` holds. The view marks them itself, once a
 *  message was on screen: its pane can show "To do", or a conversation from before the message. */
export const unseenAssistantEventIDs = (items: FleetNotification[], shown: (message: string) => boolean): string[] =>
  items.filter((n) => !n.seen && n.kind === "assistant-message" && shown(assistantMessageOf(n))).map((n) => n.id);

/** Does this one session still carry an unseen notification? A rail row subscribes to this
 *  rather than to the item list, so another session's notification does not re-render it. */
export const hasUnreadFor = (items: FleetNotification[], sessionName: string): boolean =>
  !!sessionName && items.some((n) => unreadFor(n, sessionName));

/** Session names carrying at least one unseen notification, sorted. */
export function unreadSessionNames(items: FleetNotification[]): string[] {
  const names = new Set<string>();
  for (const n of items) {
    if (!n.seen && n.target.type === "session" && n.target.id) names.add(n.target.id);
  }
  return [...names].sort();
}

/** unreadSessionNames folded into one string, for callers that need the whole set.
 *  A store selector returning a fresh Set or array would re-render every subscriber on each
 *  poll (5s); this value is Object.is-comparable, so a render only follows a real change.
 *  Newline is safe as the separator: a session name is a generated slug. */
export const unreadSessionKey = (items: FleetNotification[]): string => unreadSessionNames(items).join("\n");

/** Is this notification's destination what the view shows? A report's destination is its
 *  conversation; everything else aimed at a session is that session. */
export function destinationShown(n: FleetNotification, view: View | null | undefined, sessions: Parameters<typeof shownSession>[1], layout?: Layout): boolean {
  if (opensConversation(n)) return view?.content.kind === "chat" && view.content.conversationId === n.payload.conversation_id;
  if (n.kind === "assistant-message") return wasMessageShown(assistantMessageOf(n));
  return n.target.type === "session" && !!n.target.id && shownSession(view, sessions, layout) === n.target.id;
}
