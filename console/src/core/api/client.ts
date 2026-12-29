// core/api/client — the console's API core (absorbed from src/api.ts at the
// docs/log/22 P8 swap; the parallel-entry shim is gone). Transport primitives +
// domain wrappers; features re-export their slice via features/*/api.ts.
// Shared API layer, originally ported from the Phase 1 Console — the behavioral
// contract is unchanged; only the packaging moved to modules.

import { isScopedFold, setFoldScope } from "../../lib/foldStore.ts";
import { isKeptOnLogout } from "../../lib/keptStorageKeys.ts";
import { signalAuthExpired } from "../auth/authExpired.ts";
import { signalProviderRequired } from "../auth/providerRequired.ts";
import { signalWriteRefused, WRITE_REFUSED_CODE, writeRefusedAs } from "../auth/writeRefused.ts";
import { t, tMaybe } from "../../lib/i18n/index.ts";
import { parseSearchQuery } from "../../lib/searchQuery.ts";
import type { FleetGraphPage } from "../../types/fleetgraph.ts";

// Resolve URLs relative to where the Console is mounted, so it works both at the
// host root (http://localhost:8099/) and behind a path-stripping proxy (Tailscale
// Funnel + Caddy at /agent-fleet/). Uses the trailing-slash baseURI.
export const rel = (p: string): string => new URL(p, document.baseURI).toString();

// --- tenant selection (P3-2) ---
// The active tenant is sent on every request as X-AF-Tenant so the Control Plane
// resolves the right per-membership workspace. We inject the header globally by
// wrapping window.fetch so every request — including ones we don't author here —
// carries it. The terminal WebSocket can't send headers, so attach() appends
// &tenant=<slug> to its URL instead (see term.js).
// Pop-out tabs pin their tenant per-tab (sessionStorage) so the descriptor's
// membership sticks even if another tab later switches the shared selection —
// and, symmetrically, a pinned tab never writes the shared key, so it can't
// hijack the other tabs' tenant either. Unpinned tabs keep the shared
// localStorage behavior unchanged.
const TAB_TENANT_KEY = "af-tenant-tab";
export const CHAT_UNCONFIRMED_KEY = "af.mirror-unconfirmed";
const initialTabTenant = ((): string => {
  try {
    return sessionStorage.getItem(TAB_TENANT_KEY) || "";
  } catch {
    return "";
  }
})();
let tenantPinned = !!initialTabTenant;
let selectedTenant = initialTabTenant || localStorage.getItem("af-tenant") || "";
setFoldScope({ tenant: selectedTenant });

export const getTenant = (): string => selectedTenant;
export function setTenant(slug: string | null | undefined): void {
  selectedTenant = slug || "";
  setFoldScope({ tenant: selectedTenant });
  if (tenantPinned) {
    try {
      sessionStorage.setItem(TAB_TENANT_KEY, selectedTenant);
    } catch {}
  } else {
    localStorage.setItem("af-tenant", selectedTenant);
  }
}
/** Pin this tab's tenant (pop-out boot). Runs before any fetch / tenant.init(). */
export function pinTenantForTab(slug: string): void {
  tenantPinned = true;
  setTenant(slug);
}

// --- signed-in user (layout scoping) ---
// The pane layout is persisted per (user, tenant) so a different account logging
// in from the same browser never restores the prior user's session panes (the
// stale right-pane-session bug). Held in memory only — re-resolved from
// GET /api/whoami on every boot (tenant.init) and never written to localStorage,
// so the identity itself cannot leak across accounts. Empty in dev/no-auth.
let currentUser = "";
export const getUser = (): string => currentUser;
export function setUser(id: string | null | undefined): void {
  currentUser = id || "";
  setFoldScope({ user: currentUser });
}

// clearLocalState wipes every Console-owned localStorage entry — all keys carry an
// `af` prefix (tenant selection, per-(user,tenant) layouts, composer drafts, display
// settings, caches, …). Called on logout so the next account on this browser starts clean
// and nothing of the prior user survives. The first exception is the (user,tenant)-scoped fold
// flags (FOLD_PREFIXES + NUL): the same account gets its folds back, any other account reads
// a different scope. The second is keptStorageKeys.ts (deployment facts, e.g. which releases
// were announced): they stay too, or the next sign-in would announce them again. In-memory
// tenant/user are reset too, though logout navigates away immediately after.
export function clearLocalState(): void {
  try {
    const keys: string[] = [];
    for (let i = 0; i < localStorage.length; i++) {
      const k = localStorage.key(i);
      if (k && k.startsWith("af") && !isScopedFold(k) && !isKeptOnLogout(k)) keys.push(k);
    }
    for (const k of keys) localStorage.removeItem(k);
  } catch {
    /* private-mode / quota — best effort */
  }
  try {
    sessionStorage.removeItem(TAB_TENANT_KEY);
    sessionStorage.removeItem(CHAT_UNCONFIRMED_KEY);
  } catch {}
  tenantPinned = false;
  selectedTenant = "";
  currentUser = "";
  setFoldScope({ user: "", tenant: "" });
}

// Every write names the user this page is open as, next to the tenant, and the Control Plane refuses
// it when the login cookie is another user's by now (control-plane/internal/writegate). Nothing is
// sent while no user is known (before whoami answers, or without a login): such a write is accepted
// as it always was. A caller that holds a write back pins the user it was made as by setting the
// header itself, as with the tenant.
const USER_HEADER = "X-AF-User";
/** Percent-encoded: Headers throws on a character past U+00FF, which would fail the write here. */
export const userHeader = (user: string): Record<string, string> => (user ? { [USER_HEADER]: encodeURIComponent(user) } : {});

function isWrite(input: RequestInfo | URL, init: RequestInit): boolean {
  const method = init.method ?? (typeof input === "object" && "method" in input ? input.method : "GET");
  return !/^(GET|HEAD|OPTIONS)$/i.test(method);
}

/** The address of a signed-in person goes to the Control Plane only. */
function isOwnOrigin(input: RequestInfo | URL): boolean {
  const url = typeof input === "object" && "url" in input ? input.url : String(input);
  return new URL(url, document.baseURI).origin === new URL(document.baseURI).origin;
}

const REFUSAL_BODY_WAIT_MS = 2000;

/** Tells whether the answer to a write naming a user is the refusal. Waited for before the caller
 *  gets the answer, so that errText can name the user when the caller shows it; not for long, since
 *  a body that never ends would hold back a caller that only looks at the status. */
async function noteWriteRefused(res: Response, named: string): Promise<void> {
  let timer: ReturnType<typeof setTimeout> | undefined;
  const code = await Promise.race([
    res
      .clone()
      .json()
      .then((b) => b?.error?.code)
      .catch(() => undefined),
    new Promise<undefined>((done) => (timer = setTimeout(() => done(undefined), REFUSAL_BODY_WAIT_MS))),
  ]);
  clearTimeout(timer);
  if (code === WRITE_REFUSED_CODE) signalWriteRefused(decodeURIComponent(named));
}

const _fetch = window.fetch.bind(window);
// When AUTH=oauth the Control Plane gates every request on a verified Google
// session and answers an expired/absent one with 401 on XHR. Rather than silently
// bouncing the whole page to /login (which also tears down live terminals), latch
// the expiry so the app surfaces a re-login dialog (AuthExpiredModal) that reassures
// the user their running sessions keep working and offers an explicit re-login. The
// latch is idempotent, so firing it on every subsequent 401 is harmless.
window.fetch = (input: RequestInfo | URL, init: RequestInit = {}): Promise<Response> => {
  if (selectedTenant) {
    const h = new Headers(init.headers || {});
    if (!h.has("X-AF-Tenant")) h.set("X-AF-Tenant", selectedTenant);
    init = { ...init, headers: h };
  }
  const write = isWrite(input, init);
  if (write && currentUser && isOwnOrigin(input)) {
    const h = new Headers(init.headers || {});
    if (!h.has(USER_HEADER)) h.set(USER_HEADER, encodeURIComponent(currentUser));
    init = { ...init, headers: h };
  }
  const named = write ? new Headers(init.headers || {}).get(USER_HEADER) : null;
  return _fetch(input, init).then(async (res) => {
    if (res.status === 401) signalAuthExpired();
    if (res.status === 403 && named) await noteWriteRefused(res, named);
    return res;
  });
};

// A server error payload: a stable machine `code` plus a developer-facing message.
// `status` is NOT from the server — api() stamps the HTTP status onto an error body it
// parsed, so callers can tell "the backend is unwell" from "this request is wrong"
// without each of them re-reading the response themselves (see isTransientErr).
export interface ApiError {
  code?: string;
  message?: string;
  status?: number;
  /** memo_release_stale: the ids of the messages whose content changed since the card showed them. */
  stale?: string[];
}

// The common file-management result: an HTTP status plus whatever JSON the
// endpoint returned (conflicts, error, etc.). Callers branch on `status`.
export type FsResult = { status: number } & Record<string, unknown>;

// Server error messages are language-neutral developer fallbacks. The user-facing text
// is localized via the i18n catalog under the "err.<code>" key (docs/log/28 / ADR 0016);
// an unmapped code falls back to the server's message. The Go counterparts are
// control-plane/errcodes.go / workspace/agent/errcodes.go (docs/log/23 P0-3) — when a code is
// added, removed or changed, change both sides together and add the matching "err.<code>"
// key to the i18n catalog.
// isTransientErr reports whether an api() result is a backend/transport failure the UI
// should RETRY rather than treat as real (empty/not-found) data. Two shapes say so:
//
//   • `http_<5xx>` — the code api() synthesizes for a non-JSON/empty response, which is
//     exactly what the CP writes ("workspace agent unreachable", plain-text 502) while
//     the workspace agent is still booting after a WS start;
//   • any error body whose HTTP status was 5xx. A JSON body does NOT make a 500 an
//     application error: the CP answers a DB failure with `{"error":{"code":"internal"}}`
//     and status 500 (writeAPIErr / internalErr). Judging by the code alone read that as
//     terminal and the caller stopped retrying — which is how a Console that booted
//     during the RDS password rotation kept superAdmin=false for the life of the tab and
//     silently lost its admin menu until the person happened to reload.
//
// App-level errors (chat_conversation_not_found, not_provisioned, …) come with a 4xx and
// stay terminal. A thrown fetch (network drop) is transient too, but that surfaces as a
// rejected promise and is handled at the call site's .catch.
export const isTransientErr = (d: unknown): boolean => {
  const err = (d as { error?: { code?: string; status?: number } } | null | undefined)?.error;
  if (!err || typeof err !== "object") return false;
  if (typeof err.status === "number" && err.status >= 500) return true;
  return typeof err.code === "string" && /^http_5\d\d$/.test(err.code);
};

// The Agent's prompt_left_in_box message says why a Copilot prompt stayed when its model load
// failed after a startup hold ("Copilot also cannot load its models", errSubmitLeftModelFailed in
// workspace/agent/internal/sessionx/session_submit_gate.go; a Go test pins the phrase). The code
// stays the same one so every sender still treats the text as possibly typed; the reason rides in
// the message, and errText then uses a line of its own. It replaces the plain line, which says to
// clear the input box before anything could say to copy it. A miss falls back to that line, losing
// the reason and the copy-and-restart advice.
const MODEL_LOAD_FAILED_RE = /cannot load its models/;

// errText turns a `res.error` ({code, message}) into a user-facing string.
export const errText = (error: ApiError | string | null | undefined): string => {
  if (error && typeof error === "object") {
    if (error.code === WRITE_REFUSED_CODE) return t("err.signed_in_as_other", { user: writeRefusedAs() || currentUser });
    const localized = error.code ? tMaybe("err." + error.code) : undefined;
    if (localized && error.code === "prompt_left_in_box" && MODEL_LOAD_FAILED_RE.test(error.message ?? "")) {
      return t("err.prompt_left_in_box_model_failed");
    }
    // String() on an object without a message yields "[object Object]" — use the generic text.
    return localized ?? error.message ?? t("err.unknown");
  }
  return String(error ?? "");
};

// Codes whose server message is a "ja / en" pair that only repeats the catalogue line.
const BILINGUAL_MESSAGE_CODES = new Set([
  "agent_unsupported_version",
  "codex_releasing",
  "codex_stop_first",
  "driver_switching",
  "driver_unavailable",
  "driver_unsupported",
  "busy_switch",
  "stop_in_progress",
  "plan_key_sent",
  "plan_answered",
  "plan_busy",
  "session_starting",
  "copilot_sign_in",
  "prompt_left_in_box",
  "send_stopped",
  "stopped_prompt_in_box",
  "terminal_busy",
  // The Agent's refusal of input to a session it retired: its message only repeats the line.
  "session_retired",
  // Its message is a developer's line; the catalogue one says it with the user's name.
  WRITE_REFUSED_CODE,
  // The invite refusals whose English message only repeats the catalogue line.
  "identity_in_other_tenant",
  "identity_bound_to_other_tenant",
]);

// copilot's refusal of a model outside the account's plan (a Free plan allows Auto alone), as it
// reaches the Console inside a runtime_failed launch failure's message (the only code the Agent
// gives a managed child that died at start; the hint is never added under any other code, since
// errDetail serves every feature and agent). The wording is copilot's, so it
// is matched here on the message, not on a code the Agent does not have; a miss only drops the
// hint. The catalogue line points at the troubleshooting section for this error.
const MODEL_NOT_AVAILABLE_RE = /Model "[^"]+" is not available/;

// errDetail appends the server's raw message to errText's wording. A generic code such as
// `*_failed` can only say WHAT failed; WHY it failed lives only in the message, and a failure
// that reproduces on the user's machine alone (agent-memory import, say) loses its only clue
// if this is dropped. Not appended when it repeats the same text.
export const errDetail = (error: ApiError | string | null | undefined): string => {
  const head = errText(error);
  // The cli_install_* wording already says what and why; the server's English sentence would
  // only repeat it in the wrong language.
  if (error && typeof error === "object" && error.code?.startsWith("cli_install_")) return head;
  // These refusals' messages are ja / en pairs for the logs; the catalogue line already says it in
  // the member's language.
  if (error && typeof error === "object" && error.code && BILINGUAL_MESSAGE_CODES.has(error.code)) return head;
  const detail = error && typeof error === "object" ? (error.message ?? "").trim() : "";
  const out = detail && detail !== head ? head + ": " + detail : head;
  const generic = error && typeof error === "object" && error.code === "runtime_failed";
  return generic && MODEL_NOT_AVAILABLE_RE.test(detail) ? out + " " + t("err.model_not_available_hint") : out;
};

// api() resolves the path against baseURI and parses JSON. Mirrors the legacy
// helper: callers handle `res.error` shapes themselves. Returns `any` on purpose —
// the response shape is per-endpoint and validated at the call site.
//
// The body is read as text first so an EMPTY or NON-JSON response never blows up
// as a raw `JSON.parse: unexpected end of data` SyntaxError. That happens for real:
// a slow request (a big `git clone`) can outlive an upstream proxy's timeout, which
// then answers the browser with an empty-body 502/504; and the CP itself writes a
// plain-text body on some gateway errors. We fold both into the shape callers already
// branch on — a 2xx with no body is an empty success ({}), any other empty/non-JSON
// body becomes {error:{code,message}} so the UI shows a real message.
// Conditional-GET layer: the CP tags JSON GET responses with a weak ETag and
// answers a matching If-None-Match with an empty 304, so an unchanged poll costs
// headers instead of a body (mobile). We remember the last {etag, parsed body}
// per URL and replay the parsed body on 304. Callers therefore MUST treat api()
// results as immutable — a 304 hands back the very same object as last time
// (which also lets JSON-compare stores skip work by reference).
const etagCache = new Map<string, { etag: string; json: unknown }>();
const ETAG_CACHE_MAX = 200; // mirror delta URLs (?since=N) churn; keep the map bounded

// eslint-disable-next-line @typescript-eslint/no-explicit-any
export const api = (path: string, opts?: RequestInit): Promise<any> => {
  const url = rel(path);
  const method = (opts?.method ?? "GET").toUpperCase();
  const cached = method === "GET" ? etagCache.get(url) : undefined;
  if (cached) {
    const headers = new Headers(opts?.headers);
    headers.set("If-None-Match", cached.etag);
    opts = { ...opts, headers };
  }
  return fetch(url, opts).then(async (r) => {
    if (r.status === 304 && cached) {
      etagCache.delete(url); // re-insert to refresh LRU position
      etagCache.set(url, cached);
      return cached.json;
    }
    return apiResult(r.status, r.statusText, await r.text(), (parsed) => {
      if (method !== "GET") return;
      const etag = r.headers.get("ETag");
      if (etag) {
        etagCache.delete(url);
        etagCache.set(url, { etag, json: parsed });
        if (etagCache.size > ETAG_CACHE_MAX) {
          for (const oldest of etagCache.keys()) {
            etagCache.delete(oldest);
            break;
          }
        }
      }
    });
  });
};

// apiResult turns a finished answer — HTTP status and raw body — into what api() resolves
// with. onParsedOK sees a parsed 2xx body, the only kind that may be cached.
// eslint-disable-next-line @typescript-eslint/no-explicit-any
function apiResult(status: number, statusText: string, text: string, onParsedOK?: (parsed: unknown) => void): any {
  const ok = status >= 200 && status < 300;
  if (text) {
    try {
      const parsed = JSON.parse(text);
      // The active tenant accepts a different sign-in method than this session
      // was minted with (docs/log/61 §61.9.4). Latch it so a dialog can offer the
      // re-sign-in link — otherwise every request for that tenant just fails and
      // the person is left with no way to reach it. Mirrors the 401 latch above.
      if (parsed?.error?.code === "provider_required" && selectedTenant) {
        signalProviderRequired({ tenant: selectedTenant, provider: "" });
      }
      // Keep the HTTP status with the payload: the code alone cannot say whether a
      // failure is the backend's (retry) or the request's (stop) — see isTransientErr.
      // Only error bodies are stamped, and those are never ETag-cached (2xx only).
      if (!ok && parsed?.error && typeof parsed.error === "object") parsed.error.status = status;
      if (ok) onParsedOK?.(parsed);
      return parsed;
    } catch {
      // Non-JSON body (plain-text proxy error, HTML error page): fall through
      // and synthesize a result from the HTTP status.
    }
  }
  if (ok) return {};
  return { error: { code: "http_" + status, message: text.trim() || status + " " + statusText } };
}

// HeldAnswer is the final status and raw body of a held route (see fetchHeld).
export interface HeldAnswer {
  status: number;
  statusText: string;
  text: string;
}

// fetchHeld calls a route the Agent holds open while a model answers (compaction, plan
// refresh, ask, the edit suggestion — httpx.HeldOpen). Such an answer can take minutes, and
// the ingress drops a connection that moves no byte for 60 s, so the request asks for an
// event stream: the Agent then sends a keepalive comment every 20 s and one final
// `data: {"status":…,"body":…}` frame carrying what it would have answered as plain JSON.
// A plain JSON answer (errors the CP writes itself, an Agent from before the change) is
// read as it is. A stream that ends without its final frame reads as a 502.
export async function fetchHeld(path: string, init: RequestInit): Promise<HeldAnswer> {
  const headers = new Headers(init.headers);
  headers.set("Accept", "text/event-stream");
  const r = await fetch(rel(path), { ...init, headers });
  if (!(r.headers.get("Content-Type") ?? "").startsWith("text/event-stream") || !r.body) {
    return { status: r.status, statusText: r.statusText, text: await r.text() };
  }
  const reader = r.body.getReader();
  const dec = new TextDecoder();
  let buf = "";
  for (;;) {
    const { value, done } = await reader.read();
    buf += done ? dec.decode() : dec.decode(value, { stream: true });
    let idx: number;
    while ((idx = buf.indexOf("\n\n")) >= 0) {
      const frame = buf.slice(0, idx);
      buf = buf.slice(idx + 2);
      if (!frame.startsWith("data:")) continue; // a ": keepalive" comment
      try {
        const final = JSON.parse(frame.slice(5)) as { status?: unknown; body?: unknown };
        if (typeof final.status !== "number") continue;
        void reader.cancel();
        const text = final.body === undefined ? "" : JSON.stringify(final.body);
        return { status: final.status, statusText: "", text };
      } catch {
        continue;
      }
    }
    if (done) return { status: 502, statusText: "held answer ended without its final frame", text: "" };
  }
}

// apiHeld is apiJSON for a held route: same body, same resolved shapes.
// eslint-disable-next-line @typescript-eslint/no-explicit-any
export const apiHeld = (path: string, method: string, body?: unknown): Promise<any> =>
  fetchHeld(path, {
    method,
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
  }).then((a) => apiResult(a.status, a.statusText, a.text));

// apiJSON is a convenience for the common "POST/PUT JSON body" shape.
// eslint-disable-next-line @typescript-eslint/no-explicit-any
export const apiJSON = (path: string, method: string, body?: unknown, headers?: Record<string, string>, init?: Pick<RequestInit, "signal">): Promise<any> =>
  api(path, {
    ...init,
    method,
    headers: { "Content-Type": "application/json", ...headers },
    body: JSON.stringify(body),
  });

// apiJSONStatus is apiJSON for a write whose caller must know who answered it and how, whatever the
// body says: api() marks a failure's status only inside an `error` object. A body that breaks off
// resolves with the status and a null res. A redirect rejects: fetch would otherwise send a 307's
// POST again elsewhere and pass that server's status off as this one's.
export const apiJSONStatus = async (path: string, method: string, body?: unknown): Promise<{ status: number; res: unknown }> => {
  const r = await raw(path, {
    method,
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
    redirect: "error",
  });
  const text = await r.text().catch(() => null);
  return { status: r.status, res: text === null ? null : apiResult(r.status, r.statusText, text) };
};

// raw() returns the Response (not parsed) for callers that need r.ok / status.
export const raw = (path: string, opts?: RequestInit): Promise<Response> => fetch(rel(path), opts);
export const rawJSON = (path: string, method: string, body?: unknown): Promise<Response> =>
  raw(path, {
    method,
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
  });

// Build the preview URL for a port the user started a service on inside the
// container (Spring Boot, dev server, ...). Opened as a top-level navigation, so
// the tenant rides as a query param — a new tab can't carry the X-AF-Tenant
// header that fetch() injects. The CP resolves tenant from this fallback.
export function previewURL(port: string | number, path = "/"): string {
  const base = new URL(rel(`preview/${encodeURIComponent(port)}/`));
  let u = base;
  if (path.startsWith("/") && !path.startsWith("//") && !path.startsWith("/\\")) {
    const target = new URL(path, "http://127.0.0.1/");
    // Prefixing the normalized pathname with "." keeps it under /preview/{port}/
    // even when the target path itself resembles a scheme or contains dot segments.
    u = new URL("." + target.pathname, base);
    u.search = target.search;
    u.hash = target.hash;
  }
  if (selectedTenant) u.searchParams.set("tenant", selectedTenant);
  return u.toString();
}

// The owner-only entry that opens an UNLISTED port on its preview subdomain
// (control-plane/preview_grant.go). A top-level navigation on the Console origin, so like
// previewURL the tenant rides as a query param. It acts on the caller's own workspace and is
// never a link to share.
export function previewOwnOpenURL(port: string | number, path = "/"): string {
  const u = new URL(rel("preview-open-own"));
  u.searchParams.set("port", String(port));
  if (path.startsWith("/") && !path.startsWith("//") && !path.startsWith("/\\") && path !== "/") {
    u.searchParams.set("next", path);
  }
  if (selectedTenant) u.searchParams.set("tenant", selectedTenant);
  return u.toString();
}

// Build a download URL for a home-relative file. Opened as a top-level
// navigation (anchor), so — like preview/terminal — the tenant rides as a query
// param (a download click can't carry the X-AF-Tenant header fetch() injects).
//
// `thumb` asks the Agent for a preview downscaled to that longest edge instead of the
// original bytes. It is advisory in both directions: an image the Agent cannot scale — and
// an Agent too old to know the parameter — answers with the original, so a caller never
// has to check first. Only ever pass it for an <img> that displays small: a viewer, a
// lightbox and the download button all want the real file.
export function downloadURL(path: string, thumb?: number, version?: number): string {
  const u = new URL(rel("api/fs/download"));
  u.searchParams.set("path", path);
  if (thumb) u.searchParams.set("thumb", String(thumb));
  // `v` is the file's unix mtime, from the listing that produced this card. With it the URL
  // names a REVISION, so the Agent may answer `immutable` and a browser that has the picture
  // never asks again — which is what makes returning to a tab instant instead of one
  // conditional request per card. Without it the answer stays short-lived and revalidated.
  if (version) u.searchParams.set("v", String(version));
  if (selectedTenant) u.searchParams.set("tenant", selectedTenant);
  return u.toString();
}

/**
 * The URL of a folder's zip (GET api/fs/download-zip, ADR 0111): a top-level navigation like
 * downloadURL, so the tenant rides in the query. Each request builds its own archive on the
 * Agent, which is why the caller asks `fsZipCheck` first — a refusal (too large, busy, a name
 * that cannot be zipped) is then a message in the Console instead of a failed download.
 */
export function downloadZipURL(path: string): string {
  const u = new URL(rel("api/fs/download-zip"));
  u.searchParams.set("path", path);
  if (selectedTenant) u.searchParams.set("tenant", selectedTenant);
  return u.toString();
}

/** What a folder's zip would hold, answered by the same walk that builds it (`check=1`). */
export type FsZipCheck = {
  /** The file name the browser will save it under. */
  name: string;
  files: number;
  dirs: number;
  /** Listing-time total; the archive is limited by the bytes actually read. */
  bytes: number;
  /** Folder names left out below the start: `.git`, `node_modules`, denylisted ones. */
  excluded: string[];
  /** Symbolic links and special files, which are never packed. */
  skipped: number;
};

// fetch-based on purpose: unlike the download anchor it surfaces 401 (session expiry), 413,
// 503 and a stopped workspace as {error} for the caller to show.
export const fsZipCheck = (path: string): Promise<(FsZipCheck & { error?: undefined }) | { error: ApiError }> =>
  api(`api/fs/download-zip?path=${encodeURIComponent(path)}&check=1`);

/**
 * The URL for a surface that SHOWS a picture at up to `edge` on its longest side — a lightbox,
 * not a card. It differs from `downloadURL(path, edge)` in one case, and that case is the
 * common one: when there is nothing to downscale, `thumb` hands back the original file, while
 * `preview` re-encodes the same pixels. Measured on this deployment's generated images
 * (832x1216 PNG, ~1.1 MB): about 120 KB for a picture nobody can tell apart on screen.
 *
 * Advisory exactly like `thumb` — an older Agent ignores it and serves the original, which is
 * the behaviour this replaces. Never use it where the real bytes are the point (the download
 * button, the file viewer's own copy).
 */
export function displayURL(path: string, edge: number, version?: number): string {
  const u = new URL(rel("api/fs/download"));
  u.searchParams.set("path", path);
  u.searchParams.set("preview", String(edge));
  if (version) u.searchParams.set("v", String(version));
  if (selectedTenant) u.searchParams.set("tenant", selectedTenant);
  return u.toString();
}

// statusJSON — the shared "{status, …json}" fold for multipart uploads and the
// fs write ops: parse the body as JSON and merge it onto the HTTP status; a
// non-JSON/empty body yields {status} alone. Callers branch on `status` (409
// conflicts etc.) — one implementation instead of a copy per endpoint.
const statusJSON = <T extends { status: number } = FsResult>(
  path: string,
  opts: RequestInit,
): Promise<T> =>
  fetch(rel(path), opts).then((r) =>
    r
      .json()
      .then((j) => ({ status: r.status, ...j }) as T)
      .catch(() => ({ status: r.status }) as T),
  );

// Upload files into a home-relative directory (multipart, field "file"). The
// global fetch wrapper adds X-AF-Tenant. Don't set Content-Type — the browser
// sets the multipart boundary. With overwrite=false a name collision returns
// HTTP 409 + {conflicts:[…]}; the caller then confirms and resends overwrite.
export function uploadFiles(
  dir: string,
  files: Iterable<File>,
  { overwrite = false }: { overwrite?: boolean } = {},
): Promise<FsResult> {
  const fd = new FormData();
  for (const f of files) fd.append("file", f, f.name);
  const qs = new URLSearchParams({ path: dir });
  if (overwrite) qs.set("overwrite", "1");
  return statusJSON(`api/fs/upload?${qs.toString()}`, { method: "POST", body: fd });
}

// --- semantic session turn ops (docs/log/27 P1.5) ---
// The chat mirror's send / steer / interrupt go through POST /turn, which the
// Agent adapts to the session's driver: tui = the same tmux typing as before,
// managed = the turn/start, turn/steer, turn/interrupt RPCs (P2/P3). Returns ok.
// Falls back to the legacy /input body when the Agent predates /turn — the lag in
// rebuilding the fleet really does leave a new Console talking to an old Agent.
export type TurnOp = "start" | "steer" | "interrupt" | "remove" | "dismiss_discard" | "steer_queued_report" | "requeue_declined_report";

// --- two-stage stop (ADR 0105; wire frozen in workspace/agent/testdata/stop-queue-wire.json) ---

/** Where a queued or discarded input came from, in the injection-badge vocabulary
 *  (member / peer / spawn / operator / schedule / schedule-manual / queue / discord / slack /
 *  auto-resume). `from` names the sending session of a peer and the parent of a spawn. */
export interface TurnOrigin {
  kind: string;
  from?: string;
}

/** One entry of a Managed session's queue (ADR 0105 decision 5). */
export type QueueState = "queued" | "committed" | "sent" | "steering" | "unconfirmed" | "declined" | "cancel_pending";
export interface QueueItem {
  id: string;
  text: string;
  attachments?: string[];
  origin?: TurnOrigin;
  state?: QueueState;
  steerTurnId?: string;
  reason?: string;
}

/** A peer message waiting for the member to answer the session's question, plan or
 *  permission prompt (#1031). The Agent delivers it after the answer, once that turn ends. */
export interface PendingPeer {
  id: string;
  from: string;
  intent?: string;
  blockedOn?: string;
  queuedAt: string;
  excerpt: string;
}

/** sessionDropPendingPeer drops one waiting peer message so it is never delivered. code
 *  "not_pending" means it was already delivered or dropped. */
export async function sessionDropPendingPeer(
  session: string,
  id: string,
): Promise<{ ok: boolean; code?: string; message?: string }> {
  const r = await apiJSON(
    `api/sessions/${encodeURIComponent(session)}/pending-peer/${encodeURIComponent(id)}`,
    "DELETE",
  ).catch(() => ({ error: { message: t("err.network") } }));
  const err = r?.error as ApiError | undefined;
  if (!err) return { ok: true };
  const code = typeof err.code === "string" ? err.code : "";
  return { ok: false, message: errText(err) || t("err.send_failed"), ...(code ? { code } : {}) };
}

/** A background shell a claude session left running after its turn (#3279): a
 *  run_in_background Bash or a Monitor loop. `start` pins the process (clock ticks since
 *  boot) so a stop can never reach a later process that reused the pid. */
export interface BackgroundShell {
  pid: number;
  start: number;
  command: string;
  startedAt?: string;
  running: boolean;
  cpuSec: number;
}

/** sessionStopBackgroundShell ends one background shell and what belongs to it. code
 *  "gone" means it had already exited (or the pid now names another process). `leftover`
 *  counts processes of its session that may still run: the Agent could not prove they belong
 *  to the shell, so it left them alone. */
export async function sessionStopBackgroundShell(
  session: string,
  shell: Pick<BackgroundShell, "pid" | "start">,
): Promise<{ ok: boolean; leftover?: number; code?: string; message?: string }> {
  const r = await apiJSON(
    `api/sessions/${encodeURIComponent(session)}/background-stop`,
    "POST",
    { pid: shell.pid, start: shell.start },
  ).catch(() => ({ error: { message: t("err.network") } }));
  const err = r?.error as ApiError | undefined;
  if (!err) return { ok: true, leftover: typeof r?.leftover === "number" ? r.leftover : 0 };
  const code = typeof err.code === "string" ? err.code : "";
  return { ok: false, message: errText(err) || t("err.send_failed"), ...(code ? { code } : {}) };
}

/** One live watch of a session (#3947), as the transcript poll's `watches` lists it. `ref` and
 *  `error` are member-, session- or ext-source-written text: render them as text only. */
export interface SessionWatch {
  id: string;
  /** "github" | "bitbucket" | "time" | "github_actions" | "bitbucket_pipelines" | "ext.<name>" */
  source: string;
  ref: string;
  types: string[];
  url?: string;
  /** What the provider calls the subject when ref is made of ids (a Teams channel). Render as text only. */
  name?: string;
  /** RFC 3339: when a time watch fires. */
  due?: string;
  /** RFC 3339: when the watch ends on its own. */
  expires?: string;
  /** RFC 3339: until when the session answers a Teams watch's mentions without a confirmation each. */
  repliesUntil?: string;
  /** The child session that asked for it with notify parent. */
  by?: string;
  /** The provider's last read error: it is not answering. */
  error?: string;
  /** What the latest successful read of a pull request saw. The title is the PR author's text:
   *  render it as text only. All absent before the first read and for other watches. */
  title?: string;
  /** "open" | "draft" | "merged" | "closed" */
  state?: string;
  /** The head commit's CI. The counts are absent when the provider's read does not count. */
  checks?: WatchChecks;
  /** "mergeable" | "conflict" | "unknown" */
  merge?: string;
  /** RFC 3339: when the provider's answer behind them was read. */
  polledAt?: string;
  /** The latest read could not refresh part of them; they are what an earlier read saw. */
  stale?: boolean;
}

export interface WatchChecks {
    state: "running" | "passed" | "failed" | "partial";
  total?: number;
  pending?: number;
  failed?: number;
  /** Some checks were not read: pending and failed are what was seen, at least. */
  partial?: boolean;
}

/** sessionEndWatch ends one watch of the session. code "not_found" means it had already gone. */
export async function sessionEndWatch(
  session: string,
  id: string,
): Promise<{ ok: boolean; code?: string; message?: string }> {
  const r = await apiJSON(
    `api/sessions/${encodeURIComponent(session)}/watches/${encodeURIComponent(id)}`,
    "DELETE",
  ).catch(() => ({ error: { message: t("err.network") } }));
  const err = r?.error as ApiError | undefined;
  if (!err) return { ok: true };
  const code = typeof err.code === "string" ? err.code : "";
  return { ok: false, message: errText(err) || t("err.send_failed"), ...(code ? { code } : {}) };
}

/** What one second stop (or stop-and-discard) threw away, kept by the driver until a tab
 *  restores or dismisses it (decision 4). `items` carry no state: all were still queued. */
export interface Discard {
  id: string;
  at: string;
  reason: string;
  items: QueueItem[];
}

/** Which stop the driver took a plain or discarding interrupt for. Absent from a Terminal
 *  (CLI) session's answer and from an Agent that predates ADR 0105. */
export type StopKind = "first" | "second" | "discard";

// The member's own input (decisions 2 and 4): what a person typed as this session's user.
// An empty or unknown kind is not, so an input of unclear origin is never put into the draft.
const MEMBER_ORIGINS = new Set(["member", "discord", "slack"]);
export const isMemberOrigin = (o: TurnOrigin | undefined): boolean => !!o && MEMBER_ORIGINS.has(o.kind);

const strOr = (v: unknown): string => (typeof v === "string" ? v : "");

function parseOrigin(v: unknown): TurnOrigin | undefined {
  if (!v || typeof v !== "object") return undefined;
  const o = v as Record<string, unknown>;
  const kind = strOr(o.kind);
  if (!kind) return undefined;
  const from = strOr(o.from);
  return from ? { kind, from } : { kind };
}

function parseQueueItem(v: unknown): QueueItem | null {
  if (!v || typeof v !== "object") return null;
  const o = v as Record<string, unknown>;
  const id = strOr(o.id);
  if (!id) return null; // an entry without an id cannot be acted on, nor keyed
  const item: QueueItem = { id, text: strOr(o.text) };
  if (Array.isArray(o.attachments)) {
    const att = o.attachments.filter((a): a is string => typeof a === "string" && a !== "");
    if (att.length) item.attachments = att;
  }
  const origin = parseOrigin(o.origin);
  if (origin) item.origin = origin;
  if (o.state === "queued" || o.state === "committed" || o.state === "sent" ||
      o.state === "steering" || o.state === "unconfirmed" || o.state === "declined" ||
      o.state === "cancel_pending") item.state = o.state;
  if (typeof o.steerTurnId === "string" && o.steerTurnId) item.steerTurnId = o.steerTurnId;
  if (typeof o.reason === "string" && o.reason) item.reason = o.reason;
  return item;
}

/** parseQueueItems reads messages' `queuedItems`. null means the key was absent: a Terminal
 *  (CLI) session, an idle one, or an Agent that predates ADR 0105 — the caller then falls
 *  back to `queuedPrompts` and offers no queue actions. */
export function parseQueueItems(v: unknown): QueueItem[] | null {
  if (!Array.isArray(v)) return null;
  return v.map(parseQueueItem).filter((x): x is QueueItem => x !== null);
}

export function parseDiscard(v: unknown): Discard | null {
  if (!v || typeof v !== "object") return null;
  const o = v as Record<string, unknown>;
  const id = strOr(o.id);
  if (!id) return null;
  const items = Array.isArray(o.items)
    ? o.items.map(parseQueueItem).filter((x): x is QueueItem => x !== null).map((it) => {
        delete it.state; // a discarded entry has no queue state left
        return it;
      })
    : [];
  return { id, at: strOr(o.at), reason: strOr(o.reason), items };
}

/** parseDiscards reads messages' `discardedInputs` (absent = nothing kept). */
export function parseDiscards(v: unknown): Discard[] {
  if (!Array.isArray(v)) return [];
  return v.map(parseDiscard).filter((x): x is Discard => x !== null);
}

// TurnResult: when ok=false, `message` is a rejection reason fit to show the user
// (question_pending and the like) and `code` the Agent's stable code (already_started …).
// Callers toast it and decide whether to restore the optimistic echo / draft they cleared —
// swallowing a rejection makes the message look sent and then silently gone.
export interface TurnResult {
  ok: boolean;
  message?: string;
  code?: string;
  /** The request or its response was lost in transit. */
  transportLost?: boolean;
  /** interrupt: which stop it was. Absent on Terminal (CLI) and from an older Agent. */
  stop?: StopKind;
  /** interrupt: what a second stop or a discard threw away. The Console does not rely on it:
   *  a lost answer is recovered from the poll's `discardedInputs` (decision 4). */
  discard?: Discard | null;
  /** remove: the entry taken out of the queue. */
  removed?: QueueItem;
  /** dismiss_discard: false when another tab (or a newer discard) got there first. */
  dismissed?: boolean;
  /** steer_queued_report: Codex acknowledged the report for the selected turn. */
  accepted?: boolean;
  /** interrupt (Terminal claude): the stopped prompt the Agent took back out of the CLI's input
   *  box, where claude puts a prompt stopped before its first reply byte (issue #3290). */
  restored?: string;
}
export interface TurnOpts {
  /** interrupt: stop and discard everything still queued (decision 3). Managed only. */
  discardQueue?: boolean;
  /** Queue entry or discard id. */
  id?: string;
  turnId?: string;
  /** start / steer: the idempotency key a retry sends again (Managed only). */
  clientMessageID?: string;
}
export async function sessionTurn(
  session: string,
  op: TurnOp,
  prompt?: string,
  // attachments: file attachments for MANAGED sessions only (saved absolute paths). The
  // driver converts them into API attachments (a v1 file part for opencode; docs/log/27
  // §10.2-3). Not passed for tui, where the Console weaves the path into the prompt body.
  attachments?: string[],
  opts?: TurnOpts,
): Promise<TurnResult> {
  const fail = (e: unknown): TurnResult => {
    const err = e as ApiError;
    const code = typeof err?.code === "string" ? err.code : "";
    return { ok: false, message: errText(err) || t("err.send_failed"), ...(code ? { code } : {}) };
  };
  const body: Record<string, unknown> = { op };
  if (op === "start" || op === "steer") {
    body.prompt = prompt;
    if (attachments?.length) body.attachments = attachments;
    if (opts?.clientMessageID) body.clientMessageID = opts.clientMessageID;
  } else if (op === "interrupt") {
    if (opts?.discardQueue) body.discard_queue = true;
  } else if (opts?.id) {
    body.id = opts.id;
  }
  if (op === "steer_queued_report") body.turn_id = opts?.turnId;
  const lost = Symbol("turn response lost");
  const transportLost: TurnResult = { ok: false, message: t("err.network"), transportLost: true };
  const r = await apiJSON(
    `api/sessions/${encodeURIComponent(session)}/turn`,
    "POST",
    body,
  ).catch(() => lost);
  if (r === lost) return transportLost;
  const err = r?.error as ApiError | undefined;
  if (!err) {
    const out: TurnResult = { ok: true };
    if (r?.stop === "first" || r?.stop === "second" || r?.stop === "discard") out.stop = r.stop;
    if (r && "discard" in r) out.discard = parseDiscard(r.discard);
    if (op === "steer_queued_report" && typeof r?.accepted === "boolean") out.accepted = r.accepted;
    if (op === "remove") out.removed = parseQueueItem(r?.removed) ?? undefined;
    if (typeof r?.dismissed === "boolean") out.dismissed = r.dismissed;
    if (op === "interrupt" && typeof r?.restored === "string" && r.restored.trim()) out.restored = r.restored;
    return out;
  }
  const code = String(err.code || "");
  // The legacy /input body exists only for the three original ops: an Agent without /turn
  // has no queue to edit and no discards to dismiss.
  if ((code === "http_404" || code === "http_405") && (op === "start" || op === "steer" || op === "interrupt")) {
    const legacy = op === "interrupt" ? { keys: ["Escape"] } : { prompt };
    const r2 = await apiJSON(`api/sessions/${encodeURIComponent(session)}/input`, "POST", legacy).catch(() => lost);
    if (r2 === lost) return transportLost;
    return r2?.error ? fail(r2.error) : { ok: true };
  }
  return fail(err);
}

/** sessionInterrupt is the chat's stop: a plain stop, or with discardQueue the emergency
 *  brake that also throws away everything still queued (ADR 0105 decisions 2 and 3). */
export const sessionInterrupt = (session: string, discardQueue = false): Promise<TurnResult> =>
  sessionTurn(session, "interrupt", undefined, undefined, discardQueue ? { discardQueue } : undefined);

/** sessionRemoveQueued takes one still-queued entry out of a Managed session's queue
 *  (decision 5). code "already_started" means it was committed first; "not_queued" that it
 *  is gone (run, removed or discarded by another tab). */
export const sessionRemoveQueued = (session: string, id: string): Promise<TurnResult> =>
  sessionTurn(session, "remove", undefined, undefined, { id });

export const sessionSteerQueuedReport = (session: string, id: string, turnId: string): Promise<TurnResult> =>
  sessionTurn(session, "steer_queued_report", undefined, undefined, { id, turnId });

export const sessionRequeueDeclinedReport = (session: string, id: string): Promise<TurnResult> =>
  sessionTurn(session, "requeue_declined_report", undefined, undefined, { id });

/** sessionDismissDiscard tells the driver to drop a kept discard, so other tabs stop offering
 *  it at their next poll (decision 4). Idempotent. */
export const sessionDismissDiscard = (session: string, id: string): Promise<TurnResult> =>
  sessionTurn(session, "dismiss_discard", undefined, undefined, { id });

// sessionPlanRespond decides a pending ExitPlanMode approval (claude TUI).
//
// Why not /input: while the approval dialog is up, typed text is SWALLOWED by the
// modal and the trailing Enter confirms its highlighted row — always an approval.
// The Agent's /plan-respond instead interrupts the dialog, waits for the composer to
// come back, and only then types the feedback; `delivered` reports whether that
// second half actually happened (false = the text never reached the session, so the
// caller must not treat its comments as sent).
export interface PlanRespondResult {
  ok: boolean;
  message?: string;
  code?: string;
  delivered?: boolean;
}
// planToken names the presentation the caller shows (the poll's pendingPlanToken): the Agent
// refuses the decision when another plan waits by then, instead of deciding that one unseen.
export async function sessionPlanRespond(
  session: string,
  decision: "approve" | "reject",
  feedback?: string,
  planToken?: string,
): Promise<PlanRespondResult> {
  const r = await apiJSON(`api/sessions/${encodeURIComponent(session)}/plan-respond`, "POST", {
    decision,
    ...(feedback ? { feedback } : {}),
    ...(planToken ? { plan_token: planToken } : {}),
  }).catch(() => ({ error: { message: t("err.network") } }));
  const err = r?.error as ApiError | undefined;
  if (err) return { ok: false, message: errText(err) || t("err.send_failed"), code: String(err.code || "") };
  // No feedback asked for ⇒ nothing to deliver, so report delivered.
  return { ok: true, delivered: feedback ? r?.feedback_delivered === true : true, message: r?.hint };
}

// sessionPlanFile asks WHERE the pending plan lives, so a launch can hand the path to a
// reviewing session. The Console itself only ever receives the plan TEXT (the pending card
// renders the hook payload), and a real plan is 12-36 KB — far too much to ride in a first
// prompt that a TUI launch types into the pane.
//
// `source` says which file it is: "claude" = the plan file claude is writing (so the
// planner's own revisions land at the same path), "snapshot" = a copy the Agent took
// because no path was recorded. Only the caller's diagnostics care; the path is usable
// either way.
export interface PlanFileResult {
  ok: boolean;
  path?: string;
  source?: "claude" | "snapshot";
  message?: string;
  code?: string;
}
export async function sessionPlanFile(session: string): Promise<PlanFileResult> {
  const r = await apiJSON(`api/sessions/${encodeURIComponent(session)}/plan-file`, "GET").catch(() => ({
    error: { message: t("err.network") },
  }));
  const err = r?.error as ApiError | undefined;
  if (err) return { ok: false, message: errText(err) || t("err.send_failed"), code: String(err.code || "") };
  if (!r?.path) return { ok: false, message: t("err.send_failed") };
  return { ok: true, path: String(r.path), source: r.source === "claude" ? "claude" : "snapshot" };
}

// A carried-over interaction (docs/log/75) — the question / plan / permission that was on
// screen when the session stopped. The modal does not come back on resume (an unanswered
// tool_use drops out of the conversation tree), so this is NOT answered with a key sequence:
// the Agent delivers the answer as prose after resuming.
import type { Question } from "../../features/mirror/transcript/types.ts";

export interface CarriedInteraction {
  kind: "question" | "plan" | "permission";
  capturedAt?: string;
  reason?: string;
  questions?: Question[];
  plan?: string;
  permission?: string;
  text?: string;
}

export interface CarriedAnswerInput {
  labels?: string[];
  notes?: string;
}

// sessionCarriedAnswer sends the answer to a carried-over interaction. The target Workspace
// may be stopped, so the CP allows auto-start on this one endpoint (an explicit user action
// means "I am using it now").
export async function sessionCarriedAnswer(
  session: string,
  body: {
    decision: "answer" | "approve" | "reject" | "continue" | "discard";
    answers?: CarriedAnswerInput[];
    feedback?: string;
  },
): Promise<{ ok: boolean; message?: string; code?: string }> {
  const r = await apiJSON(`api/sessions/${encodeURIComponent(session)}/carried-answer`, "POST", body).catch(
    () => ({ error: { message: t("err.network") } }),
  );
  const err = r?.error as ApiError | undefined;
  if (err) return { ok: false, message: errText(err) || t("err.send_failed"), ...(err.code ? { code: err.code } : {}) };
  return { ok: true };
}

// One question's structured answer inside an Interaction reply (docs/log/27 §5).
// A multi-question form replies with one entry per question, in order.
export interface InteractionAnswer {
  text?: string; // free-form input
  options?: number[]; // option indices (several of them for a multi-select)
}

// sessionRespond answers a MANAGED session's pending question by interaction id.
// TUI sessions keep the keys/seq path — their modal is driven by navigation and
// has no "answer by id" surface (the Agent answers respond_unsupported for them).
// Rejection reasons (unknown id, driver not implemented, …) are returned in TurnResult shape
// rather than dropped, so callers can toast them instead of generic wording — the same
// contract as sessionTurn.
export const sessionRespond = (
  session: string,
  id: string,
  answers: InteractionAnswer[],
): Promise<TurnResult> =>
  apiJSON(`api/sessions/${encodeURIComponent(session)}/respond`, "POST", {
    id,
    decision: "answer",
    answers,
  }).then((r) => (r?.error ? { ok: false, message: errText(r.error as ApiError) } : { ok: true }));

// sessionCancelInteraction declines a MANAGED session's pending question by id. It is the
// question card's Cancel on Managed, never a stop: ADR 0105 decision 7 lets only codex follow
// the stop rules there (its driver turns the cancel into an Interrupt); every other driver
// answers with the runtime's own rejection, which leaves the queue alone. A /turn interrupt
// here would instead be a second stop inside an episode and discard the queue.
export const sessionCancelInteraction = (session: string, id: string): Promise<TurnResult> =>
  apiJSON(`api/sessions/${encodeURIComponent(session)}/respond`, "POST", { id, decision: "cancel" }).then((r) =>
    r?.error ? { ok: false, message: errText(r.error as ApiError) } : { ok: true },
  );

// sessionApprove answers a MANAGED session's pending tool approval by interaction id.
// It is deliberately separate from sessionRespond: an approval takes allow/deny, not an
// answer, and a Claude Terminal (CLI) session's permission dialog is answered in its terminal.
export const sessionApprove = (session: string, id: string, allow: boolean): Promise<TurnResult> =>
  apiJSON(`api/sessions/${encodeURIComponent(session)}/respond`, "POST", {
    id,
    decision: allow ? "allow" : "deny",
  }).then((r) => (r?.error ? { ok: false, message: errText(r.error as ApiError) } : { ok: true }));

// sessionSettings updates a MANAGED session's dynamic thread settings (docs/log/27 §9.4-3:
// changing model / effort / mode on a running session). An empty field means "leave
// unchanged". TUI sessions use each CLI's own in-session settings instead.
export interface ManagedThreadSettings {
  model: string;
  effort: string;
  mode: "plan" | "normal" | "";
  dynamicModel?: boolean;
  dynamicEffort?: boolean;
  dynamicMode?: boolean;
}

export const sessionSettingsGet = (session: string): Promise<ManagedThreadSettings & { error?: ApiError }> =>
  api(`api/sessions/${encodeURIComponent(session)}/settings`);

export interface SettingsResult {
  ok: boolean;
  message?: string;
  settings?: ManagedThreadSettings;
}

export const sessionSettings = async (
  session: string,
  s: {
    model?: string;
    effort?: string;
    mode?: "plan" | "normal";
    clearModel?: boolean;
    clearEffort?: boolean;
  },
): Promise<SettingsResult> => {
  const r = await apiJSON(`api/sessions/${encodeURIComponent(session)}/settings`, "POST", s).catch(() => ({
    error: { message: t("err.network") },
  }));
  if (r?.error) return { ok: false, message: errText(r.error) || t("err.settings_change_failed") };
  return {
    ok: true,
    settings: {
      model: typeof r.model === "string" ? r.model : "",
      effort: typeof r.effort === "string" ? r.effort : "",
      mode: r.mode === "plan" || r.mode === "normal" ? r.mode : "",
    },
  };
};

// Upload one pasted image to a session (multipart, field "file"). Returns the saved
// absolute path + basename so the composer can reference it in the prompt (claude reads
// it with the Read tool) and preview it via GET api/sessions/{name}/pasted/{name}.
export function pasteImage(
  session: string,
  file: File,
  signal?: AbortSignal,
): Promise<{ status: number; path?: string; name?: string; error?: unknown }> {
  const fd = new FormData();
  fd.append("file", file, file.name || "pasted.png");
  return statusJSON(`api/sessions/${encodeURIComponent(session)}/paste-image`, {
    method: "POST",
    body: fd,
    signal,
  });
}

// Upload one pasted image to an assistant chat (multipart, field "file"). Mirrors
// pasteImage but keyed by conversation id: the chat's claude opens the returned absolute
// path with its Read tool. Preview via GET api/chat/conversations/{id}/pasted/{name}.
export function chatPasteImage(
  convId: string,
  file: File,
): Promise<{ status: number; path?: string; name?: string; error?: unknown }> {
  const fd = new FormData();
  fd.append("file", file, file.name || "pasted.png");
  return statusJSON(`api/chat/conversations/${encodeURIComponent(convId)}/paste-image`, {
    method: "POST",
    body: fd,
  });
}

// File-management ops (create / rename / delete). Each returns {status, …json}
// so callers can branch on 409 (exists) etc. The fetch wrapper adds X-AF-Tenant.
const fsWrite = (path: string, opts: RequestInit): Promise<FsResult> => statusJSON(path, opts);
const q = encodeURIComponent;
export const fsMkdir = (path: string) => fsWrite(`api/fs/mkdir?path=${q(path)}`, { method: "POST" });
export const fsNewFile = (path: string) => fsWrite(`api/fs/newfile?path=${q(path)}`, { method: "POST" });
export const fsRename = (from: string, to: string) =>
  fsWrite(`api/fs/rename?from=${q(from)}&to=${q(to)}`, { method: "POST" });
export const fsDelete = (path: string) => fsWrite(`api/fs/delete?path=${q(path)}`, { method: "DELETE" });

// Recursive filename search under a home-relative root (rg-backed). Returns
// home-relative file paths whose path (relative to root) matches the query,
// plus `truncated` when the result cap was hit. Never rejects — a proxy/agent
// error folds into an empty result so the tree filter degrades gracefully.
export async function fsSearch(root: string, query: string): Promise<{ results: string[]; truncated: boolean; needsUpdate?: boolean }> {
  const r = await api(`api/fs/search?path=${q(root)}&q=${q(query)}&syntax=terms`);
  const terms = parseSearchQuery(query);
  if (r && !r.error && r.syntax !== "terms" && (terms.length > 1 || terms.some((term) => term.excluded || term.literal))) {
    return { results: [], truncated: false, needsUpdate: true };
  }
  return {
    results: Array.isArray(r?.results) ? (r.results as string[]) : [],
    truncated: !!r?.truncated,
  };
}

// --- assistant chat (docs/log/19) ---
// Headless-CLI LLM chat/translation. Thin wrappers over the /api/chat/* endpoints;
// callers own the response shape (Conversation / ConversationMeta in types/chat).
import type { Conversation, ConversationMeta, ChatStep } from "../../types/chat.ts";
import type { SessionKind, SessionWorkLink, SessionWorkLinkRole } from "../../types/session.ts";
import type { Assistant, AssistantInput } from "../../types/assistant.ts";

export const chatList = (): Promise<{ conversations: ConversationMeta[] }> =>
  api("api/chat/conversations");
// Create a conversation from an assistant template (docs/log/19 Q2): the Agent snapshots
// the assistant's agent/model/persona/tools/knowledge onto the new thread. Optionally
// attach a file/dir (docs/log/19 Phase C): its dir is added to knowledge and the response
// carries a `seed` prompt (composed with the absolute path) to prefill the composer.
export interface ChatCreateOpts {
  attachPath?: string; // browse-root-relative file/dir to hand to the assistant
  seedVerb?: "translate" | "summarize" | ""; // shapes the seed prompt
}
export const chatCreate = (
  assistantId: string,
  title?: string,
  opts?: ChatCreateOpts,
): Promise<Conversation> =>
  apiJSON("api/chat/conversations", "POST", {
    assistant_id: assistantId,
    title,
    attach_path: opts?.attachPath,
    seed_verb: opts?.seedVerb,
  });
export const chatGet = (id: string): Promise<Conversation> =>
  api(`api/chat/conversations/${encodeURIComponent(id)}`);
// Rename a conversation's display title (docs/log/19).
export const chatRename = (id: string, title: string): Promise<Conversation> =>
  apiJSON(`api/chat/conversations/${encodeURIComponent(id)}`, "PATCH", { title });
// Switch the backend CLI of an existing conversation (docs/log/19). The agent-priority setting
// only applies to NEW conversations, so this is the way to move a thread in progress: the
// backend re-pins the conversation, re-resolves the model from that CLI's row in settings,
// and replays the history the new backend hasn't seen with the next message. 409
// (conversation_busy) while a turn is running — stop it first.
export const chatSetAgent = (id: string, agent: string): Promise<Conversation & { error?: ApiError }> =>
  apiJSON(`api/chat/conversations/${encodeURIComponent(id)}`, "PATCH", { agent });
// Preview-only AI title suggestion (mirrors the session /title/suggest endpoint): never
// writes the conversation's title, just returns a candidate for the rename dialog.
export const chatSuggestTitle = (id: string): Promise<{ suggestedTitle?: string; error?: ApiError }> =>
  apiJSON(`api/chat/conversations/${encodeURIComponent(id)}/title/suggest`, "POST");
// Preview-only LLM reply suggestions v2 (chat_suggest_reply.go): context-aware short
// reply candidates for the composer's ✨ button. Never writes anything.
export const chatSuggestReplies = (id: string): Promise<{ suggestions?: string[]; error?: ApiError }> =>
  apiJSON(`api/chat/conversations/${encodeURIComponent(id)}/suggest-replies`, "POST");
export const chatDelete = (id: string): Promise<Response> =>
  raw(`api/chat/conversations/${encodeURIComponent(id)}`, { method: "DELETE" });
// Stop an in-flight assistant turn. The streaming turn is detached from its request
// connection (survives a reload), so aborting the fetch no longer cancels it — this does.
export const chatStop = (id: string): Promise<Response> =>
  raw(`api/chat/conversations/${encodeURIComponent(id)}/stop`, { method: "POST" });
// Compact the conversation's context (docs/log/33 stage 2): the backend summarizes the current
// provider session, resets the resume handles, and carries only the summary into a fresh
// session on the next turn. Returns the updated conversation (or {error}).
export const chatCompact = (id: string): Promise<Conversation & { error?: ApiError }> =>
  apiHeld(`api/chat/conversations/${encodeURIComponent(id)}/compact`, "POST");
// Work plan (docs/log/33 stage 5): a slot carried verbatim across compaction. `set` is a
// manual edit (an empty string clears it); `refresh` re-derives the plan from the recent
// conversation in a one-shot headless run — it does not use the conversation's provider
// session, so refreshing adds no context. Both return the updated conversation.
export const chatSetPlan = (id: string, plan: string): Promise<Conversation & { error?: ApiError }> =>
  apiJSON(`api/chat/conversations/${encodeURIComponent(id)}/plan`, "PUT", { plan });
export const chatRefreshPlan = (id: string): Promise<Conversation & { error?: ApiError }> =>
  apiHeld(`api/chat/conversations/${encodeURIComponent(id)}/plan/refresh`, "POST");
// Send returns the assistant message + the updated conversation, or {error} on failure.
export const chatSend = (
  id: string,
  content: string,
): Promise<{ conversation?: Conversation; error?: ApiError }> =>
  apiJSON(`api/chat/conversations/${encodeURIComponent(id)}/messages`, "POST", { content });

// Streaming send (Phase B): POST the message and read a Server-Sent Events stream
// of token deltas. Frames are `data: {json}` separated by blank lines; json is one
// of {delta}, {error}, or {done, conversation}. onDelta fires per chunk; onDone with
// the final saved conversation; onError with a message. Resolves when the stream ends.
export interface ChatStreamHandlers {
  onAgent?: (agent: SessionKind) => void;
  onDelta?: (text: string) => void;
  onStep?: (step: ChatStep) => void; // a completed work-step item (narration + tools before a tool call)
  onDone?: (conv: Conversation | undefined) => void;
  onError?: (msg: string) => void;
}
export async function chatStream(
  id: string,
  content: string,
  h: ChatStreamHandlers,
  signal?: AbortSignal,
  // retry: re-run of a turn whose user message the server already stored (it keeps the message
  // instead of appending the same one again).
  retry?: boolean,
): Promise<void> {
  let res: Response;
  try {
    res = await fetch(rel(`api/chat/conversations/${encodeURIComponent(id)}/stream`), {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ content, ...(retry ? { retry: true } : {}) }),
      signal,
    });
  } catch {
    if (signal?.aborted) return; // user stopped the turn — not an error
    h.onError?.(t("err.send_failed"));
    return;
  }
  if (!res.ok || !res.body) {
    let msg = t("err.send_failed");
    try {
      const j = await res.json();
      msg = errText(j?.error) || msg;
    } catch {
      /* non-JSON error body */
    }
    h.onError?.(msg);
    return;
  }
  const reader = res.body.getReader();
  const dec = new TextDecoder();
  let buf = "";
  const drain = () => {
    let idx: number;
    while ((idx = buf.indexOf("\n\n")) >= 0) {
      const frame = buf.slice(0, idx);
      buf = buf.slice(idx + 2);
      const line = frame.startsWith("data:") ? frame.slice(5).trim() : frame.trim();
      if (!line) continue;
      let obj: {
        agent?: SessionKind;
        delta?: string;
        step?: ChatStep;
        error?: unknown;
        done?: boolean;
        conversation?: Conversation;
      };
      try {
        obj = JSON.parse(line);
      } catch {
        continue;
      }
      if (obj.agent) h.onAgent?.(obj.agent);
      else if (typeof obj.delta === "string") h.onDelta?.(obj.delta);
      else if (obj.step) h.onStep?.(obj.step);
      else if (obj.error != null) h.onError?.(errText(obj.error as ApiError) || String(obj.error));
      else if (obj.done) h.onDone?.(obj.conversation);
    }
  };
  try {
    for (;;) {
      const { value, done } = await reader.read();
      if (done) break;
      buf += dec.decode(value, { stream: true });
      drain();
    }
    buf += dec.decode();
    drain();
  } catch {
    if (signal?.aborted) return; // user stopped mid-stream — silent, keep the partial
    // otherwise the connection dropped; leave it (onDone just won't fire)
  }
}

// --- deletion lock (docs/log/45) ---
// Pin / release a session, working copy (worktrees included) or assistant conversation
// against deletion. The protection itself lives in the Agent's REST layer, so deletions that
// never pass through here (the operator's MCP tools, the bridge) are stopped by the same 403
// locked. The UI only disables the delete item when locked — the server is always the
// authority.
export const sessionSetLock = (name: string, locked: boolean): Promise<{ locked?: boolean; error?: ApiError }> =>
  apiJSON(`api/sessions/${encodeURIComponent(name)}/lock`, "POST", { locked });
// Delete a session: the Agent moves it to the cleanup trash, where it can be restored
// (ADR 0101). stop = stop it first if it is running (otherwise a running one answers 409).
// Written for an Agent older than ADR 0101 too, since the Console can be newer than it:
//   - reclaim=1: without it such an Agent forgot the session WITHOUT the trash;
//   - it does not know stop=1 and answers a running session 409 session_running, so with
//     stop the session is halted and the delete tried once more. A current Agent halts it
//     itself and never answers session_running to stop=1 (a session resumed mid-delete is
//     session_resumed, which is NOT retried: that would stop someone's resumed session).
export const sessionDelete = async (name: string, opts: { stop?: boolean } = {}): Promise<Response> => {
  const url = `api/sessions/${encodeURIComponent(name)}?reclaim=1${opts.stop ? "&stop=1" : ""}`;
  const res = await raw(url, { method: "DELETE" });
  if (!opts.stop || res.status !== 409) return res;
  const j = await res
    .clone()
    .json()
    .catch(() => null);
  const code = typeof j?.error === "object" ? j?.error?.code : j?.error;
  if (code !== "session_running") return res;
  const halted = await raw(`api/sessions/${encodeURIComponent(name)}/halt`, { method: "POST" });
  if (!halted.ok) return res;
  return raw(url, { method: "DELETE" });
};
// Attention beacon (docs/log/75 P3): tells the Workspace's idle clock that a person is
// touching the Console right now. The response is ignored — a dropped presence record is
// picked up by the next action. auto-start is not allowed, so this never wakes a stopped
// Workspace.
export const workspaceAttention = (): Promise<unknown> =>
  apiJSON("api/workspace/attention", "POST", {}).catch(() => null);

// Keep-awake pin (docs/log/75): protects this session from idle auto-stop (tier1 session
// halt / tier2 Workspace stop) for a bounded time. hours<=0 releases it. Expiring on a clock
// is the whole point — a pin nobody removes is a forgotten terminal tab that keeps billing
// silently. Extending means pressing it again.
export const sessionKeepAwake = (
  name: string,
  hours: number,
): Promise<{ keepAwakeUntil?: string; error?: ApiError }> =>
  apiJSON(`api/sessions/${encodeURIComponent(name)}/keep-awake`, "POST", { hours });

// Work item link added by hand (#6060). The Agent records it on the session; a link to a pull
// request URL is read by its PR watch like any other. `links` is the session's links after the
// call, which lacks the item when the session already holds the maximum.
export const sessionLinkItem = (
  name: string,
  link: { provider: string; key: string; role: SessionWorkLinkRole; title: string; url: string },
): Promise<{ changed?: boolean; links?: SessionWorkLink[]; error?: ApiError }> =>
  apiJSON(`api/sessions/${encodeURIComponent(name)}/links`, "POST", link);

// Work item link removal (#3166): drops the session's link to one item. The Agent refuses to
// drop the item a session was launched for, and remembers a removed PR so the branch-PR
// lookup does not link it again. `url` is the page of a GitLab or Gitea / Forgejo item, whose key
// names its server by host only: a link to another server's item of that key is then refused, not
// removed.
export const sessionUnlinkItem = (
  name: string,
  provider: string,
  key: string,
  url = "",
): Promise<{ changed?: boolean; error?: ApiError }> =>
  apiJSON(`api/sessions/${encodeURIComponent(name)}/links`, "POST", { provider, key, remove: true, ...(url ? { url } : {}) });

// Stop-after-turn arm (docs/log/85): the pin's mirror image — stop this session once the turn
// it is running ends. The stop is resumable, and a new instruction releases the arm.
export const sessionStopAfterTurn = (
  name: string,
  on: boolean,
): Promise<{ stopAfterTurnAt?: string; error?: ApiError }> =>
  apiJSON(`api/sessions/${encodeURIComponent(name)}/stop-after-turn`, "POST", { on });

// Spend budget (#1054). The spend is an estimate at list price (the CLI's own reported cost
// where it gives one); a cap at or under it pauses the session after its turn, and past
// hardFactor × the cap the session is halted mid-turn.
export interface SessionSpendChild {
  name: string;
  display: string;
  kind: string;
  alive: boolean;
  spendCapUsd?: number;
  spendUsd: number;
  priced: boolean;
}
export interface SessionSpend {
  name: string;
  spendCapUsd?: number;
  spendCapHitAt?: string;
  hardFactor: number;
  spendUsd: number;
  priced: boolean;
  unpriced?: boolean;
  reported?: boolean;
  children: SessionSpendChild[];
  childrenUsd: number;
}
export const sessionSpend = (name: string): Promise<SessionSpend & { error?: ApiError }> =>
  api(`api/sessions/${encodeURIComponent(name)}/spend`);
export const sessionSetSpendCap = (
  name: string,
  usd: number,
): Promise<{ spendCapUsd?: number; spendCapHitAt?: string; spendUsd?: number; error?: ApiError }> =>
  apiJSON(`api/sessions/${encodeURIComponent(name)}/spend-cap`, "POST", { usd });
export const repoSetLock = (name: string, locked: boolean): Promise<{ locked?: boolean; error?: ApiError }> =>
  apiJSON(`api/repos/${encodeURIComponent(name)}/lock`, "POST", { locked });
export const chatSetLock = (id: string, locked: boolean): Promise<{ locked?: boolean; error?: ApiError }> =>
  apiJSON(`api/chat/conversations/${encodeURIComponent(id)}/lock`, "POST", { locked });

// --- assistant templates (docs/log/19 Q2) ---
// Configurable chat personas. Builtins are code-injected on the Agent (not editable);
// user-defined ones support create/update/delete.
export const assistantList = (): Promise<{ assistants: Assistant[] }> =>
  api("api/assistants");
export const assistantGet = (id: string): Promise<Assistant> =>
  api(`api/assistants/${encodeURIComponent(id)}`);
export const assistantCreate = (input: AssistantInput): Promise<Assistant> =>
  apiJSON("api/assistants", "POST", input);
export const assistantUpdate = (id: string, input: AssistantInput): Promise<Assistant> =>
  apiJSON(`api/assistants/${encodeURIComponent(id)}`, "PUT", input);
export const assistantDelete = (id: string): Promise<Response> =>
  raw(`api/assistants/${encodeURIComponent(id)}`, { method: "DELETE" });

// --- launch prompt templates (repo launch modal) ---
// Aggregated read-only from the working copy: .claude/commands, .claude/skills,
// .agent-fleet/launch-prompts.md. Bodies are verbatim; the modal does {{repo}}/
// {{branch}}/{{path}} expansion and adds a client-side history group (localStorage).
export interface PromptTemplateItem {
  id: string;
  label: string;
  body: string;
}
export interface PromptTemplateGroup {
  source: string; // command | skill | file
  label: string;
  items: PromptTemplateItem[];
}
export const repoPromptTemplates = (name: string): Promise<{ groups: PromptTemplateGroup[] }> =>
  api(`api/repos/${encodeURIComponent(name)}/prompt-templates`);

// --- session skills (mirror skill picker, docs/log/50 / ADR0034) ---
// Invocable skills/commands for a RUNNING session. Sources are kind-specific
// (claude/codex/opencode: filesystem conventions; cursor: the CLI-advertised
// ACP list) — the Agent resolves them; unsupported kinds answer an empty list.
export interface SessionSkill {
  name: string; // invocation name, no "/" or "$" prefix
  description?: string;
  argumentHint?: string;
  source: "project" | "user" | "cli";
  type: "skill" | "command";
  // Native invocation: exact string to insert into the composer ("/name " / "$name ").
  // Empty for foreign entries (below).
  invoke?: string;
  // Cross-skill injection (docs/log/50 §8): a skill from ANOTHER convention this kind's
  // CLI won't discover natively. The composer turns it into a "read {path} and follow
  // its instructions" prompt — plain text, so it works on any kind/driver.
  path?: string; // SKILL.md path: repo-relative, or absolute for a tree outside the CWD (a user root, an ancestor)
  origin?: string; // convention dir (".claude" | ".codex" | ".agents" | ".muse") — shown as a badge
}
export const sessionSkills = (session: string): Promise<{ skills: SessionSkill[] }> =>
  api(`api/sessions/${encodeURIComponent(session)}/skills`);
// The same list for a session not started yet (the launch modal): what `kind` would see in
// the working copy, or in `subdir` beneath it. A worktree launch is answered from this
// working copy's tree, since the worktree does not exist until the launch creates it.
export const repoSkills = (repo: string, kind: string, subdir: string): Promise<{ skills: SessionSkill[] }> =>
  api(`api/repos/${encodeURIComponent(repo)}/skills?${new URLSearchParams({ kind, subdir })}`);

// --- memo queue (docs/log/21) ---
// Per-membership notes accumulated across devices, then flushed to a session as one
// message. Persisted in the Control Plane (membership-scoped), so they sync between
// devices; there is no server push, so callers refetch on open + poll while open.
import type {
  Memo,
  MemoInput,
  MemoCreated,
  MemoPatch,
  MemoCategory,
  MemoCategoryInput,
  MemoCategoryPatch,
  MemoQueuePutBody,
} from "../../types/memo.ts";

// `tenant`, when given, reads that tenant's queue instead of the one selected when the request
// goes out.
export const memoList = (tenant?: string): Promise<Memo[]> =>
  api("api/memos", tenant ? { headers: { "X-AF-Tenant": tenant } } : undefined);
// `tenant`, when given, pins the memo to that tenant's queue instead of the one selected when
// the request goes out (a stash that uploaded its files there). `user` pins the member it is made as
// in the same way.
export const memoCreate = (input: MemoInput, tenant?: string, user = ""): Promise<MemoCreated> =>
  apiJSON("api/memos", "POST", input, tenant || user ? { ...(tenant ? { "X-AF-Tenant": tenant } : {}), ...userHeader(user) } : undefined);
export const memoUpdate = (id: string, patch: MemoPatch): Promise<Memo> =>
  apiJSON(`api/memos/${encodeURIComponent(id)}`, "PATCH", patch);
export const memoDelete = (id: string): Promise<Response> =>
  raw(`api/memos/${encodeURIComponent(id)}`, { method: "DELETE" });

// Upload one memo image attachment (multipart, field "file"). Membership-scoped:
// stored in the workspace container under memo-images with no session/conv key, so a
// memo shared from any device can carry it and flush into whichever session is chosen.
// Returns the saved absolute path + basename — the flush references the path (the agent
// opens it with its Read tool) and the Console previews the basename via memoImageURL.
// `hold` stores it already held for an unsent draft (memoImageHold), so no sweep can take it
// before the caller has read the answer; the caller then owes the release.
// `tenant` names the workspace to store it in when a draft outlives a tenant switch, `user` the
// member it is stored as when one outlives a change of the signed-in user.
export function memoPasteImage(
  file: File,
  opts?: { hold?: boolean; tenant?: string; user?: string },
): Promise<{ status: number; path?: string; name?: string; error?: unknown }> {
  const fd = new FormData();
  fd.append("file", file, file.name || "pasted.png");
  return statusJSON(`api/memos/paste-image${opts?.hold ? "?hold=1" : ""}`, {
    method: "POST",
    body: fd,
    headers: { ...(opts?.tenant ? { "X-AF-Tenant": opts.tenant } : {}), ...userHeader(opts?.user ?? "") },
  });
}

// Relative URL of a stored memo image by basename. The endpoint requires the tenant
// header (fetch injects X-AF-Tenant), so a bare <img src> can't reach it — fetch it as a
// blob via raw() for an object URL, as MirrorView's PastedThumb does.
export const memoImageURL = (name: string): string =>
  `api/memos/images/${encodeURIComponent(name)}`;

// Best-effort disk hygiene: tell the workspace agent which memo-image basenames are
// still referenced by a memo; it unlinks every other image stored more than a grace
// period ago, except those a composer holds (memoImageHold). Fire-and-forget —
// a failure (container stopped, network) just leaves stale files for the next sweep.
// `listedAt` is memoImageGCClock's answer from before the memo list was read: the agent refuses a
// list older than the grace period, which a tab frozen before this call would send.
export const memoImageGC = (keep: string[], listedAt: number): Promise<Response> =>
  rawJSON("api/memos/images/gc", "POST", { keep, listedAt });

// The agent's clock, in Unix milliseconds; null when it has none to give (container stopped, or
// an agent from before the route existed).
export const memoImageGCClock = async (): Promise<number | null> => {
  const res = (await api("api/memos/images/gc")) as { now?: unknown } | null;
  return typeof res?.now === "number" ? res.now : null;
};

// Renew, or with `release` drop, the holds an unsent draft has on its uploaded images. A held
// image survives a sweep asked for by any tab or device until it is released or the hold
// expires unrenewed (memoImageHoldTTL in the agent). Renewing one that is not held does
// nothing. `tenant` is the one the images were uploaded to, which a draft can outlive.
// keepalive (the default): a release is sent while the page goes away. The browser refuses a
// keepalive body past 64 KiB, counted across every keepalive request in flight, before sending
// it, so a caller that may name many images can turn it off.
export const memoImageHold = (
  names: string[],
  tenant: string,
  release = false,
  opts?: { keepalive?: boolean; signal?: AbortSignal },
): Promise<Response> =>
  raw("api/memos/images/hold", {
    method: "POST",
    headers: { "Content-Type": "application/json", ...(tenant ? { "X-AF-Tenant": tenant } : {}) },
    body: JSON.stringify({ names, release }),
    keepalive: opts?.keepalive ?? true,
    ...(opts?.signal ? { signal: opts.signal } : {}),
  });
// Flush concatenates the selected memos (by id) into one message, sends it once to
// the session, and stamps them sent. `text`, when given, is sent verbatim instead of the
// server-composed message (the send modal lets the user edit it first). Returns
// {sent, sentAt, ids} or {error}. `keep` sends without stamping: the memos stay unsent.
export const memoFlush = (
  sessionName: string,
  ids: string[],
  text?: string,
  keep?: boolean,
): Promise<{ sent?: number; sentAt?: string; ids?: string[]; error?: ApiError }> =>
  apiJSON("api/memos/flush", "POST", { sessionName, ids, ...(text ? { text } : {}), ...(keep ? { keep: true } : {}) });

// First-class categories (docs/log/21 UI overhaul): add empty, rename (cascades onto memos),
// reorder by drag. Membership-scoped like the memos.
export const memoCategoryList = (): Promise<MemoCategory[]> => api("api/memo-categories");
export const memoCategoryCreate = (input: MemoCategoryInput): Promise<MemoCategory> =>
  apiJSON("api/memo-categories", "POST", input);
export const memoCategoryUpdate = (id: string, patch: MemoCategoryPatch): Promise<MemoCategory> =>
  apiJSON(`api/memo-categories/${encodeURIComponent(id)}`, "PATCH", patch);
export const memoCategoryDelete = (id: string): Promise<Response> =>
  raw(`api/memo-categories/${encodeURIComponent(id)}`, { method: "DELETE" });

/** A write's answer: the saved body, or {error}. apiJSON resolves an HTTP error as {error}. */
export type MemoWriteResult = { error?: ApiError } & Record<string, unknown>;

// Auto-run settings of categories (ADR 0137). The reads answer the raw body: the caller
// normalises it (features/memo/queues.ts), because the CP can answer a JSON null where an array
// is expected and nothing above the memo section would catch the throw.
export const memoQueueList = (): Promise<unknown> => api("api/memo-queues");
export const memoQueuePut = (categoryId: string, body: MemoQueuePutBody): Promise<MemoWriteResult> =>
  apiJSON(`api/memo-queues/${encodeURIComponent(categoryId)}`, "PUT", body);
export const memoQueueDelete = (categoryId: string): Promise<Response> =>
  raw(`api/memo-queues/${encodeURIComponent(categoryId)}`, { method: "DELETE" });
// The repository's settings file of a category (#4881): the difference from the member's
// settings (raw: readRepoSettings normalises it), the approval of some or all of it, and the
// member's settings written as a file. The approval names keys only: the values come from the
// file at the commit the difference showed.
export const memoRepoSettings = (categoryId: string): Promise<unknown> =>
  api(`api/memo-queues/${encodeURIComponent(categoryId)}/repo-settings`);
export const memoRepoApprove = (categoryId: string, body: { commit: string; approvalTag: string; keys: string[] }): Promise<MemoWriteResult> =>
  apiJSON(`api/memo-queues/${encodeURIComponent(categoryId)}/repo-settings/approve`, "POST", body);
export const memoRepoExport = (categoryId: string): Promise<unknown> =>
  api(`api/memo-queues/${encodeURIComponent(categoryId)}/repo-settings/export`);
// Release held messages, each with the content hash its card showed. All or none: a changed
// message answers 409 memo_release_stale with error.stale.
export const memoRelease = (items: { id: string; contentHash: string }[]): Promise<MemoWriteResult> =>
  apiJSON("api/memos/release", "POST", { items });
// Stop chain (ADR 0137, addendum 2026-11-20): the next continuation of the chain a message belongs to is held.
export const memoStopChain = (id: string): Promise<MemoWriteResult> =>
  apiJSON(`api/memos/${encodeURIComponent(id)}/stop-chain`, "POST", {});
// Run next / Clear run next (#5021): the claim takes a marked waiting message before the oldest.
// Member login only. 409 memo_locked when the message is no longer waiting.
export const memoSetRunNext = (id: string, runNext: boolean): Promise<MemoWriteResult> =>
  apiJSON(`api/memos/${encodeURIComponent(id)}/run-next`, "POST", { runNext });
export const memoConfirmPrerequisite = (id: string, prerequisiteId: string, deliveryId: string): Promise<MemoWriteResult> =>
  apiJSON(`api/memos/${encodeURIComponent(id)}/confirm-prerequisite`, "POST", { prerequisiteId, deliveryId });
// The manual Tidy's apply (ADR 0137 section 8): the operations the member approved, as one run.
// 409 memo_tidy_stale (error.stale names the changed notes) and 400 memo_tidy_invalid
// (error.tidyCode is the validator's code) both change nothing.
export const memoTidyApply = (body: unknown): Promise<MemoWriteResult> => apiJSON("api/memo-tidy/apply", "POST", body);
export const memoQueueFire = (categoryId: string): Promise<MemoWriteResult> =>
  apiJSON(`api/memo-queues/${encodeURIComponent(categoryId)}/fire`, "POST", {});
// The same press for one waiting memo, on a route of its own: a Control Plane that predates it
// answers 404 and starts nothing, where a body on the plain route would be ignored and the oldest
// memos started instead. 409 memo_queue_memo_not_ready when the memo cannot run now, 404 when it is
// not in this category.
export const memoQueueFireOne = (categoryId: string, memoId: string): Promise<MemoWriteResult> =>
  apiJSON(`api/memo-queues/${encodeURIComponent(categoryId)}/fire/${encodeURIComponent(memoId)}`, "POST", {});
// Lifts a pause: the Control Plane stopped starting runs by itself after two in a row failed at
// their first turn. 204 without a body on success.
export const memoQueueResume = (categoryId: string): Promise<MemoWriteResult> =>
  apiJSON(`api/memo-queues/${encodeURIComponent(categoryId)}/resume`, "POST", {});
// Ends an open run from the history: it closes as "ended", frees its slot and its session is
// stopped (not archived). Idempotent; 409 delivery_not_open for a run with no session yet.
export const memoQueueDeliveryEnd = (categoryId: string, deliveryId: string): Promise<MemoWriteResult> =>
  apiJSON(`api/memo-queues/${encodeURIComponent(categoryId)}/deliveries/${encodeURIComponent(deliveryId)}/end`, "POST", {});
// Returns a closed run's notes to the queue (ADR 0137, addendum 2026-11-19, part B): they wait
// again with no time and no hand-backs counted. 409 memo_ref_taken names the waiting note that holds
// the same work item, nothing_to_return when no note is still the run's.
export const memoQueueDeliveryReturn = (categoryId: string, deliveryId: string): Promise<MemoWriteResult> =>
  apiJSON(`api/memo-queues/${encodeURIComponent(categoryId)}/deliveries/${encodeURIComponent(deliveryId)}/return`, "POST", {});
// `openToo` also asks for every run that is not closed, however old: the plain list is the newest
// fifty. `closedSince` adds the runs closed at or after it, so a run that closed after it left the
// newest fifty still gets its end. include=open is sent with it: a Control Plane that does not know
// closed_since still answers the open runs.
export const memoQueueDeliveries = (categoryId: string, openToo = false, closedSince = ""): Promise<unknown> => {
  const q = closedSince ? `?include=open&closed_since=${encodeURIComponent(closedSince)}` : openToo ? "?include=open" : "";
  return api(`api/memo-queues/${encodeURIComponent(categoryId)}/deliveries${q}`);
};
// The tidy runs of a category, newest first. Raw like the other reads: readTidyRuns normalises it.
export const memoTidyRuns = (categoryId: string): Promise<unknown> =>
  api(`api/memo-queues/${encodeURIComponent(categoryId)}/tidy-runs`);
// Puts a tidy run back, all or none. 409 memo_tidy_not_undoable names the messages in the way.
export const memoTidyUndo = (runId: string): Promise<MemoWriteResult> =>
  apiJSON(`api/memo-tidy-runs/${encodeURIComponent(runId)}/undo`, "POST", {});

// --- assistant one-shot ask (docs/log/21 memo tidy-up) ---
// Stateless advisory turn (tools off) used to tidy up + auto-categorize memos. The
// assistant is asked to return JSON; the caller parses and previews before applying.
export const askAssistant = (
  prompt: string,
  assistant?: string,
): Promise<{ assistant?: string; reply?: string; error?: ApiError }> =>
  apiHeld("api/chat/ask", "POST", { prompt, assistant });

// Fleet session graph (ADR 0096 decision 7): the one Agent read, CP-allowlisted. `since`/
// `until` are unix millis (the DTO's own units — never the ledger's RFC3339, which never
// reaches the browser). Errors resolve as { error } like every other api() call rather than
// throwing, so the view's retry loop (useRetryLoad) sees a normal transient/terminal result.
export const fetchFleetGraph = (since: number, until: number): Promise<FleetGraphPage | { error: ApiError }> =>
  api(`api/fleet-graph?since=${since}&until=${until}`);

// Build the terminal WebSocket URL for a session under the current mount, with
// the tenant carried as a query param (headers aren't available on WS).
export function wsURL(session: string, autoReconnect = false): URL {
  const u = new URL(rel("ws/terminal"));
  u.protocol = location.protocol === "https:" ? "wss:" : "ws:";
  u.search =
    `?session=${encodeURIComponent(session)}` +
    // Ask for a control-mode attach (see onControl in terminal/term.ts). An Agent that does not
    // know the parameter ignores it.
    "&tty=control" +
    (selectedTenant ? `&tenant=${encodeURIComponent(selectedTenant)}` : "") +
    // Marks a reconnect the Console made on its own, so the Control Plane does not read
    // the new socket as a human arriving (idle-stop presence). Advisory; omitted on a
    // first attach.
    (autoReconnect ? "&reconnect=1" : "");
  return u;
}

/** sessionPeerSend delivers a peer message to a RUNNING session as `from` does with
 *  send_to_peer_session. The Agent builds the envelope, applies the peer rate limit and queues
 *  the message while the target waits on its user, so `queued` is a success: it arrives once
 *  that turn ends. Resuming a stopped target is the caller's job (see features/mirror/reviewAgain.ts). */
export async function sessionPeerSend(
  to: string,
  from: string,
  intent: "request" | "question" | "answer" | "notice",
  message: string,
): Promise<{ ok: boolean; queued?: boolean; message?: string; code?: string }> {
  const r = await apiJSON(`api/sessions/${encodeURIComponent(to)}/input`, "POST", {
    prompt: message,
    peer_from: from,
    peer_intent: intent,
  }).catch(() => ({ error: { message: t("err.network") } }));
  const err = r?.error as ApiError | undefined;
  if (err) return { ok: false, message: errText(err) || t("err.send_failed"), code: String(err.code || "") };
  return { ok: true, queued: !!r?.queued };
}

/** sessionPlanReviewerSet links (or, with an empty `reviewer`, unlinks) the session that
 *  reviewed the plan file `path` of `planner`, on the Agent, so every device offers "Review
 *  again" (features/mirror/reviewAgain.ts). false = not stored (an old Agent has no such route,
 *  or the call failed); the caller keeps its local copy either way. */
export async function sessionPlanReviewerSet(planner: string, path: string, reviewer: string): Promise<boolean> {
  const r = await apiJSON(`api/sessions/${encodeURIComponent(planner)}/plan-reviewer`, "POST", { path, reviewer }).catch(() => null);
  return !!r && !r.error;
}

/** sessionPlanAutoSet switches the automatic re-review loop of the link `planner` + `path` on or
 *  off (#2810). `prompt` is the follow-up template (with {session} {path} {rev}) in the Console's
 *  language: the Agent runs the loop and has no catalogue of its own. `reviewer` guards against a
 *  tab that still shows a replaced reviewer. Resolves the failure code ("" = stored). */
export async function sessionPlanAutoSet(
  planner: string,
  path: string,
  reviewer: string,
  auto: { enabled: boolean; max: number; prompt: string },
): Promise<string> {
  const r = await apiJSON(`api/sessions/${encodeURIComponent(planner)}/plan-reviewer`, "POST", { path, reviewer, auto }).catch(() => null);
  if (r && !r.error) return "";
  return (r && typeof r.error === "object" ? (r.error as { code?: string }).code : "") || "failed";
}

/** sessionAlive reads whether the session is running NOW (null = the read failed). The session
 *  list lags by seconds and a held Session snapshot lags by as long as a card sits on screen. */
export async function sessionAlive(session: string): Promise<boolean | null> {
  const r = await apiJSON(`api/sessions/${encodeURIComponent(session)}/status`, "GET").catch(() => null);
  return !r || r.error ? null : !!r.alive;
}

/** sessionReady reports whether a session's agent can take input right now (alive and its
 *  composer is up). A failed read is "not ready", so polling callers simply try again. */
export async function sessionReady(session: string): Promise<boolean> {
  const r = await apiJSON(`api/sessions/${encodeURIComponent(session)}/status`, "GET").catch(() => null);
  return !!r && !r.error && !!r.alive && !!r.ready;
}
