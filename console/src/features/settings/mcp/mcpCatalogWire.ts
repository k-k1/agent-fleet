// The MCP catalog's wire (control-plane/internal/mcpcatalogsrv, ADR 0150) and the pure rules the
// catalog view, the add dialog and the definition rows share, kept apart from React so they are
// unit-tested (mcpCatalogWire.test.ts). Everything a search answers is for display: the add reads
// the Registry and mcporigin again and decides on what it reads then.
import { NAME_RE } from "./mcpWire.ts";
import type { McpServer, ProbeResult } from "./mcpWire.ts";

/** ADR 0150 decision 2's badges, as the Control Plane names them. */
export type BadgeKind = "warning" | "third-party" | "official" | "publisher-own-domain" | "operator-not-confirmed" | "not-judged";
export const BADGE_KINDS: readonly BadgeKind[] = [
  "official",
  "publisher-own-domain",
  "third-party",
  "operator-not-confirmed",
  "not-judged",
  "warning",
];

/** The tenant's policy: which badges a member may add from the catalog (decision 6). */
export type CatalogPolicy = "official" | "own-domain" | "not-warning";
export const CATALOG_POLICIES: readonly CatalogPolicy[] = ["official", "own-domain", "not-warning"];

export interface CatalogBrand {
  match: string;
  organisation?: string;
  term?: string;
  websiteDomain?: string;
  integrator?: string;
}

export interface CatalogWarningFact {
  fact: string;
  match?: string;
  organisation?: string;
  term?: string;
  domain?: string;
  status?: string;
  issuerDomain?: string;
  hostDomain?: string;
}

export interface CatalogBadge {
  kind: BadgeKind | string;
  organisation?: string;
  organisationName?: string;
  domain?: string;
  unconfirmedBy?: string;
  brand?: CatalogBrand;
  operatorDomain?: string;
  warningFacts?: CatalogWarningFact[];
  /** mcporigin's own text for people: shown as written, never parsed. */
  reasons?: string[];
}

export interface CatalogHeader {
  name: string;
  description?: string;
  isRequired: boolean;
  isSecret: boolean;
}

/** A remote as the search, the status check and the verdict re-read show it. */
export interface CheckedRemote {
  index: number;
  url: string;
  badge: CatalogBadge;
  /** When mcporigin published the verdict, and when it read the remote: never one for the other. */
  verdictAt?: string;
  readAt?: string;
  authKind?: string;
  /** The host of the issuer mcporigin observed (the published issuer is redacted). */
  issuerHost?: string;
  /** The server's page on mcporigin, only for a badge taken from it. */
  originUrl?: string;
}

/** Why a listed remote cannot be added from the catalog. */
export type NotAddable = "deleted" | "warning" | "variables" | "headers" | "policy" | "verdict-url";

export interface CatalogRemote extends CheckedRemote {
  hasVariables: boolean;
  headers?: CatalogHeader[];
  headersOmitted?: boolean;
  /** Operator not confirmed or Not judged: behind the "show all" toggle. */
  hidden: boolean;
  addable: boolean;
  notAddable?: NotAddable | string;
}

export interface CatalogEntry {
  name: string;
  version: string;
  title?: string;
  description?: string;
  websiteUrl?: string;
  status: string;
  statusMessage?: string;
  official: boolean;
  originUnavailable?: boolean;
  remotesOmitted?: number;
  remotes: CatalogRemote[];
}

/** GET api/mcp-catalog/search?q= */
export interface CatalogSearch {
  query: string;
  policy: CatalogPolicy;
  /** Read with policy; absent from an older Control Plane, which then says nothing of a default. */
  policyIsDefault?: boolean;
  fetchedAt: string;
  truncated: boolean;
  hiddenCount: number;
  entries: CatalogEntry[];
}

/** GET api/mcp-catalog: answered 404 mcp_catalog_off when the deployment has the catalog off. */
export interface CatalogInfo {
  enabled: boolean;
  policy: CatalogPolicy;
  policyIsDefault: boolean;
}

/** GET api/mcp-catalog/verdict: one remote read fresh, with its version's Registry status. */
export interface CatalogVerdict extends CatalogRemote {
  /** The registry the verdict was read from. */
  registry: string;
  status: string;
  statusMessage?: string;
}

const trimSlash = (u: string) => u.replace(/\/+$/, "");

/** Whether a verdict read by name, version and index is about the remote a definition was added
 *  from: the same registry and the same URL. Anything else is another server at those coordinates
 *  (the deployment reads another registry now, or the version's remote at that index changed). */
export function verdictIsFor(v: Pick<CatalogVerdict, "registry" | "url">, ref: Pick<CatalogRef, "registry" | "url">): boolean {
  return !!v.registry && trimSlash(v.registry) === trimSlash(ref.registry) && v.url === ref.url;
}

/** The host of an issuer URL, or "" when it is not one. */
export function issuerHostOf(issuer: string): string {
  try {
    return new URL(issuer).hostname.toLowerCase();
  } catch {
    return "";
  }
}

export interface EgressProposal {
  host: string;
  /** active (already allowed), proposed, capped (the request queue is full), invalid, error. */
  state: string;
  id?: string;
}

/** POST api/mcp-catalog/add, on success. */
export interface CatalogAddAnswer {
  server?: McpServer;
  probe?: ProbeResult;
  badge: CatalogBadge;
  egress: EgressProposal[];
  /** Stored, but the Agent's answer could not be read: read the registry again. */
  incomplete?: boolean;
}

/** A refused add: the Agent's refusals carry the connection test they ran. */
export interface CatalogAddRefusal {
  error: { code?: string; message?: string; status?: number; issuer?: string; probe?: ProbeResult };
}

export interface CatalogAddRequest {
  name: string;
  version: string;
  remoteIndex: number;
  defName: string;
  label?: string;
  headers?: Record<string, string>;
}

export type RefState = "checked" | "pending" | "other-registry" | "untracked";
export type IssuerComparison = "not-compared" | "same-host" | "different-host";
export type NewerChange = "none" | "url" | "host" | "gone";

export interface NewerVersion {
  version: string;
  status: string;
  statusMessage?: string;
  change: NewerChange | string;
  remote?: CheckedRemote;
  issuer?: IssuerComparison | string;
}

/** One definition's entry of POST api/mcp-catalog/status. */
export interface CatalogRefStatus {
  id: string;
  name: string;
  version: string;
  remoteIndex: number;
  state: RefState | string;
  statusAt?: string;
  status?: string;
  statusMessage?: string;
  checkedAt?: string;
  stale?: boolean;
  badge?: CatalogBadge;
  remote?: CheckedRemote;
  issuer?: IssuerComparison | string;
  newer?: NewerVersion;
}

export interface CatalogStatus {
  refs: CatalogRefStatus[];
}

/** GET/PUT api/admin/tenants/{slug}/mcp-catalog-policy */
export interface CatalogPolicyWire {
  tenant: string;
  policy: CatalogPolicy;
  isDefault: boolean;
  /** Whether this deployment has the catalog on. The policy can be set either way. */
  served: boolean;
}

/** What a definition added from the catalog recorded (the Agent's secrets.MCPCatalogRef). */
export interface CatalogRef {
  registry: string;
  name: string;
  version: string;
  remoteIndex: number;
  url: string;
  issuer?: string;
  noOAuth?: boolean;
  verdictAt?: string;
  addedAt?: number;
  /** An older Agent dropped the reference: the definition is neither signed in to nor used. */
  lost?: boolean;
}

/** The remotes of an entry the list shows: the hidden ones only with "show all" on. */
export const shownRemotes = (e: CatalogEntry, showAll: boolean): CatalogRemote[] =>
  showAll ? e.remotes : e.remotes.filter((r) => !r.hidden);

/** The entries the list shows: an entry whose every remote is hidden waits for "show all". An entry
 *  that lists no remote at all (they were all left out) is shown, so it can say so. */
export const shownEntries = (s: CatalogSearch, showAll: boolean): CatalogEntry[] =>
  s.entries.filter((e) => showAll || e.remotes.length === 0 || e.remotes.some((r) => !r.hidden));

/** A definition name the Agent accepts (NAME_RE), made from the catalog name and kept clear of
 *  the names already in the registry. "com.notion/mcp" becomes "notion-mcp": the reverse-DNS top
 *  label says nothing to a reader. */
export function suggestDefName(catalogName: string, taken: readonly string[]): string {
  const parts = catalogName.split(/[/.]/).filter(Boolean);
  const meaningful = parts.length > 2 && /^[a-z]{2,6}$/.test(parts[0]) ? parts.slice(1) : parts;
  let base = meaningful
    .join("-")
    .replace(/[^a-zA-Z0-9_-]+/g, "-")
    .replace(/-{2,}/g, "-")
    .replace(/^[-_]+|[-_]+$/g, "");
  if (!base || !/^[a-zA-Z0-9]/.test(base)) base = "mcp" + (base ? "-" + base : "");
  base = base.slice(0, 44).replace(/[-_]+$/, "");
  const used = new Set(taken.map((n) => n.toLowerCase()));
  if (!used.has(base.toLowerCase()) && NAME_RE.test(base)) return base;
  for (let i = 2; i < 1000; i++) {
    const c = `${base}-${i}`;
    if (!used.has(c.toLowerCase()) && NAME_RE.test(c)) return c;
  }
  return base;
}

/** The header values an add sends: the declared names only, each trimmed. A required header left
 *  empty is reported, so the dialog says which before anything is sent. */
//
// The names are the Registry's, so they are data: a Map holds what was typed, and the answer is built
// with Object.fromEntries, so a name like "constructor" or "__proto__" is an own property like any
// other instead of an inherited one.
export function headerValues(
  declared: readonly CatalogHeader[],
  typed: ReadonlyMap<string, string>,
): { headers: Record<string, string>; missing: string[] } {
  const sent: [string, string][] = [];
  const missing: string[] = [];
  for (const h of declared) {
    const v = (typed.get(h.name) ?? "").trim();
    if (v) sent.push([h.name, v]);
    else if (h.isRequired) missing.push(h.name);
  }
  return { headers: Object.fromEntries(sent), missing };
}

/** x with every sent header value replaced by "***", in every string it holds. The Agent already
 *  withholds a server's own text when header values were sent; this keeps the Console from showing
 *  one should an answer still carry it. */
export function maskValues<T>(x: T, values: readonly string[]): T {
  const vs = values.filter((v) => v !== "");
  if (vs.length === 0) return x;
  const walk = (v: unknown): unknown => {
    if (typeof v === "string") return vs.reduce((s, sec) => s.split(sec).join("***"), v);
    if (Array.isArray(v)) return v.map(walk);
    if (v && typeof v === "object") return Object.fromEntries(Object.entries(v).map(([k, e]) => [k, walk(e)]));
    return v;
  };
  return walk(x) as T;
}

/** The probe a refused add carries, when the refusal came from the Agent's connection test. */
export const refusalProbe = (r: CatalogAddRefusal): ProbeResult | undefined => {
  const p = r.error?.probe;
  return p && typeof p === "object" ? p : undefined;
};

/** A row's catalog notices, in the order they are shown, most pressing first. Each is a key of the
 *  mcp.catalog_note_* family with its parameters; the row words them. */
export type CatalogNote =
  | { kind: "lost" }
  | { kind: "deleted"; message?: string }
  | { kind: "missing" }
  | { kind: "issuer-differs" }
  | { kind: "stale"; since?: string }
  | { kind: "newer"; version: string; change: string; issuer?: string; badge?: CatalogBadge }
  | { kind: "pending" }
  | { kind: "untracked" }
  | { kind: "other-registry" };

export function catalogNotes(ref: CatalogRef | undefined, st: CatalogRefStatus | undefined): CatalogNote[] {
  if (!ref) return [];
  if (ref.lost) return [{ kind: "lost" }];
  if (!st) return [];
  const out: CatalogNote[] = [];
  switch (st.state) {
    case "pending":
      out.push({ kind: "pending" });
      break;
    case "untracked":
      out.push({ kind: "untracked" });
      return out;
    case "other-registry":
      out.push({ kind: "other-registry" });
      return out;
  }
  if (st.status === "deleted") out.push({ kind: "deleted", message: st.statusMessage });
  else if (st.status === "missing") out.push({ kind: "missing" });
  if (st.issuer === "different-host") out.push({ kind: "issuer-differs" });
  if (st.stale) out.push({ kind: "stale", since: st.checkedAt });
  if (st.newer) out.push({ kind: "newer", version: st.newer.version, change: st.newer.change, issuer: st.newer.issuer, badge: st.newer.remote?.badge });
  return out;
}

/** The ids the status route is asked about: the member's own definitions with a reference. */
export const catalogServers = (servers: readonly McpServer[]): McpServer[] =>
  servers.filter((s) => s.origin === "user" && !!s.catalogRef);

/** The catalog definitions the daily check follows: a lost reference is no longer checked. */
export const checkedCatalogServers = (servers: readonly McpServer[]): McpServer[] =>
  catalogServers(servers).filter((s) => !s.catalogRef?.lost);

// --- Tenant distribution (ADR 0150 decisions 5 and 6) ------------------------------------------

/** How the issuer the connection test selected compares with what mcporigin observed. */
export interface IssuerCheck {
  comparison: IssuerComparison | string;
  observedIssuer?: string;
  observedAt?: string;
}

/** POST api/admin/tenants/{slug}/mcp-catalog/distribute. A new definition takes defName and
 *  targets; an adoption takes adoptId and nothing of the definition's own. */
export interface DistributeRequest {
  name: string;
  version: string;
  remoteIndex: number;
  defName?: string;
  label?: string;
  targets?: { assistant: boolean; session: boolean };
  adoptId?: string;
  confirm?: string;
}

export interface DistributedServer {
  id: string;
  name: string;
  revision: number;
  url: string;
  auth?: string;
  catalogRef: CatalogRef;
}

export interface DistributeAnswer {
  server: DistributedServer;
  probe?: ProbeResult;
  issuerCheck?: IssuerCheck;
  badge?: CatalogBadge;
  adopted?: boolean;
  egress?: EgressProposal[];
}

/** A refusal of the distribution or the issuer confirmation. The 409 mcp_catalog_confirm also
 *  carries what the confirmation is about: the reference it writes, as read and tested for it, and
 *  for an adoption or an issuer confirmation the pin now. */
export interface CatalogConfirmRefusal {
  error: { code?: string; message?: string; probe?: ProbeResult };
  confirm?: { badge: string; reason: string; token: string };
  badge?: CatalogBadge;
  issuer?: string;
  target?: CatalogRef;
  pinned?: CatalogRef;
  issuerCheck?: IssuerCheck;
  probe?: ProbeResult;
}

/** The answer of POST api/admin/tenants/{slug}/mcp-servers/{id}/catalog-issuer. */
export interface IssuerConfirmAnswer {
  server: DistributedServer;
  probe?: ProbeResult;
  badge?: CatalogBadge;
  issuerCheck?: IssuerCheck;
}

/** Why an administrator cannot distribute a remote, or null when they may try: anything the
 *  Registry still offers, a Warning included (decision 6), except a deleted version, a verdict
 *  about another URL (the distribution refuses it), and what a tenant definition cannot carry (URL
 *  variables, declared or omitted headers). Read from the remote's own fields, not only from
 *  notAddable: that names the member's first reason, and a Warning or the policy can hide the
 *  administrator's. The Control Plane decides again on fresh reads. */
export type DistributeBlocker = "deleted" | "verdict-url" | "variables" | "headers";
export function distributeBlocker(
  e: Pick<CatalogEntry, "status">,
  r: Pick<CatalogRemote, "hasVariables" | "headers" | "headersOmitted" | "notAddable">,
): DistributeBlocker | null {
  if (e.status === "deleted" || r.notAddable === "deleted") return "deleted";
  if (r.notAddable === "verdict-url") return "verdict-url";
  if (r.hasVariables || r.notAddable === "variables") return "variables";
  if ((r.headers && r.headers.length > 0) || r.headersOmitted || r.notAddable === "headers") return "headers";
  return null;
}

export const distributable = (
  e: Pick<CatalogEntry, "status">,
  r: Pick<CatalogRemote, "hasVariables" | "headers" | "headersOmitted" | "notAddable">,
): boolean => distributeBlocker(e, r) === null;

/** One part of a confirmation's reason, as the Console words it. */
export type ReasonPart =
  | { kind: "badge"; badge: string }
  | { kind: "warning"; facts: string[] }
  | { kind: "issuer-host" }
  | { kind: "issuer-moved" };

/** The parts of a confirmation's reason (distribute.go confirmationFor): the badge that asks for
 *  it, a Warning's failed facts, an issuer on another host than mcporigin observed, and an issuer
 *  that moves. The issuers themselves are shown from the target and the pin, not from the reason,
 *  which names them only by host and hash. */
export function reasonParts(reason: string): ReasonPart[] {
  const out: ReasonPart[] = [];
  for (const p of reason.split(";")) {
    if (!p) continue;
    if (p.startsWith("warning:")) out.push({ kind: "warning", facts: p.slice("warning:".length).split(",").filter(Boolean) });
    else if (p.startsWith("issuer-host:")) out.push({ kind: "issuer-host" });
    else if (p.startsWith("issuer-moved:")) out.push({ kind: "issuer-moved" });
    else out.push({ kind: "badge", badge: p });
  }
  return out;
}

/** The status entries of the tenant's pinned definitions, by definition id. */
export function statusById(st: CatalogStatus | null | undefined): Map<string, CatalogRefStatus> {
  return new Map((st?.refs ?? []).map((r) => [r.id, r]));
}

/** The status read for a definition, only while it is about the pin the row holds now: after an
 *  adoption (here or elsewhere) the last read is about another version until it is read again, and
 *  an action from it would target the wrong one. */
export function statusForPin(
  st: CatalogRefStatus | undefined,
  ref: Pick<CatalogRef, "name" | "version" | "remoteIndex"> | undefined,
): CatalogRefStatus | undefined {
  if (!st || !ref) return undefined;
  return st.name === ref.name && st.version === ref.version && st.remoteIndex === ref.remoteIndex ? st : undefined;
}

/** The newer version an administrator can adopt: not deleted, and still with a remote at the
 *  pinned index (a version that dropped it is answered change "gone" with no remote, and the
 *  adoption would be refused). */
export function adoptable(st: CatalogRefStatus | undefined): NewerVersion | undefined {
  const n = st?.newer;
  return n && n.status !== "deleted" && n.remote ? n : undefined;
}
