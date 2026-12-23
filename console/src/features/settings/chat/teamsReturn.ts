// The browser coming back from Microsoft's sign-in: `/?teams_oauth=ok|confirm|failed&reason=`, written by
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
/** "confirm": signed in, and the member still has to say that this account replaces the other one. */
export type TeamsOutcome = "ok" | "confirm" | TeamsReason;

// The other Console tabs learn that the connection changed, or that a sign-in failed. Every script
// on the origin can read the channel, so it carries an outcome code and nothing else. Without
// BroadcastChannel the waiting card still finds a success by polling.
const CHANNEL = "af-teams-oauth";

const asOutcome = (raw: unknown): TeamsOutcome | null =>
  raw === "ok" || raw === "confirm" ? raw : (TEAMS_REASONS.find((r) => r === raw) ?? null);

export function announceTeams(outcome: TeamsOutcome): void {
  if (typeof BroadcastChannel === "undefined") return;
  const ch = new BroadcastChannel(CHANNEL);
  ch.postMessage(outcome);
  ch.close();
}

export function onTeams(cb: (o: TeamsOutcome) => void): () => void {
  if (typeof BroadcastChannel === "undefined") return () => {};
  const ch = new BroadcastChannel(CHANNEL);
  ch.onmessage = (e: MessageEvent) => {
    const o = asOutcome(e.data);
    if (o) cb(o);
  };
  return () => ch.close();
}

// parseTeamsReturn reads the outcome, or null when the URL is not a return. An unknown reason reads
// as "failed": nothing in the query is shown as received.
export function parseTeamsReturn(search: string): TeamsOutcome | null {
  const q = new URLSearchParams(search);
  const outcome = q.get("teams_oauth");
  if (outcome === "ok" || outcome === "confirm") return outcome;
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

// Set when the browser blocked the new tab and the sign-in runs in the Console tab itself.
// sessionStorage belongs to the tab, but a tab opened from it starts with a copy, so every start sets
// or clears it before opening one.
const SAME_TAB_KEY = "af.teams_oauth.same_tab";
export function setTeamsSameTab(on: boolean): void {
  try {
    if (on) sessionStorage.setItem(SAME_TAB_KEY, "1");
    else sessionStorage.removeItem(SAME_TAB_KEY);
  } catch {
    /* ignore */
  }
}
export function takeTeamsSameTab(): boolean {
  try {
    const on = sessionStorage.getItem(SAME_TAB_KEY) === "1";
    sessionStorage.removeItem(SAME_TAB_KEY);
    return on;
  } catch {
    return false;
  }
}
