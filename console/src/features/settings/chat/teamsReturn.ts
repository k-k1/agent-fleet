// The browser coming back from Microsoft's sign-in: `/?teams_oauth=ok|failed&reason=`, written by
// the Control Plane's callback (control-plane/oauth_teams.go teamsOAuthReasons).

export const TEAMS_REASONS = [
  "state_unknown",
  "state_expired",
  "session",
  "workspace_unreachable",
  "internal",
  "app_changed",
  "authorization_denied",
  "admin_consent_required",
  "app_credentials",
  "token_exchange_failed",
  "id_token_invalid",
  "failed",
] as const;
export type TeamsReason = (typeof TEAMS_REASONS)[number];

// parseTeamsReturn reads the outcome, or null when the URL is not a return. An unknown reason reads
// as "failed": nothing in the query is shown as received.
export function parseTeamsReturn(search: string): "ok" | TeamsReason | null {
  const q = new URLSearchParams(search);
  const outcome = q.get("teams_oauth");
  if (outcome === "ok") return "ok";
  if (outcome !== "failed") return null;
  return TEAMS_REASONS.find((r) => r === q.get("reason")) ?? "failed";
}

// stripTeamsReturn removes the return's parameters so a reload does not replay the notice.
export function stripTeamsReturn(search: string): string {
  const q = new URLSearchParams(search);
  q.delete("teams_oauth");
  q.delete("reason");
  const s = q.toString();
  return s ? "?" + s : "";
}
