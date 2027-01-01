// Sign-in for registered MCP servers that require OAuth (ADR 0119 P2): the pure parts. The wire is the
// Control Plane's (control-plane/internal/mcpsignin): start / disconnect / client id go through
// POST|DELETE|PUT api/mcp-servers/{id}/oauth…, the status is the Agent's (GET …/oauth), and the
// browser comes back to `/?mcp_oauth=ok|failed&server=&reason=&registration=`. Everything in
// that query is untrusted text: it is read against closed sets and shown only as our own words.

export type OAuthState = "not_signed_in" | "connected" | "sign_in_again" | "needs_more_permission";
export const OAUTH_STATES: readonly OAuthState[] = ["not_signed_in", "connected", "sign_in_again", "needs_more_permission"];

// How the client id was obtained.
// "tenant": the client the tenant pre-registered for a distributed server (ADR 0119 decision 9).
export type OAuthRegistration = "preregistered" | "tenant" | "cimd" | "dcr";
export const OAUTH_REGISTRATIONS: readonly OAuthRegistration[] = ["preregistered", "tenant", "cimd", "dcr"];

// Why an upstream refused a call with 403 (agent: mcpreg.Refusal): a closed set of kinds and the few
// fields that are safe to show. Never the upstream's own text.
export type RefusalKind = "service_disabled" | "insufficient_scope" | "permission_denied" | "scope_not_distributed";
export interface Refusal {
  kind: RefusalKind;
  service?: string; // service_disabled: the API host to enable
  scope?: string; // insufficient_scope: the permission asked for
  at: number; // unix seconds
}
const REFUSAL_KINDS: readonly RefusalKind[] = ["service_disabled", "insufficient_scope", "permission_denied", "scope_not_distributed"];

// asRefusal reads a refusal defensively: an unknown kind is dropped, and the fields are text only.
export function asRefusal(v: unknown): Refusal | undefined {
  const r = (v ?? undefined) as Record<string, unknown> | undefined;
  const kind = REFUSAL_KINDS.find((k) => k === r?.kind);
  if (!r || !kind) return undefined;
  return {
    kind,
    service: typeof r.service === "string" && r.service !== "" ? r.service : undefined,
    scope: typeof r.scope === "string" && r.scope !== "" ? r.scope : undefined,
    at: typeof r.at === "number" ? r.at : 0,
  };
}

// GET api/mcp-servers/{id}/oauth (agent: mcpreg.OAuthStatus). No token appears in it.
export interface OAuthStatus {
  serverId: string;
  state: OAuthState;
  issuer?: string;
  registration?: OAuthRegistration;
  scopes?: string[];
  expiresAt?: number; // unix seconds; 0/absent = the server did not say
  connectedAt?: number;
  grantGeneration?: string;
  stepUpScope?: string;
  // The grant was not made for this server as it is now (ADR 0146 decision 4): a shared sign-in it
  // joined later, another URL, or scopes the sign-in did not ask for. The missing scopes, if any,
  // are in stepUpScope.
  setChange?: boolean;
  // The other servers one sign-in covers with this one: signing in or disconnecting here does it for them too.
  sharedWith?: string[];
  // The shared sign-in this server belongs to, equal for its members (also before anyone has
  // signed in); absent for a server that signs in on its own. An opaque digest, never shown.
  grantGroup?: string;
  // The tenant's name for that group, sent only when every enabled member agrees on it. Display only.
  groupLabel?: string;
  // The last 403 the upstream gave a call of this server, until a later call went through: a server
  // can read "connected" and still be refused.
  lastRefusal?: Refusal;
  // A sign-in begun and not finished (its 10 minutes): the DCR retry is offered when it is "cimd".
  pendingRegistration?: OAuthRegistration;
  // A callback took the pending record and is still exchanging the code and storing the grant: the
  // attempt is no longer pending, and has not failed either.
  exchanging?: boolean;
}

type SignInStatus = Pick<OAuthStatus, "state" | "pendingRegistration" | "connectedAt" | "grantGeneration">;

// The old grant stays connected while a re-sign-in runs. Once the Agent stops holding the attempt,
// compare the generation with the starting grant, falling back to timestamps for older Agents.
export function signInFinished(st: SignInStatus | null | undefined, was?: SignInStatus | null): boolean {
  if (st?.state !== "connected" || st.pendingRegistration) return false;
  if (was?.state !== "connected") return true;
  return st.grantGeneration && was.grantGeneration
    ? st.grantGeneration !== was.grantGeneration
    : (st.connectedAt ?? 0) !== (was.connectedAt ?? 0);
}

// signInStillOpen: the Agent still holds a sign-in of this server, waiting for its callback or
// exchanging its code. A failure notice is confirmed only when it does not, since a notice is a hint
// that anyone can forge or that an earlier abandoned attempt can send late. Older Agents never say
// "exchanging", and the exchange window then still reads as a failure.
// A failure notice read while the Agent is exchanging the code is read again this often, this many
// times: the Agent's exchange is bounded by its token requests (15 s each, at most two) and the
// Control Plane's pin check.
export const EXCHANGE_RECHECK_MS = 2000;
export const EXCHANGE_RECHECKS = 30;

export const signInStillOpen = (st: Pick<OAuthStatus, "pendingRegistration" | "exchanging">): boolean =>
  !!st.pendingRegistration || st.exchanging === true;

export const asRegistration = (v: unknown): OAuthRegistration | undefined =>
  OAUTH_REGISTRATIONS.find((r) => r === v);

// normalizeStatus reads an Agent answer defensively: an unknown state reads as "not signed in".
export function normalizeStatus(body: unknown, serverId: string): OAuthStatus {
  const raw = (body ?? undefined) as Record<string, unknown> | undefined;
  const state = OAUTH_STATES.find((s) => s === raw?.state) ?? "not_signed_in";
  return {
    serverId,
    state,
    issuer: typeof raw?.issuer === "string" ? raw.issuer : undefined,
    registration: asRegistration(raw?.registration),
    scopes: Array.isArray(raw?.scopes) ? (raw.scopes as unknown[]).filter((x): x is string => typeof x === "string") : undefined,
    expiresAt: typeof raw?.expiresAt === "number" ? raw.expiresAt : undefined,
    connectedAt: typeof raw?.connectedAt === "number" ? raw.connectedAt : undefined,
    grantGeneration: typeof raw?.grantGeneration === "string" && raw.grantGeneration !== "" ? raw.grantGeneration : undefined,
    stepUpScope: typeof raw?.stepUpScope === "string" ? raw.stepUpScope : undefined,
    setChange: raw?.setChange === true,
    sharedWith: Array.isArray(raw?.sharedWith)
      ? (raw.sharedWith as unknown[]).filter((x): x is string => typeof x === "string")
      : undefined,
    grantGroup: typeof raw?.grantGroup === "string" && raw.grantGroup !== "" ? raw.grantGroup : undefined,
    groupLabel: typeof raw?.groupLabel === "string" && raw.groupLabel.trim() !== "" ? raw.groupLabel.trim() : undefined,
    lastRefusal: asRefusal(raw?.lastRefusal),
    pendingRegistration: asRegistration(raw?.pendingRegistration),
    exchanging: raw?.exchanging === true,
  };
}

// The Agent's validScope (workspace/agent/internal/mcpreg/oauth_flow.go): at most this many
// characters, every scope token printable ASCII without a double quote or a backslash.
export const MAX_SCOPE_LEN = 1024;
const SCOPE_TOKEN_RE = /^[\x21\x23-\x5b\x5d-\x7e]+$/;

export type StepUp = { ok: true; scope: string } | { ok: false; reason: "too_long" | "invalid" };

// stepUpRequest is the scope a step-up sign-in asks for: the one the server challenged for (the
// relay recorded it) together with what is already granted. The new grant replaces the old one,
// so asking for the challenged scope alone would drop the permissions the server already has.
// The union is checked as the Agent will check it, and refused rather than trimmed: dropping a
// scope would change either the permissions the member has or the one the server asked for.
export function stepUpRequest(st: Pick<OAuthStatus, "scopes" | "stepUpScope"> | null | undefined): StepUp {
  const out: string[] = [];
  for (const sc of [...(st?.scopes ?? []), ...(st?.stepUpScope ?? "").split(/\s+/)]) {
    if (!sc || out.includes(sc)) continue;
    if (!SCOPE_TOKEN_RE.test(sc)) return { ok: false, reason: "invalid" };
    out.push(sc);
  }
  const scope = out.join(" ");
  return scope.length > MAX_SCOPE_LEN ? { ok: false, reason: "too_long" } : { ok: true, scope };
}

// safeAuthorizeUrl: the browser is sent only to an http(s) URL. The value comes from the
// Agent's discovery of a server the member registered; a javascript: or data: URL must never
// be navigated to whatever produced it.
export function safeAuthorizeUrl(raw: unknown): string | null {
  if (typeof raw !== "string") return null;
  try {
    const u = new URL(raw);
    return u.protocol === "https:" || u.protocol === "http:" ? u.toString() : null;
  } catch {
    return null;
  }
}

// --- the return from the authorization server ---------------------------------------------

// The reasons the callback's redirect may carry (control-plane/internal/mcpsignin
// reasons). Each has a text under mcp.oauth_return_reason_<reason> (except "failed", which
// shows mcp.oauth_return_failed_generic); anything else reads as "failed".
export const RETURN_REASONS = [
  "state_unknown",
  "state_expired",
  "state_mismatch",
  "session",
  "authorization_denied",
  "iss_mismatch",
  "iss_missing",
  "no_code",
  "token_exchange_failed",
  "workspace_unreachable",
  "internal",
  "grant_group_changed",
  "failed",
] as const;
export type ReturnReason = (typeof RETURN_REASONS)[number];

export interface OAuthReturn {
  ok: boolean;
  server: string; // an id as the Agent mints them; "" when absent or not id-shaped
  reason?: ReturnReason;
  registration?: OAuthRegistration;
}

const SERVER_ID_RE = /^[A-Za-z0-9_-]{1,64}$/;

// parseOAuthReturn reads the callback's redirect query, or null when the URL is not one.
export function parseOAuthReturn(search: string): OAuthReturn | null {
  const q = new URLSearchParams(search);
  const outcome = q.get("mcp_oauth");
  if (outcome !== "ok" && outcome !== "failed") return null;
  const server = q.get("server") ?? "";
  const reason = RETURN_REASONS.find((r) => r === q.get("reason")) ?? "failed";
  return {
    ok: outcome === "ok",
    server: SERVER_ID_RE.test(server) ? server : "",
    reason: outcome === "ok" ? undefined : reason,
    registration: asRegistration(q.get("registration")),
  };
}

// stripOAuthReturn removes the four parameters (and only those) so a reload does not replay the
// notice.
export function stripOAuthReturn(search: string): string {
  const q = new URLSearchParams(search);
  for (const k of ["mcp_oauth", "server", "reason", "registration"]) q.delete(k);
  const s = q.toString();
  return s ? "?" + s : "";
}

// The server a failed sign-in concerned, for the McpTab to offer the DCR retry on: kept for the
// session only.
let lastReturn: OAuthReturn | null = null;
export const rememberReturn = (r: OAuthReturn | null) => {
  lastReturn = r;
};
export const takeReturn = (): OAuthReturn | null => {
  const r = lastReturn;
  lastReturn = null;
  return r;
};

// stepUpHidden: the server's latest refusal was for a permission its tenant does not distribute. A
// step-up recorded for an earlier tool is not offered next to that, where the approval would read as
// the answer to it; the set-change repair (setChange) is a separate condition and stays.
export const stepUpHidden = (st: OAuthStatus | null | undefined) => st?.lastRefusal?.kind === "scope_not_distributed";
