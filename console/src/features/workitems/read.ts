import { matchesSearchText, type SearchTerm } from "../../lib/searchQuery.ts";
// Work item inbox — pure read helpers (docs/log/80 / ADR 0061).
//
// Kept free of React and of the API client so the parts that decide what the rail says
// (state tone, "last fetched", the seeded first prompt, the branch name) are testable on
// their own — they are the feature, the section is just their frame.
import { knownRole, sameWorkItem } from "../sessions/sessionLinks.ts";
import type { Session, SessionWorkLink, SessionWorkLinkRole } from "../../types/session.ts";
import type { ApiError } from "../../core/api/client.ts";
import type { Repo } from "../repos/store.ts";
import { t } from "../../lib/i18n/index.ts";
import { fmtDateTime } from "../../lib/intl.ts";
import { normalizeHex } from "./labelColor.ts";
import { forgePageBase, forgeRepoPage, isForgeProvider, reposOfForgeItem, workItemKeyId, workItemPageURL } from "./pageUrl.ts";

/** How each provider is written for a person. */
export const PROVIDER_NAMES: Record<string, string> = {
  github: "GitHub",
  bitbucket: "Bitbucket",
  jira: "Jira",
  gitlab: "GitLab",
  gitea: "Gitea / Forgejo",
};

export interface WorkItem {
  id: string;
  queryId: string;
  provider: string;
  /** "issue" | "pr" */
  kind: string;
  /** "owner/name#45" (GitHub, Bitbucket), "PROJ-123" (Jira), or a forge's with its host:
   * "host/path#45", "host/path!45" for a GitLab merge request. */
  key: string;
  title: string;
  /** Normalised across providers: open / in_progress / in_review / done / other. */
  state: string;
  url: string;
  assignee: string;
  labels: string[];
  /** Label name → the tracker's colour as "rrggbb". Only GitHub has them; a label missing here
   * is drawn in a colour derived from its name. */
  labelColors: Record<string, string>;
  /** "owner/name" when the provider has one — seeds the launch target. A forge's carries its host
   * and is never matched against folder names (launchRepoFor). */
  repo: string;
  updatedAt: string;
  /** Comment count from the provider's list response (GitHub, Bitbucket). null = unknown: Jira, an
   * older CP or Agent, a row cached before the count existed. Not the same as a known 0. */
  commentCount?: number | null;
  /** CI of an open pull request's head commit (#1113). An empty state is "not read or none ran":
   * issues, closed pull requests, Jira and Bitbucket rows, an older CP or Agent. */
  checks: WorkItemChecks;
  /** "clean" | "conflict" | "unknown" for an open GitHub pull request, "" when not read. */
  mergeable: string;
  /** The tracker's own issue type (GitHub's issue type, Jira's issuetype); "" or absent when the
   * tracker has none or an older CP or Agent sent the row. The branch-name resolver maps it to a
   * kind before the labels (ADR 0103 decision 4). */
  type?: string;
  /** The Agent's word that this row's connection may post the report-back comment. Only Bitbucket
   * rows depend on it (the scope is recorded per connection, #2709); absent or false when the
   * scope is unknown or an older CP or Agent sent the row. */
  canComment?: boolean;
  /** When the list refresh that wrote the row finished; absent on a tracker search result. */
  fetchedAt?: string;
  /** When the provider was asked for `state`, `checks` and `mergeable` (RFC3339); absent on a row
   * cached before the stamps existed. A pull request panel's live read moves them apart. */
  observedAt?: string;
  checksAt?: string;
  mergeableAt?: string;
}

export interface WorkItemQuery {
  id: string;
  provider: string;
  label: string;
  query: string;
  repoHint: string;
  enabled: boolean;
  position: number;
  fetchedAt: string;
  lastError: string;
  /** Whether the last fetch left matches out (#1095): 0 = the rail has them all, >0 = the
   * tracker's count of matches, -1 = rows were left out but the tracker gave no count. */
  matchTotal: number;
}

/** How saving a query came out. "unknown": it may be saved all the same, so sending it again can
 * save it twice; the list says which. */
export type QuerySaveOutcome = { outcome: "saved"; id: string } | { outcome: "refused" | "unknown"; error?: ApiError | string };

/** Reads the answer to a new query. Something between the browser and the Control Plane can answer
 * in its place after the query was saved, with any JSON, so success is a 2xx with the saved row and
 * a refusal is a 4xx; anything else is unknown (commentOutcome reads a comment's the same way). */
export function querySaveOutcome(status: number, res: unknown): QuerySaveOutcome {
  const { error, id, query } = (res ?? {}) as { error?: ApiError | string; id?: unknown; query?: unknown };
  if (status >= 200 && status < 300 && !error && id && typeof id === "string" && typeof query === "string") return { outcome: "saved", id };
  return { outcome: status >= 400 && status < 500 ? "refused" : "unknown", error };
}

export interface WorkItemSessionRef {
  id: string;
  provider: string;
  itemKey: string;
  sessionName: string;
  repo: string;
  branch: string;
  createdAt: string;
  /** How the session relates to the item (#3134). Absent on a ledger row: a launch. */
  role?: SessionWorkLinkRole;
  /** Last state seen when the item is a pull request (#3166). */
  state?: SessionWorkLink["state"];
  /** The server of a GitLab or Gitea / Forgejo item (forgePageBase), from the link's page or the
   * ledger row's. Absent when neither says. */
  server?: string;
  /** The item's page on a ledger row, for a GitLab or Gitea / Forgejo item only. */
  itemUrl?: string;
}

export interface WorkItemPayload {
  items: WorkItem[];
  queries: WorkItemQuery[];
  sessions: WorkItemSessionRef[];
  /** Oldest enabled query's fetch stamp — the honest one to show (see the CP side). */
  fetchedAt: string;
  running: boolean;
}

const EMPTY: WorkItemPayload = { items: [], queries: [], sessions: [], fetchedAt: "", running: false };

/** Adopt one GET /api/work-items-shaped body. A CP error (or any non-object) becomes
 * `null` rather than an empty payload: "the fetch failed" and "there are no tickets"
 * must not look the same in the rail. */
export function readWorkItems(res: unknown): { payload: WorkItemPayload | null; error?: ApiError | string } {
  if (!res || typeof res !== "object") return { payload: null };
  const d = res as Partial<WorkItemPayload> & { error?: ApiError | string };
  if (d.error) return { payload: null, error: d.error };
  if (!Array.isArray(d.items) || !Array.isArray(d.queries)) return { payload: null };
  return {
    payload: {
      ...EMPTY,
      ...d,
      items: (d.items as unknown[]).map(normalizeItem),
      // An older CP sends no matchTotal; "nothing left out" is what it used to mean.
      queries: (d.queries as WorkItemQuery[]).map((q) => ({ ...q, matchTotal: typeof q.matchTotal === "number" ? q.matchTotal : 0 })),
      sessions: Array.isArray(d.sessions) ? (d.sessions as WorkItemSessionRef[]).map(withServer) : [],
      fetchedAt: typeof d.fetchedAt === "string" ? d.fetchedAt : "",
      running: !!d.running,
    },
  };
}

/** A ledger row with the server its page names. */
function withServer(s: WorkItemSessionRef): WorkItemSessionRef {
  const server = typeof s?.itemUrl === "string" ? forgePageBase(s.provider, s.itemKey, s.itemUrl) : "";
  return server ? { ...s, server } : s;
}

const str = (v: unknown): string => (typeof v === "string" ? v : "");
const num = (v: unknown): number => (typeof v === "number" && Number.isFinite(v) ? v : 0);

/** Keep only well-formed "rrggbb" entries. An older CP or Agent sends no map at all, and the
 * colour lands in an inline style, so nothing unchecked gets through. */
function readLabelColors(v: unknown): Record<string, string> {
  const out: Record<string, string> = {};
  if (!v || typeof v !== "object" || Array.isArray(v)) return out;
  for (const [name, hex] of Object.entries(v as Record<string, unknown>)) {
    const h = normalizeHex(hex);
    if (h) out[name] = h;
  }
  return out;
}

/** Make one row safe to render.
 *
 * This exists because of a real white screen: Go marshals a nil slice as JSON `null`,
 * the CP's DTO did that for a ticket with no labels, and `item.labels.slice(0, 2)` in the
 * row took the WHOLE Console down — there is no error boundary, so one null field is not
 * a broken section, it is a blank app. The producers were fixed too; this is the boundary
 * that makes the rail survive the next one (including an older CP still sending null). */
function normalizeItem(raw: unknown): WorkItem {
  const r = (raw || {}) as Partial<WorkItem> & Record<string, unknown>;
  const provider = str(r.provider);
  const key = str(r.key);
  return {
    id: str(r.id),
    queryId: str(r.queryId),
    provider,
    kind: str(r.kind),
    key,
    title: str(r.title),
    state: str(r.state),
    // "" = no link anywhere: the URL is not this item's page (pageUrl.ts).
    url: workItemPageURL(provider, key, str(r.url)),
    assignee: str(r.assignee),
    type: str(r.type),
    labels: Array.isArray(r.labels) ? r.labels.filter((l): l is string => typeof l === "string") : [],
    labelColors: readLabelColors(r.labelColors),
    repo: str(r.repo),
    updatedAt: str(r.updatedAt),
    commentCount: typeof r.commentCount === "number" && r.commentCount >= 0 ? r.commentCount : null,
    checks: readChecks(r.checks),
    mergeable: oneOf(r.mergeable, MERGEABLE),
    // Strictly `true`: anything else (absent, null, "true") reads as "not granted".
    canComment: r.canComment === true,
    fetchedAt: str(r.fetchedAt),
    observedAt: str(r.observedAt),
    checksAt: str(r.checksAt),
    mergeableAt: str(r.mergeableAt),
  };
}

const CHECK_STATES = ["success", "failure", "pending"] as const;
const STATE_REASONS = ["completed", "not_planned"] as const;
const MERGEABLE = ["clean", "conflict", "unknown"] as const;

/** The value when it is one of `known`, else "". Both of these pick a class name and an icon, so
 * a value this Console does not know draws nothing rather than something wrong. */
function oneOf(v: unknown, known: readonly string[]): string {
  return typeof v === "string" && known.includes(v) ? v : "";
}

function readChecks(v: unknown): WorkItemChecks {
  const c = (v && typeof v === "object" ? v : {}) as Record<string, unknown>;
  const awaiting = num(c.awaitingApproval);
  return {
    state: oneOf(c.state, CHECK_STATES),
    total: num(c.total),
    failed: num(c.failed),
    pending: num(c.pending),
    ...(awaiting > 0 ? { awaitingApproval: awaiting } : {}),
  };
}

/** One reviewer's standing on a pull request. `state` is "approved", "changes_requested" or
 * "pending" (asked, has not answered). */
export interface WorkItemReview {
  name: string;
  state: string;
}

/** The head commit's checks folded into one line. `state` is "" when the provider reported no
 * checks at all — which must never render as green (docs/log/80 §80.24). */
export interface WorkItemChecks {
  state: string;
  total: number;
  failed: number;
  pending: number;
  /** How many of `pending` are workflows held until a maintainer approves them (GitHub only). */
  awaitingApproval?: number;
}

export const BITBUCKET_MERGE_BLOCKER_LABELS = {
  maximum_commits_behind: "wi.bb_merge_commits_behind",
  minimum_approvals: "wi.bb_merge_approvals",
  minimum_successful_builds: "wi.bb_merge_builds",
  resolved_tasks: "wi.bb_merge_tasks",
  permission: "wi.bb_merge_permission",
  custom: "wi.bb_merge_custom",
} as const;

interface BitbucketMergeBlocker {
  key: string;
  kind: keyof typeof BITBUCKET_MERGE_BLOCKER_LABELS;
  name: string;
  message: string;
}

function readBitbucketMergeBlockers(raw: unknown): BitbucketMergeBlocker[] {
  if (!Array.isArray(raw)) return [];
  const result = new Map<string, BitbucketMergeBlocker>();
  for (const entry of raw) {
    const kind = str(entry?.kind) as BitbucketMergeBlocker["kind"];
    if (!Object.hasOwn(BITBUCKET_MERGE_BLOCKER_LABELS, kind)) continue;
    const name = kind === "custom" ? str(entry.name).trim() : "";
    const message = kind === "custom" ? str(entry.message).trim() : "";
    if (kind === "custom" && !name && !message) continue;
    const key = JSON.stringify([kind, name, message]);
    result.set(key, { key, kind, name, message });
  }
  return [...result.values()];
}

/** A pull request read live, when its panel was opened (docs/log/80 §80.24). The CP writes the
 * fields its cached rows also hold (title, state, labels, CI, mergeability) into those rows
 * (#5501); the rest is rendered and dropped. */
export interface WorkItemDetail {
  provider: string;
  key: string;
  kind: string;
  title: string;
  state: string;
  url: string;
  author: string;
  assignee: string;
  /** The tracker's own issue type ("Epic", "Bug", ...); "" when unknown, for a pull request, or from an older Agent. */
  type: string;
  labels: string[];
  labelColors: Record<string, string>;
  repo: string;
  updatedAt: string;
  draft: boolean;
  merged: boolean;
  /** An issue's close reason: "completed" | "not_planned" | "" (open, a pull request, unknown). */
  stateReason: string;
  /** Every assignee of an issue; `assignee` stays the first, as on the rail rows. */
  assignees: string[];
  /** "clean" | "conflict" | "unknown" — GitHub answers null while it is still computing. */
  mergeable: string;
  baseBranch: string;
  headBranch: string;
  /** GitLab and Gitea / Forgejo: the ref the item's own repository keeps the head commit under, set
   * only when the source branch is no branch of that repository (a fork's, a deleted one). */
  headRef: string;
  additions: number;
  deletions: number;
  changedFiles: number;
  comments: number;
  reviews: WorkItemReview[];
  checks: WorkItemChecks;
  /** A source of `checks` was not read in full, so it can be missing workflows or a failure. */
  checksPartial?: true;
  /** Set by `keepChecksOverPartial`: a partial re-read, so `checks` may be out of date. */
  checksKept?: true;
  /** The head commit this read was drawn from — what a merge sends back so that a pull request
   * that moved since is refused. "" outside a GitHub pull request or from an older Agent. */
  headSha: string;
  /** GitHub's mergeable_state or Bitbucket's verdict in the same vocabulary. */
  mergeableState: string;
  mergeBlockers: BitbucketMergeBlocker[];
  /** The merge methods the repository (GitHub) or the destination branch (Bitbucket) allows. */
  mergeMethods: string[];
  /** The method the dialog starts on ("" when none is allowed). */
  defaultMergeMethod: string;
  /** The Agent's word that this connection is known to be able to merge here (push access, and a
   * classic token's `repo` scope). Absent or false — including every token that reports no
   * scopes — means no Merge button is drawn. */
  canMerge: boolean;
  /** GitLab and Gitea / Forgejo only: the Agent's word that the connection's token holds the scope
   * a comment needs. Absent or false (an unreadable scope, an older Agent) offers no comment. */
  canComment: boolean;
  /** Bitbucket only: the pull request's own "close source branch" setting, the checkbox's start. */
  closeSourceBranch: boolean;
}

/** Adopt one detail response. Every field is normalised for the same reason `normalizeItem`
 * exists: this crosses two service boundaries (Agent → CP → here), the two sides ship as
 * separate images, and one `null` where an array was expected blanks the whole Console. */
export function readWorkItemDetail(res: unknown): { detail: WorkItemDetail | null; error?: ApiError | string } {
  if (!res || typeof res !== "object") return { detail: null };
  const d = res as Record<string, unknown> & { error?: ApiError | string };
  if (d.error) return { detail: null, error: d.error };
  if (!d.key && !d.url) return { detail: null };
  return {
    detail: {
      provider: str(d.provider),
      key: str(d.key),
      kind: str(d.kind) || "pr",
      title: str(d.title),
      state: str(d.state),
      url: workItemPageURL(str(d.provider), str(d.key), str(d.url)),
      author: str(d.author),
      assignee: str(d.assignee),
      type: str(d.type),
      labels: Array.isArray(d.labels) ? d.labels.filter((l): l is string => typeof l === "string") : [],
      labelColors: readLabelColors(d.labelColors),
      repo: str(d.repo),
      updatedAt: str(d.updatedAt),
      draft: !!d.draft,
      merged: !!d.merged,
      stateReason: oneOf(d.stateReason, STATE_REASONS),
      assignees: Array.isArray(d.assignees) ? d.assignees.filter((a): a is string => typeof a === "string" && a !== "") : [],
      mergeable: str(d.mergeable) || "unknown",
      baseBranch: str(d.baseBranch),
      headBranch: str(d.headBranch),
      headRef: str(d.headRef),
      additions: num(d.additions),
      deletions: num(d.deletions),
      changedFiles: num(d.changedFiles),
      comments: num(d.comments),
      reviews: Array.isArray(d.reviews)
        ? (d.reviews as unknown[])
            .map((r) => ({ name: str((r as Record<string, unknown>)?.name), state: str((r as Record<string, unknown>)?.state) }))
            .filter((r) => r.name)
        : [],
      checks: readChecks(d.checks),
      // `checksRead` false covers the read that got no check runs at all.
      ...(d.checksPartial === true || d.checksRead === false ? { checksPartial: true as const } : {}),
      headSha: str(d.headSha),
      mergeableState: str(d.mergeableState),
      mergeBlockers: d.provider === "bitbucket" ? readBitbucketMergeBlockers(d.mergeBlockers) : [],
      mergeMethods: Array.isArray(d.mergeMethods)
        ? d.mergeMethods.filter((m): m is string => typeof m === "string" && MERGE_METHODS.includes(m))
        : [],
      defaultMergeMethod: oneOf(d.defaultMergeMethod, MERGE_METHODS),
      // Only a literal true: a truthy string from a confused proxy must not draw a button.
      canMerge: d.canMerge === true,
      canComment: d.canComment === true,
      closeSourceBranch: d.closeSourceBranch === true,
    },
  };
}

export interface MergeResult {
  ok: boolean;
  /** The Agent's error code ("head_changed", "not_mergeable", "workspace_stopped", ...). */
  code: string;
  /** The provider's or CP's own wording, for the failure line. */
  message: string;
}

/** Adopt one POST /api/work-items/merge body. Only a literal `merged: true` is a success: any
 * other 200 would be reported as a merge that did not happen. */
export function readMergeResult(res: unknown): MergeResult {
  const d = (res && typeof res === "object" ? res : {}) as Record<string, unknown> & { error?: ApiError | string };
  if (d.merged === true && !d.error) return { ok: true, code: "", message: "" };
  const e = d.error;
  const code = e && typeof e === "object" && typeof e.code === "string" ? e.code : "";
  const message = e && typeof e === "object" ? (typeof e.message === "string" ? e.message : "") : typeof e === "string" ? e : "";
  return { ok: false, code, message };
}

// The Agent's own 5xx answers that say nothing was merged (a lost merge is "merge_unknown").
const REFUSED_5XX = ["provider_error", "store_failed"];

/** The body of a GitLab or Gitea / Forgejo merge for readMergeResult, replaced by "merge_unknown"
 * when something on the way answered instead of the Agent: the merge may have been made, and "could
 * not merge" would invite a second one. */
export function forgeMergeAnswer(status: number, res: unknown): unknown {
  const { ok, code } = readMergeResult(res);
  const accepted = ok || code === "merge_pending";
  const known =
    status >= 200 && status < 300
      ? accepted
      : !accepted && ((status >= 400 && status < 500) || (status >= 500 && REFUSED_5XX.includes(code)));
  return known ? res : { error: { code: "merge_unknown", message: "" } };
}

/** GitHub's three methods, then Bitbucket Cloud's six strategies ("squash" is shared). GitLab and
 * Gitea / Forgejo answer in the same words. */
export const MERGE_METHODS: readonly string[] = [
  "merge", "squash", "rebase",
  "merge_commit", "fast_forward", "squash_fast_forward", "rebase_fast_forward", "rebase_merge",
];

/** `mergeable_state` values GitHub accepts a merge for, and that are also green: `unstable` (a
 * non-required check is failing) would be accepted too but is deliberately not offered. */
const MERGEABLE_STATES = ["clean", "has_hooks"];

/** The trackers whose pull / merge requests are merged from the panel: every one that has them. */
export const MERGE_PROVIDERS: readonly string[] = ["github", "bitbucket", "gitlab", "gitea"];

export interface MergeGate {
  /** Draw the Merge button at all. False for issues, a merged or closed pull request, a
   * connection that cannot merge, and an Agent that sent no merge facts. */
  show: boolean;
  /** Press allowed. Only when the provider says the merge would succeed. */
  enabled: boolean;
  /** i18n key of the reason shown next to a disabled button ("" when enabled). */
  whyKey: MergeWhyKey | "";
  /** The reason is worded from a CI line that came from a partial read (see `checksPartial`), so
   * it may be out of date. GitHub's own verdict in the same sentence is not. */
  whyMayBeStale?: true;
}

export type MergeWhyKey =
  | "wi.merge_why_draft"
  | "wi.merge_why_blocked"
  | "wi.merge_why_behind"
  | "wi.merge_why_dirty"
  | "wi.merge_why_unstable"
  | "wi.merge_why_pending"
  | "wi.merge_why_approval"
  | "wi.merge_why_unknown"
  | "wi.merge_why_other";

const MERGE_WHY: Record<string, MergeWhyKey> = {
  blocked: "wi.merge_why_blocked",
  behind: "wi.merge_why_behind",
  dirty: "wi.merge_why_dirty",
  unknown: "wi.merge_why_unknown",
  "": "wi.merge_why_unknown",
};

/** Whether, and how, the detail modal offers Merge. Pure so the rule is tested on its own: the
 * button is a write against the tracker, and "when in doubt, do not draw it" is the whole policy. */
export function mergeGate(d: WorkItemDetail | null): MergeGate {
  const none: MergeGate = { show: false, enabled: false, whyKey: "" };
  if (!d || !MERGE_PROVIDERS.includes(d.provider) || d.kind !== "pr") return none;
  if (d.merged || d.state === "done") return none;
  if (!d.canMerge || !d.headSha || d.mergeMethods.length === 0) return none;
  if (d.draft) return { show: true, enabled: false, whyKey: "wi.merge_why_draft" };
  if (MERGEABLE_STATES.includes(d.mergeableState)) return { show: true, enabled: true, whyKey: "" };
  // `unstable` is GitHub's "head status is not success", which running checks satisfy as well as
  // failing ones. failure and pending are worded from the same `checks.state` the list row and the
  // Checks line read, so they agree. Any other state (none, success, unreadable) is GitHub's
  // verdict against our own tally, which can race; the note then says only what GitHub says
  // (merge_why_other), so it never claims a failure or contradicts a green Checks line.
  if (d.mergeableState === "unstable") {
    const whyKey: MergeWhyKey =
      d.checks.state === "failure"
        ? "wi.merge_why_unstable"
        : d.checks.state === "pending"
          ? d.checks.awaitingApproval
            ? "wi.merge_why_approval"
            : "wi.merge_why_pending"
          : "wi.merge_why_other";
    // Only these three words come from the CI line; `merge_why_other` names GitHub's verdict alone.
    return { show: true, enabled: false, whyKey, ...(d.checksPartial && whyKey !== "wi.merge_why_other" ? { whyMayBeStale: true as const } : {}) };
  }
  const whyKey = MERGE_WHY[d.mergeableState] ?? "wi.merge_why_other";
  return { show: true, enabled: false, whyKey };
}

/** Whether GitHub is still computing this pull request's mergeability, so the panel should read
 * it again by itself. GitHub answers `mergeable: null` / `mergeable_state: "unknown"` for a few
 * seconds after the base moves (another pull request merged into it) and only starts computing on
 * that read, so a panel that reads once stays on "cannot tell" until it is reopened. GitLab checks
 * the same way and says so in its state alone (its `mergeable` stays unknown for other reasons).
 * Never for Bitbucket and Gitea / Forgejo: the first never answers, the second does not tell checking
 * from a conflict, and polling them would only spend calls. */
export function mergePending(d: WorkItemDetail | null): boolean {
  if (!d || d.kind !== "pr") return false;
  if (d.merged || d.state === "done" || d.draft) return false;
  if (d.provider === "gitlab") return d.mergeableState === "unknown";
  if (d.provider !== "github") return false;
  return d.mergeable === "unknown" || d.mergeableState === "unknown";
}

/** Delays before each automatic re-read while `mergePending` holds: about 26 s in total, which
 * covers GitHub's usual few seconds with room to spare and bounds the provider calls one open
 * panel can make. After the last one the panel offers a manual re-check instead. */
export const MERGE_RECHECK_DELAYS_MS: readonly number[] = [2000, 3000, 5000, 8000, 8000];

/** Whether the head commit's checks are still running on an open pull request, so the panel
 * should read it again by itself: without that its "latest state" falls behind the watch bar
 * within a minute while CI runs. Never for a closed or merged pull request (its checks are
 * final) and never for an issue. Unlike `mergePending` this covers every provider: their pipelines
 * and statuses report a pending state that does change. */
export function checksPending(d: WorkItemDetail | null): boolean {
  if (!d || d.kind !== "pr" || !MERGE_PROVIDERS.includes(d.provider)) return false;
  if (d.merged || d.state === "done") return false;
  // The count, not the state: the state is "failure" from the first red check while others still run.
  return !!d.checksKept || d.checks.pending > 0;
}

/** What an automatic re-read puts on the panel. A partial answer can be missing the source that
 * reported held workflows, a still-running check or a failure, so it must not stand in for a line
 * that was read whole: the CI line of the same head stays as it was until a whole answer, marked,
 * and `checksPending` keeps the re-reads going. Only more failures than the line shows replace
 * it, being certain however little else answered. The two answers are never added up:
 * their counts are from different moments. A line that was itself a partial first read has
 * nothing whole to keep and takes the newer answer (still marked partial). */
export function keepChecksOverPartial(prev: WorkItemDetail | null, next: WorkItemDetail): WorkItemDetail {
  if (!prev || !next.checksPartial) return next;
  if (!next.headSha || next.headSha !== prev.headSha || next.merged || next.state === "done") return next;
  const prevWhole = prev.checksKept || (!prev.checksPartial && prev.checks.total > 0);
  if (!prevWhole) return next;
  // A partial answer's failure count is a lower bound as of its own read: more of them than the
  // line shows is certain news, whatever else the answer lacks. (Not "failures only grow": a
  // re-run can pass, which a partial answer cannot show.)
  const newRed = next.checks.failed > prev.checks.failed;
  return { ...next, checks: newRed ? next.checks : prev.checks, checksKept: true };
}

/** Delays before each automatic re-read while `checksPending` holds: 215 s in total, six reads.
 * Each read costs about 3-6 provider calls through the Agent, so one open panel spends at most
 * about 18-36 calls on a CI run; CI takes minutes, hence the longer steps than
 * `MERGE_RECHECK_DELAYS_MS`. After the last one the panel offers a manual re-check instead. */
export const CHECKS_RECHECK_DELAYS_MS: readonly number[] = [15000, 20000, 30000, 30000, 60000, 60000];

export interface WorkItemSearchResult {
  items: WorkItem[];
  /** Per-query failures, named on the rail the same way a refresh failure is. */
  errors: { queryId: string; message: string }[];
  /** Queries that could not be narrowed by the typed text (narrowWorkItemQuery, control-plane). */
  skipped: string[];
  /** How many queries were asked. At 0 an empty `items` says nothing about the tracker. */
  searched: number;
}

/** Adopt one POST /api/work-items/search body (#1095). Rows go through `normalizeItem` like the
 * rail's own: they cross the same two boundaries. */
export function readWorkItemSearch(res: unknown): { result: WorkItemSearchResult | null; error?: ApiError | string } {
  if (!res || typeof res !== "object") return { result: null };
  const d = res as Record<string, unknown> & { error?: ApiError | string };
  if (d.error) return { result: null, error: d.error };
  if (!Array.isArray(d.items)) return { result: null };
  return {
    result: {
      items: (d.items as unknown[]).map(normalizeItem),
      errors: Array.isArray(d.errors)
        ? (d.errors as unknown[]).map((e) => ({
            queryId: str((e as Record<string, unknown>)?.queryId),
            message: str((e as Record<string, unknown>)?.message),
          }))
        : [],
      skipped: Array.isArray(d.skipped) ? d.skipped.filter((x): x is string => typeof x === "string") : [],
      searched: typeof d.searched === "number" ? d.searched : 0,
    },
  };
}

/** Which rows get a live read: pull requests on the providers that have them, and every GitLab or
 * Gitea / Forgejo item. A Jira key has no pull request behind it, and a GitHub issue's cached row
 * already says everything the panel shows; a forge issue's does not, because only a live read says
 * which server answers for its host now and whether its token may comment.
 *
 * `reference` is a stand-in for an item that is not in the inbox (#1697, #1661): every provider
 * answers a single-item read for it, and only GitHub and Gitea need the Agent to work out the kind
 * (a `#N` there is an issue or a pull request; a Jira key is an issue, a Bitbucket number a PR, and
 * GitLab writes a merge request `!N`). */
export function canReadLive(item: { kind: string; provider: string }, reference = false): boolean {
  if (reference) {
    return item.provider === "github" || item.provider === "bitbucket" || item.provider === "jira" || isForgeProvider(item.provider);
  }
  return isForgeProvider(item.provider) || (item.kind === "pr" && (item.provider === "github" || item.provider === "bitbucket"));
}

/** The state a live read reports, in words that keep "merged" apart from "closed" and "closed as
 * not planned" apart from "closed as completed" — `state` alone ("done") cannot. */
export function detailStateLabel(d: Pick<WorkItemDetail, "kind" | "state" | "merged" | "draft" | "stateReason" | "provider">): string {
  if (d.kind === "pr") {
    if (d.merged) return t("wi.detail_merge_merged");
    if (d.state === "done") return t("wi.state_closed");
    if (d.draft) return t("wi.detail_merge_draft_short");
    return stateLabel(d.state);
  }
  // Neither forge records why an issue closed.
  if (d.state === "done" && isForgeProvider(d.provider)) return t("wi.state_closed");
  // Jira has no close reason, so "done" must not be dressed up as "completed".
  if (d.state === "done" && d.provider !== "jira") {
    return d.stateReason === "not_planned" ? t("wi.state_closed_not_planned") : t("wi.state_closed_completed");
  }
  return stateLabel(d.state);
}

/** The kind a launch records on the session's work item (#5062). A reference stand-in's GitHub
 * kind is a guess of "issue" until a live read answers, so from a reference only "pr" is taken. */
export function launchKind(kind: string, reference: boolean): "pull_request" | "issue" | "" {
  if (kind === "pr") return "pull_request";
  return kind === "issue" && !reference ? "issue" : "";
}

/** The glyph shared by the rail and detail title. */
export function workItemIcon({ kind, provider, state }: Pick<WorkItem, "kind" | "provider" | "state">): string {
  if (kind === "pr") return "git-pull-request";
  if (kind === "issue" && provider === "github") {
    if (state === "in_progress") return "issue-in-progress";
    if (state === "in_review") return "eye";
  }
  return "issues";
}

export type StateBadgeTone = "green" | "amber" | "blue" | "grey" | "purple" | "red";

/** The coloured state pill under the detail panel's title, in the provider's own colour language
 * so it reads at a glance:
 *   GitHub / Bitbucket pull request  open green, draft grey, merged purple, closed-unmerged red
 *                                    (Bitbucket DECLINED / SUPERSEDED included)
 *   GitHub issue                     active green, closed as completed purple, not planned grey
 *   Jira issue                       Jira's status categories: To Do grey, In Progress blue,
 *                                    Done green — Jira users read those, not GitHub's purple
 * `d` is the live read when there is one. Without it only the cached kind and state are known, so
 * a finished pull request or GitHub issue stays grey: merged / not planned cannot be told apart,
 * and a colour would claim one of them. A state no adapter recognised is grey too. */
export function stateBadge(
  item: Pick<WorkItem, "kind" | "state" | "provider">,
  d?: Pick<WorkItemDetail, "kind" | "state" | "merged" | "draft" | "stateReason" | "provider"> | null,
): { tone: StateBadgeTone; icon: string } {
  const kind = d ? d.kind : item.kind;
  const st = d ? d.state : item.state;
  const provider = d?.provider || item.provider;
  if (kind === "pr") {
    if (d?.merged) return { tone: "purple", icon: "git-merge" };
    // The closed glyph reads as "closed without merging", so a cached row keeps the plain one.
    if (st === "done") return d ? { tone: "red", icon: "git-pull-request-closed" } : { tone: "grey", icon: "git-pull-request" };
    // A draft normalises to in_progress (both adapters), so a cached in_progress row is a draft too.
    if (d?.draft || st === "in_progress") return { tone: "grey", icon: "git-pull-request-draft" };
    if (st === "open") return { tone: "green", icon: "git-pull-request" };
    return { tone: "grey", icon: "git-pull-request" };
  }
  if (provider === "jira") {
    if (st === "done") return { tone: "green", icon: "issue-closed" };
    if (st === "in_progress") return { tone: "blue", icon: "issues" };
    return { tone: "grey", icon: "issues" };
  }
  // Neither forge records why an issue closed, so a closed one claims no "completed" purple.
  if (st === "done" && isForgeProvider(provider)) return { tone: "grey", icon: "issue-closed" };
  if (st === "done") {
    // Only a live read carries the close reason; a cached row may be "not planned", so it is
    // neither purple nor the slash.
    // A live read without a reason is "completed", as detailStateLabel words it.
    if (!d) return { tone: "grey", icon: "issue-closed" };
    if (d.stateReason === "not_planned") return { tone: "grey", icon: "circle-slash" };
    return { tone: "purple", icon: "issue-closed" };
  }
  if (st === "open" || st === "in_progress" || (provider === "github" && st === "in_review")) {
    return { tone: "green", icon: workItemIcon({ kind, provider, state: st }) };
  }
  return { tone: "grey", icon: "issues" };
}

/** The reviews line: "2 approved, 1 change requested, 1 pending" as counts the caller renders.
 * Kept here so the panel does not count in JSX. */
export function reviewCounts(reviews: WorkItemReview[]): { approved: number; changes: number; pending: number } {
  const out = { approved: 0, changes: 0, pending: 0 };
  for (const r of reviews) {
    if (r.state === "approved") out.approved++;
    else if (r.state === "changes_requested") out.changes++;
    else out.pending++;
  }
  return out;
}

/** Tone for the CI line. "" (no checks reported) is muted, never green: a pull request nothing
 * ran against has not passed anything. */
export function checksTone(checks: WorkItemChecks): "ok" | "warn" | "bad" | "muted" {
  switch (checks.state) {
    case "success":
      return "ok";
    case "failure":
      return "bad";
    case "pending":
      return "warn";
    default:
      return "muted";
  }
}

/** The CI line with its counts: "failing" alone cannot say whether one job of forty is red.
 * "" when there is nothing to say. */
export function checksText(c: WorkItemChecks): string {
  const awaiting = c.awaitingApproval ?? 0;
  if (awaiting > 0 && (c.state === "failure" || c.state === "pending")) {
    // Held workflows are counted in `pending`, but nothing runs them until someone approves.
    const vars = { failed: c.failed, total: c.total, awaiting, pending: c.pending - awaiting };
    if (c.state === "failure") {
      return t(vars.pending > 0 ? "wi.detail_checks_failed_approval_pending" : "wi.detail_checks_failed_approval", vars);
    }
    return t(vars.pending > 0 ? "wi.detail_checks_approval_pending" : "wi.detail_checks_approval", vars);
  }
  switch (c.state) {
    case "failure":
      // A failure does not end the run: without the pending count the line reads as if CI had finished.
      return c.pending > 0
        ? t("wi.detail_checks_failed_running", { failed: c.failed, total: c.total, pending: c.pending })
        : t("wi.detail_checks_failed", { failed: c.failed, total: c.total });
    case "pending":
      return t("wi.detail_checks_pending", { pending: c.pending, total: c.total });
    case "success":
      return t("wi.detail_checks_ok", { total: c.total });
    default:
      return "";
  }
}

/** Rail sort: still-open work first, then most recently updated. A done row only ever
 * appears because the user's query asks for it, so it goes to the bottom rather than
 * being hidden (hiding it would silently contradict their query). */
export function sortWorkItems(items: WorkItem[]): WorkItem[] {
  const rank = (s: string) => (s === "done" ? 1 : 0);
  return [...items].sort((a, b) => {
    const r = rank(a.state) - rank(b.state);
    if (r) return r;
    return updatedMs(b) - updatedMs(a) || a.key.localeCompare(b.key);
  });
}

// Compared as times, never as strings: only some providers send a fraction of a second, and
// "07:00:00.5Z" sorts before "07:00:00Z".
const updatedMs = (item: WorkItem): number => Date.parse(item.updatedAt) || 0;

/** One row per ticket (docs/log/80 §80.20).
 *
 * Duplicate rows come from overlapping queries: saving the same JQL twice, or keeping both
 * `assignee = currentUser()` and `project = G3M`. Both are ordinary usage, and they turned a
 * 41-item list into 82 rows of the same tickets. The rail is a shelf of the user's work items,
 * not a listing of query results, so the same identifier is one row no matter how many queries
 * matched it.
 *
 * Which row survives is decided deterministically (per provider+key: still open, then most
 * recently updated, then lowest queryId). The CP's `ORDER BY updated_at DESC, item_key` leaves
 * ties unordered, so without this the winning row — and with it the repoHint used as the launch
 * target — would change from fetch to fetch. Rows with an empty key are never merged: better to
 * show something twice than to drop what may not be the same item. A GitLab or Gitea / Forgejo key
 * names its server by host only, so there the server is part of the identifier: a row left by the
 * host's previous connection must not hide the current server's item. */
export function dedupeWorkItems(items: WorkItem[]): WorkItem[] {
  const idOf = (it: WorkItem) => [it.provider, workItemKeyId(it.provider, it.key), forgePageBase(it.provider, it.key, it.url)].join("\u0000");
  const rank = (s: string) => (s === "done" ? 1 : 0);
  const best = new Map<string, number>();
  items.forEach((it, i) => {
    if (!it.key) return;
    const cur = best.get(idOf(it));
    if (cur === undefined || better(it, items[cur], rank)) best.set(idOf(it), i);
  });
  return items.filter((it, i) => !it.key || best.get(idOf(it)) === i);
}

function better(a: WorkItem, b: WorkItem, rank: (s: string) => number): boolean {
  if (rank(a.state) !== rank(b.state)) return rank(a.state) < rank(b.state);
  const newer = updatedMs(a) - updatedMs(b);
  if (newer) return newer > 0;
  return a.queryId < b.queryId;
}

/** The row count above which the one-line filter appears (docs/log/80 §80.18.4). It never
 * caps the rows drawn: the rail renders every row and scrolls.
 *
 * The payload always stays whole: the stopped rail draws the CP cache and cannot go and get
 * "more" — going would mean waking the Workspace to render a list, which ADR 0061 decision 1
 * forbids. */
export const RAIL_VISIBLE = 10;

/** Every label of a row, in the order the rail draws them: priority labels first, the rest in
 * the tracker's order.
 *
 * Never cap the count here. The row's meta line already ellipsises once at its end, and a cap
 * silently dropped any label past it, the priority label included, while the filter still matched
 * on it. Priority goes first so it survives that ellipsis. */
export function railLabels(labels: string[]): string[] {
  const isPriority = (l: string) => /^priority\b/i.test(l);
  return [...labels.filter(isPriority), ...labels.filter((l) => !isPriority(l))];
}

/** Which meta fields carry no information for a given query's rows (docs/log/80 §80.18.2).
 *
 * The bug this fixes: a Jira query of `assignee = currentUser()` put the SAME
 * `@display name` on all 41 rows — 41 second lines that say one thing, paid for by
 * ellipsising the titles. The rule is not "hide me", it is **a value every row shares is
 * not row information**; that also covers a team query where 40 rows happen to be one
 * colleague, and needs nothing from the server (the stopped rail has no idea who "me" is).
 *
 * Scoped per query: two saved queries in one rail must not cancel each other's meta out.
 * A query with a single row is left alone (one row cannot be repetitive). */
export function uniformMeta(items: WorkItem[]): Record<string, { repo: boolean; assignee: boolean }> {
  const seen: Record<string, { repo: Set<string>; assignee: Set<string>; n: number }> = {};
  for (const it of items) {
    const g = (seen[it.queryId] ||= { repo: new Set(), assignee: new Set(), n: 0 });
    g.n++;
    if (it.repo) g.repo.add(it.repo);
    if (it.assignee) g.assignee.add(it.assignee);
  }
  const out: Record<string, { repo: boolean; assignee: boolean }> = {};
  for (const [q, g] of Object.entries(seen)) {
    out[q] = { repo: g.n > 1 && g.repo.size <= 1, assignee: g.n > 1 && g.assignee.size <= 1 };
  }
  return out;
}

/** Rail filter: a substring search over what the row is ABOUT (docs/log/80 §80.18.4).
 *
 * The tracker search is a separate provider operation (#1095). This filter keeps rail order. Assignee and repo are matched
 * even when `uniformMeta` hid them from the row: what was dropped is the rendering, not
 * the data. */
export function matchWorkItem(item: WorkItem, terms: readonly SearchTerm[]): boolean {
  return matchesSearchText(terms, [item.key, item.title, item.assignee, item.repo, ...item.labels].join("\n"));
}

/** Relative "last updated" for the head line (docs/log/80 §80.18.2). Gives the sort order a
 * visible reason and makes a three-month-old ticket obvious; the absolute stamp stays in
 * the row's tooltip. Coarse on purpose — this is 4 characters at the end of a rail row,
 * not a timestamp. */
export function relTime(iso: string, now = Date.now()): string {
  if (!iso) return "";
  const ms = new Date(iso).getTime();
  if (Number.isNaN(ms)) return "";
  const sec = Math.max(0, Math.round((now - ms) / 1000));
  if (sec < 60) return t("wi.rel_now");
  const min = Math.round(sec / 60);
  if (min < 60) return t("wi.rel_min", { n: min });
  const hour = Math.round(min / 60);
  if (hour < 24) return t("wi.rel_hour", { n: hour });
  const day = Math.round(hour / 24);
  if (day < 7) return t("wi.rel_day", { n: day });
  if (day < 30) return t("wi.rel_week", { n: Math.round(day / 7) });
  if (day < 365) return t("wi.rel_month", { n: Math.round(day / 30) });
  return t("wi.rel_year", { n: Math.floor(day / 365) });
}

/** A row is "stale" once it has not moved for a day. */
const RAIL_STALE_MS = 24 * 3600_000;

/** What the row's right edge says about age — "" for anything touched today.
 *
 * Measured, not assumed (docs/log/80 §80.18.2): at the default rail width the title gets
 * ~130px and this chip takes 38px of it. Spending a quarter of the title to say "3 hours ago"
 * on the freshest rows re-commits the very sin this pass is fixing — and the list is
 * already sorted newest-first, so for the top rows the position says it. What position
 * canNOT say is "this one has been sitting for three months", so the chip appears exactly
 * there. Same rule as the meta line: shown when it carries information, gone when it does
 * not. The exact stamp stays in the tooltip either way. */
export function railWhen(iso: string, now = Date.now()): string {
  if (!iso) return "";
  const ms = new Date(iso).getTime();
  if (Number.isNaN(ms) || now - ms < RAIL_STALE_MS) return "";
  return relTime(iso, now);
}

/** Full local stamp for the row's tooltip and the detail modal — `relTime` is deliberately
 * coarse, so the exact value has to stay reachable somewhere.
 *
 * Seconds are dropped: a bare `toLocaleString()` writes "10:49:02 PM", but seconds carry no
 * meaning for a ticket's update time and the detail modal renders this as text to read, so they
 * only add digits (checked against the real rendering). */
export function fullLocal(iso: string): string {
  if (!iso) return "";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return fmtDateTime(d, {
    year: "numeric",
    month: "2-digit",
    day: "2-digit",
    hour: "2-digit",
    minute: "2-digit",
  });
}

/** Icon tone for the rail and detail title. */
export function stateTone({ kind, provider, state, merged }: Pick<WorkItem, "kind" | "provider" | "state"> & { merged?: boolean }): "ok" | "warn" | "muted" | "merged" {
  if (kind === "pr" && merged) return "merged";
  switch (state) {
    case "done":
      return "muted";
    case "in_progress":
      return kind === "issue" && provider === "github" ? "ok" : "warn";
    default:
      return "ok";
  }
}

export function stateLabel(state: string): string {
  switch (state) {
    case "done":
      return t("wi.state_done");
    case "in_progress":
      return t("wi.state_in_progress");
    case "in_review":
      return t("wi.state_in_review");
    case "open":
      return t("wi.state_open");
    default:
      return t("wi.state_other");
  }
}

/** "owner/name#45" → "#45", a GitLab merge request's "host/path!45" → "!45"; a Jira key is already
 * short and stays as-is. Rows are one line, so the repo is shown once per group rather than on every
 * key. */
export function shortKey(key: string): string {
  const i = Math.max(key.lastIndexOf("#"), key.lastIndexOf("!"));
  return i > 0 ? key.slice(i) : key;
}

/** Compact local stamp for the "last fetched" line. "" when never fetched, so the caller can say
 * "not fetched yet" instead of rendering an empty clock. */
export function shortLocal(iso: string): string {
  if (!iso) return "";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return fmtDateTime(d, { month: "2-digit", day: "2-digit", hour: "2-digit", minute: "2-digit" });
}

/** Slug for a branch name: ASCII words from the title, dashed, short. Returns "" when the
 * title is all non-ASCII (Japanese titles are the normal case here) — the caller then
 * falls back to the key alone rather than emitting a branch of empty dashes. A long title is
 * cut at the last word boundary within `max`, as the Agent's TitleSlug does, so a name never
 * ends mid-word; one word longer than `max` is cut at `max`. */
export function titleSlug(title: string, max = 32): string {
  const s = title
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-+|-+$/g, "");
  if (s.length <= max) return s;
  if (s[max] === "-") return s.slice(0, max);
  const cut = s.lastIndexOf("-", max - 1);
  return cut > 0 ? s.slice(0, cut) : s.slice(0, max);
}

/** The default branch template when the Agent has no branch-name resolver; the resolver's own
 * default is {prefix}{ref}-{slug} (ADR 0103 decision 6). `{key}` is the item key with the
 * owner/name prefix dropped (the working copy already says which repo it is) and "#" turned into
 * "issue-", a GitLab merge request's "!" into "mr-" — "#" cannot appear in a git ref. The key keeps the case it was written in:
 * G3-1234 is how the ticket, the commit message and the PR title all spell it, so
 * lower-casing it to g3-1234 only made the branch the odd one out. `{slug}` is the ASCII
 * slug of the title and is available, but NOT in the default: the key already identifies
 * the work, the title is often non-ASCII (so the slug is empty anyway), and a long
 * English title made names like feature/issue-45-empty-list-after-login-when. Add {slug}
 * in the setting if you want it. */
export const DEFAULT_BRANCH_TEMPLATE = "feature/{key}";

/** Branch name for a work item, from the user's template (docs/log/80 P2). The fallback for an
 * Agent without the branch-name resolver, which renders {key} and {slug} only.
 *
 * A template that yields something git would refuse is worse than no template, so the
 * result is sanitised: only [A-Za-z0-9._/-] survives, empty path segments collapse, and
 * an empty `{slug}` (every Japanese title) must not leave a trailing separator behind —
 * "feature/issue-45-" is not a name anyone typed on purpose. */
export function branchForItem(item: { key: string; title: string }, template?: string): string {
  const key = shortKey(item.key).replace(/^#/, "issue-").replace(/^!/, "mr-").replace(/[^A-Za-z0-9._-]+/g, "-");
  const slug = titleSlug(item.title);
  const raw = (template && template.trim() ? template.trim() : DEFAULT_BRANCH_TEMPLATE)
    .replace(/\{key\}/g, key)
    .replace(/\{slug\}/g, slug);
  return sanitizeBranch(raw) || `feature/${key}`;
}

/** The new branch a review starts on when the source branch is in another repository: named for the
 * request, since the source's own name ("main", often) is a local branch here already. `taken` are
 * branches a working copy has: nothing says one of that name is this request's. */
export function reviewBranchForItem(item: { provider: string; key: string }, taken: (string | undefined)[] = []): string {
  const name = (item.provider === "gitlab" ? "mr-" : "pr-") + shortKey(item.key).slice(1);
  let free = name;
  for (let n = 2; taken.includes(free); n++) free = `${name}-${n}`;
  return free;
}

/** Trim a rendered template into something git accepts. Kept separate so the settings
 * field can show the user what their template actually produces. */
export function sanitizeBranch(raw: string): string {
  const cleaned = raw
    .replace(/[^A-Za-z0-9._/-]+/g, "-")
    .split("/")
    .map((seg) => seg.replace(/[-.]+$/g, "").replace(/^[-.]+/g, ""))
    .filter(Boolean)
    .join("/");
  // git refuses a trailing ".lock", "..", and "@{". These barely survive the steps above, but
  // the template is free text, so strip them anyway.
  return cleaned.replace(/\.\.+/g, ".").replace(/\.lock$/i, "");
}

/** The first prompt (docs/log/80 §80.9).
 *
 * The body is NOT included by default. A ticket description is written by third
 * parties, so pasting it in by default is opening an injection path by default; instead
 * we say where it is and let the agent fetch it with the `gh` / `jira` CLIs. `withBody`
 * (the dialog's opt-in checkbox) wraps whatever the caller managed to fetch in a quoted
 * block that states plainly it is data, not instructions.
 *
 * A pull request gets a review-framed closing line instead of the issue's "investigate,
 * then propose a plan" — the work here is reading someone else's diff, not writing one.
 * `reviewBranch` is the PR's head branch, named only when the launch actually resolved to
 * it (the caller already checked it out for this working copy, docs/log/80 §80.24), so the
 * prompt never claims a checkout that did not happen. `headRef` is the same for a source branch
 * in another repository: the new branch starts at that ref. */
export function promptForItem(item: WorkItem, body?: string, reviewBranch?: string, headRef?: string): string {
  const isPR = item.kind === "pr";
  const mr = item.provider === "gitlab";
  const lines = [
    // A ticket opened from a link in the mirror may have no cached title (#1659).
    item.title ? t("wi.prompt_target", { key: item.key, title: item.title }) : t("wi.prompt_target_key", { key: item.key }),
    ...(item.url ? [t("wi.prompt_url", { url: item.url })] : []),
    "",
    readLine(item),
  ];
  if (isPR) {
    if (headRef) lines.push(t("wi.prompt_review_head", { ref: headRef }));
    else if (reviewBranch) lines.push(t("wi.prompt_review_branch", { branch: reviewBranch }));
    lines.push(t(mr ? "wi.prompt_review_mr" : "wi.prompt_review"));
  } else {
    lines.push(t("wi.prompt_investigate"));
  }
  if (body && body.trim()) {
    lines.push("", t("wi.prompt_body_notice"), "", ...body.trim().split("\n").map((l) => `> ${l}`));
  }
  return lines.join("\n");
}

/** glab's flag for the item's own project, with a space before it; "" when its page is not known. */
function gitlabRepoFlag(item: WorkItem): string {
  const project = forgeRepoPage(item.provider, item.key, item.url);
  return project ? ` -R ${shellArg(project)}` : "";
}

/** text as one word of a shell command. A server's base path may hold characters a shell acts on
 * ("&", "(", "'"), and an IPv6 host's brackets are a pattern to it. */
export function shellArg(text: string): string {
  return /^[\w./:@%+-]+$/.test(text) ? text : `'${text.replace(/'/g, String.raw`'\''`)}'`;
}

// How to read the body differs per provider, so each line names a different tool. af never
// carries the body itself, so it must always say where the body is; without that the agent
// starts working from the title alone.
function readLine(item: WorkItem): string {
  switch (item.provider) {
    case "github":
      return t("wi.prompt_read_github", { key: shortKey(item.key).replace("#", "") });
    case "jira":
      return t("wi.prompt_read_jira", { key: shortKey(item.key) });
    case "bitbucket":
      // `bkt` ships in the Workspace image, so Bitbucket names a CLI the way GitHub and Jira do.
      return t("wi.prompt_read_bitbucket", { id: shortKey(item.key).replace("#", "") });
    case "gitlab":
      // -R, because glab prefers a remote named upstream or gitlab to origin, and the number of
      // another project is another item.
      return t(item.kind === "pr" ? "wi.prompt_read_gitlab_mr" : "wi.prompt_read_gitlab", { id: shortKey(item.key).slice(1), repo: gitlabRepoFlag(item) });
    case "gitea":
      // --remote, because tea prefers a remote named upstream to origin, and the working copy was
      // matched by its origin.
      return t(item.kind === "pr" ? "wi.prompt_read_gitea_pr" : "wi.prompt_read_gitea", { id: shortKey(item.key).slice(1) });
    default:
      // An unknown provider has no CLI to name, so the URL is all this can point at
      // (docs/log/80 §80.19.5). The point is not to name a tool that is absent.
      return t("wi.prompt_read_generic");
  }
}

/** The branch a work-item launch actually landed on, for the ledger — and, downstream, the
 * report draft's branch line (docs/log/80 §80.24 / report.ts). Checking an existing branch out
 * (a pull request review) creates no new branch, and LaunchOpts carries that branch's name in
 * `base`, not `newBranch` — `currentBranch` (the base repo's own current branch) is only a
 * fallback for launching in place with neither. */
export function workItemLaunchBranch(o: { useExisting?: boolean; base: string; newBranch: string }, currentBranch: string): string {
  return (o.useExisting ? o.base : o.newBranch) || currentBranch || "";
}

/** Whether af can post the report comment back to this item's tracker.
 *
 * No control is offered for a row that lacks the capability. GitHub and Jira always have it.
 * Bitbucket needs `pullrequest:write`, so the row offers it only when the Agent reports the
 * connection holds that scope (`canComment`). An unknown scope (an older Agent, never recorded)
 * stays read-only: this must never be true for a token that lacks the scope, because the button
 * would always be refused once pressed (#2709). */
export function canComment(item: WorkItem): boolean {
  if (item.provider === "bitbucket") return item.canComment === true;
  // Only a live read says whether a forge's token may comment (WorkItemDetail.canComment); the row
  // never does.
  if (isForgeProvider(item.provider)) return false;
  return true;
}

/** Session title suggestion: the key plus a trimmed title, so the rail and the session
 * list name the same thing. */
export function titleForItem(item: WorkItem, max = 60): string {
  const head = `${shortKey(item.key)} ${item.title}`.trim();
  return head.length > max ? head.slice(0, max - 1) + "…" : head;
}

/** Where a pre-selected launch repository came from; "" = nothing resolved. The panel names the
 * "project" source so that a remembered choice that is wrong is visible before Start. */
export type LaunchRepoSource = "link" | "project" | "query" | "item" | "";

/** Key of the per-member project -> repository memory (the workItemRepoMap preference):
 * `jira:<PROJECT>` for a Jira issue key, "" for anything else. A GitHub or Bitbucket item already
 * names its repository, so only Jira, which names none, needs one. */
export function repoMapScope(item: Pick<WorkItem, "provider" | "key">): string {
  if (item.provider !== "jira") return "";
  const m = /^([A-Z][A-Z0-9_]*)-\d+$/.exec(item.key);
  return m ? `jira:${m[1]}` : "";
}

/** The Jira project of a repoMapScope key, for display ("jira:CPAAS" -> "CPAAS"). */
export function repoMapProject(scope: string): string {
  return scope.slice(scope.indexOf(":") + 1);
}

/** The launch repository for an item, first match against an existing folder wins: the working
 * copy the clicked link was written in, the saved query's repoHint, the remembered repository of
 * the item's project, then the item's own repository (GitHub gives "owner/name"; the folder is
 * usually just "name"). The query hint is set by hand and the memory is learned, so the hint wins:
 * the other way round, two queries over one project with different hints would each overwrite
 * the memory and pre-select the other's repository. A candidate that names no existing
 * folder (a removed or renamed clone) is skipped, never selected. Nothing matching is "": the
 * panel then makes the user choose instead of offering the first repository, which is how
 * sessions were started in the wrong one. */
export function resolveLaunchRepo(
  item: WorkItem,
  hints: { link?: string; query?: string; map?: Record<string, string> },
  folders: string[],
): { repo: string; source: LaunchRepoSource } {
  const scope = repoMapScope(item);
  const candidates: [string, LaunchRepoSource][] = [
    [hints.link || "", "link"],
    [hints.query || "", "query"],
    [(scope && hints.map?.[scope]) || "", "project"],
    [item.repo.split("/")[1] || "", "item"],
    [item.repo, "item"],
  ];
  for (const [c, source] of candidates) {
    if (c && folders.includes(c)) return { repo: c, source };
  }
  return { repo: "", source: "" };
}

/** resolveLaunchRepo over the working copies an item may be started in: a GitLab or Gitea / Forgejo
 * item's own (reposOfForgeItem), any other item's all of them. Matched by folder name alone, a forge
 * item would open on a repository of the same name on another server. Its only clone is
 * pre-selected whatever its folder is called; of several, the member picks. */
export function launchRepoFor(
  item: WorkItem,
  hints: Parameters<typeof resolveLaunchRepo>[1],
  repos: Pick<Repo, "name" | "worktree" | "forge">[],
): { repo: string; source: LaunchRepoSource } {
  const forge = isForgeProvider(item.provider);
  const own = forge ? reposOfForgeItem(item, repos) : repos;
  const hit = resolveLaunchRepo(item, hints, own.map((x) => x.name));
  const bases = own.filter((x) => !x.worktree);
  return forge && !hit.repo && bases.length === 1 ? { repo: bases[0].name, source: "item" } : hit;
}

/** Ledger lookup: the sessions already started for an item key. */
export function sessionsForItem(sessions: WorkItemSessionRef[], key: string): WorkItemSessionRef[] {
  return sessions.filter((s) => s.itemKey === key || (isForgeProvider(s.provider) && workItemKeyId(s.provider, s.itemKey) === workItemKeyId(s.provider, key)));
}

/** The ledger's sessions for an item, then the sessions on the live list linked to it (#3134):
 * a child that watches the ticket, a session that opened a PR for it. The ledger only knows
 * launches from the inbox, and the links ride the session list, so a stopped Workspace shows
 * the ledger alone. A session already in the ledger is not listed twice. */
export function sessionsOnItem(
  ledger: WorkItemSessionRef[],
  sessions: Pick<Session, "name" | "links" | "repo" | "branch" | "createdAt">[],
  provider: string,
  key: string,
): WorkItemSessionRef[] {
  // A row from before the ledger kept the item's page takes the server its session's own link names.
  const linkOf = (s: (typeof sessions)[number]) => (s.links || []).find((l) => sameWorkItem(l, provider, key));
  const out = sessionsForItem(ledger, key).map((r) => {
    const link = r.server || !isForgeProvider(provider) ? undefined : sessions.filter((s) => s.name === r.sessionName).map(linkOf)[0];
    const server = link ? forgePageBase(provider, link.key, link.url || "") : "";
    return server ? { ...r, server } : r;
  });
  const named = new Set(out.map((r) => r.sessionName));
  for (const s of sessions) {
    if (named.has(s.name)) continue;
    const link = linkOf(s);
    if (!link) continue;
    named.add(s.name);
    out.push({
      id: `link:${s.name}`,
      provider,
      itemKey: key,
      sessionName: s.name,
      repo: s.repo || "",
      branch: s.branch || "",
      createdAt: link.at || s.createdAt || "",
      role: knownRole(link.role) ?? undefined,
      state: link.state,
      // Read with the link's own key: its repository can be spelled in another case than this one.
      server: forgePageBase(provider, link.key, link.url || ""),
    });
  }
  return out;
}

/** The sessions whose work may be reported on an item: the started ones, and for a GitLab or
 * Gitea / Forgejo item only those linked to it on the server it was read from. Its key names the
 * host alone, so a link made under the host's previous connection carries the same key for another
 * server's item, and that session's branch and files must not go out to this one. */
export function reportSessions(started: WorkItemSessionRef[], item: Pick<WorkItem, "provider" | "key" | "url">): WorkItemSessionRef[] {
  if (!isForgeProvider(item.provider)) return started;
  const base = forgePageBase(item.provider, item.key, item.url);
  return base ? started.filter((s) => s.server === base) : [];
}

/** `started` without the sessions whose link names another server than the item's page: theirs is
 * another item of the same key, and removing the link from this one would remove it there. */
export function startedOnServer(started: WorkItemSessionRef[], item: Pick<WorkItem, "provider" | "key" | "url">): WorkItemSessionRef[] {
  const base = forgePageBase(item.provider, item.key, item.url);
  return base ? started.filter((s) => !s.server || s.server === base) : started;
}

/** The roles a person can give a link (#6060). `started` is a launch's record and `created` the
 * pull request flow's, so neither is offered by hand. */
export const HAND_LINK_ROLES = ["working", "reviewing", "watching"] as const;
export type HandLinkRole = (typeof HAND_LINK_ROLES)[number];

/** A listed session as a target for a link made by hand. */
export interface LinkChoice {
  name: string;
  label: string;
  alive: boolean;
  /** Already holds this item: a second link would change nothing. */
  linked: boolean;
}

/** Every listed session as a link target, running ones first, then the newest. */
export function linkChoices<S extends Pick<Session, "name" | "links" | "alive" | "createdAt">>(
  sessions: S[],
  provider: string,
  key: string,
  label: (s: S) => string,
): LinkChoice[] {
  return [...sessions]
    .sort((a, b) => Number(!!b.alive) - Number(!!a.alive) || (b.createdAt || "").localeCompare(a.createdAt || ""))
    .map((s) => ({
      name: s.name,
      label: label(s),
      alive: !!s.alive,
      linked: (s.links || []).some((l) => sameWorkItem(l, provider, key)),
    }));
}
