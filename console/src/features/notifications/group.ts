// The group a notification belongs to, by the origin its Agent stamped. An older Control Plane sends no
// origin: its rows are sessions', except the Assistant's, which its kind names.
export type NotificationGroup = "sessions" | "project" | "assistant";

export const NOTIFICATION_GROUPS: NotificationGroup[] = ["sessions", "project", "assistant"];

export function notificationGroup(n: { kind: string; originRoot?: string }): NotificationGroup {
  if (n.kind === "assistant-message" || n.originRoot === "assistant") return "assistant";
  return n.originRoot === "project" ? "project" : "sessions";
}

/** The project's name on a project's notification, "" for any other. */
export const notificationProject = (n: { originRoot?: string; originProject?: string }): string =>
  n.originRoot === "project" ? (n.originProject ?? "") : "";
