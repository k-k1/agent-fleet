import { useEffect, useId, useRef, useState, type MouseEvent } from "react";
import { Icon } from "../../../ui/Icon.tsx";
import { t as tr, tCount } from "../../../lib/i18n/index.ts";
import { DATETIME_FULL, fmtDateTime, relTime } from "../../../lib/intl.ts";
import { displayName } from "../../../lib/sessionview.ts";
import { useConfirm } from "../../../ui/ConfirmProvider.tsx";
import type { SessionWatch, WatchChecks } from "../../../core/api/client.ts";
import { openWorkItemUrl } from "../../workitems/openUrl.ts";
import { elapsedShort } from "./BackgroundShellsPanel.tsx";
import { SessionRefLink } from "../../sessions/SessionRefLink.tsx";
import { useSessionsStore } from "../../sessions/store.ts";
import { PanelToggle, usePanelOpen } from "./PanelDisclosure.tsx";
import { forgePRURL } from "../../sessions/sessionLinks.ts";

/** parseWatches keeps the well-formed entries of a messages payload's `watches`. */
export function parseWatches(v: unknown): SessionWatch[] {
  if (!Array.isArray(v)) return [];
  const str = (x: unknown) => (typeof x === "string" && x !== "" ? x : undefined);
  const out: SessionWatch[] = [];
  for (const w of v) {
    if (!w || typeof w !== "object") continue;
    const o = w as Record<string, unknown>;
    if (typeof o.id !== "string" || o.id === "" || typeof o.source !== "string") continue;
    out.push({
      id: o.id,
      source: o.source,
      ref: typeof o.ref === "string" ? o.ref : "",
      types: Array.isArray(o.types) ? o.types.filter((x): x is string => typeof x === "string") : [],
      ...(str(o.url) ? { url: str(o.url) } : {}),
      ...(str(o.name) ? { name: str(o.name) } : {}),
      ...(str(o.due) ? { due: str(o.due) } : {}),
      ...(str(o.expires) ? { expires: str(o.expires) } : {}),
      ...(validTime(o.repliesUntil) ? { repliesUntil: o.repliesUntil as string } : {}),
      ...(str(o.by) ? { by: str(o.by) } : {}),
      ...(str(o.error) ? { error: str(o.error) } : {}),
      ...(str(o.title) ? { title: str(o.title) } : {}),
      ...(oneOf(o.state, STATES) ? { state: o.state as string } : {}),
      ...(oneOf(o.merge, MERGES) ? { merge: o.merge as string } : {}),
      ...(parseChecks(o.checks) ? { checks: parseChecks(o.checks) } : {}),
      ...(validTime(o.polledAt) ? { polledAt: o.polledAt as string } : {}),
      ...(o.stale === true ? { stale: true } : {}),
    });
  }
  return out;
}

const STATES = ["open", "draft", "merged", "closed"];
const MERGES = ["mergeable", "conflict", "unknown"];
const oneOf = (x: unknown, list: string[]) => typeof x === "string" && list.includes(x);
const RFC3339 = /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2}):(\d{2})(?:\.\d+)?(?:Z|[+-](\d{2}):(\d{2}))$/;
/** validTime accepts an RFC 3339 date-time naming a real calendar day and clock time, which is
 *  what the Agent sends; "2026-02-30T09:00:00Z", which Date would shift to March, is refused. */
function validTime(x: unknown): boolean {
  if (typeof x !== "string") return false;
  const m = RFC3339.exec(x);
  if (!m) return false;
  const [y, mo, d, h, mi, sec, oh, om] = m.slice(1).map((v) => (v === undefined ? 0 : Number(v)));
  if (mo < 1 || mo > 12 || h > 23 || mi > 59 || sec > 59 || oh > 23 || om > 59) return false;
  return new Date(Date.UTC(y, mo - 1, d)).getUTCDate() === d && Number.isFinite(Date.parse(x));
}
const CHECK_STATES = ["running", "passed", "failed", "partial"];

/** parseChecks keeps a well-formed `checks` object; an unknown state drops the whole thing and
 *  a count that is not a non-negative integer is left out. */
function parseChecks(v: unknown): WatchChecks | undefined {
  if (!v || typeof v !== "object") return undefined;
  const o = v as Record<string, unknown>;
  if (!oneOf(o.state, CHECK_STATES)) return undefined;
  const n = (x: unknown) => (typeof x === "number" && Number.isSafeInteger(x) && x > 0 ? x : undefined);
  const total = n(o.total);
  const pending = n(o.pending);
  const failed = n(o.failed);
  // With the total known, counts that cannot all be true together (more pending and failed than
  // checks) are not counts: they are left out with the total a progress figure would be drawn
  // from, rather than show "0/2 running" beside "1 failed".
  const consistent = total === undefined || (pending ?? 0) + (failed ?? 0) <= total;
  // A result that includes unread checks is never "passed", whatever the sender said.
  const partial = o.partial === true;
  return {
    state: (partial && o.state === "passed" ? "partial" : o.state) as WatchChecks["state"],
    ...(consistent && total ? { total } : {}),
    ...(consistent && pending ? { pending } : {}),
    ...(consistent && failed ? { failed } : {}),
    ...(partial ? { partial: true } : {}),
  };
}

type ChipTone = "ok" | "bad" | "wait" | "muted";

/** watchChips words what the latest read of a pull request saw, in the order they are drawn: a
 *  merged or closed PR is one chip, an open one has its CI and then its merge state. An unknown
 *  merge state (GitHub still computing it) and a PR not read yet say nothing, so they never read
 *  as mergeable. These are what was seen, not what the watch awaits (the types beside them). */
export function watchChips(w: SessionWatch): { key: string; tone: ChipTone; text: string }[] {
  const out: { key: string; tone: ChipTone; text: string }[] = [];
  if (w.state === "merged") return [{ key: "merged", tone: "ok", text: tr("mirror.watch_chip_merged") }];
  if (w.state === "closed") return [{ key: "closed", tone: "muted", text: tr("mirror.watch_chip_closed") }];
  if (w.state === "draft") out.push({ key: "draft", tone: "muted", text: tr("mirror.watch_chip_draft") });
  const c = w.checks;
  if (c) {
    // With checks left unread the counts are what was seen, at least.
    const failedText = (count: number) =>
      tr(c.partial ? "mirror.watch_chip_ci_failed_atleast" : "mirror.watch_chip_ci_failed_n", { count });
    if (c.state === "running") {
      // Progress stays while a check has failed: a failure does not end the run, and the failed
      // count rides beside it instead of replacing it. With checks unread there is no fraction.
      out.push({
        key: "ci",
        tone: "wait",
        text:
          !c.partial && c.total && c.pending !== undefined
            ? tr("mirror.watch_chip_ci_running_n", { done: Math.max(0, c.total - c.pending), total: c.total })
            : tr(c.partial ? "mirror.watch_chip_ci_running_partial" : "mirror.watch_chip_ci_running"),
      });
      if (c.failed) out.push({ key: "ci-failed", tone: "bad", text: failedText(c.failed) });
    } else if (c.state === "failed") {
      out.push({ key: "ci", tone: "bad", text: c.failed ? failedText(c.failed) : tr("mirror.watch_chip_ci_failed") });
    } else if (c.state === "partial") {
      out.push({ key: "ci", tone: "muted", text: tr("mirror.watch_chip_ci_partial") });
    } else {
      out.push({ key: "ci", tone: "ok", text: tr("mirror.watch_chip_ci_passed") });
    }
  }
  if (w.merge === "conflict") out.push({ key: "merge", tone: "bad", text: tr("mirror.watch_chip_conflict") });
  else if (w.merge === "mergeable") out.push({ key: "merge", tone: "ok", text: tr("mirror.watch_chip_mergeable") });
  return out;
}

/** sameWatches returns prev when next lists the same watches, so an unchanged poll does not
 *  re-render the panel. */
export function sameWatches(prev: SessionWatch[], next: SessionWatch[]): SessionWatch[] {
  return JSON.stringify(prev) === JSON.stringify(next) ? prev : next;
}

/** Only a pull request watch has a work item behind its link; a CI run has none. GitLab merge
 *  requests and Gitea / Forgejo pull requests are watched through their own sources. */
const isPullRequest = (source: string) =>
  source === "github" || source === "bitbucket" || source === "gitlab" || source === "gitea";

/** A plain click opens the work item detail modal, as every other ticket link does. Ctrl/Cmd, Shift
 *  and a non-primary button keep the anchor's own behaviour (the tracker page), and so does a URL
 *  that does not name a ticket: the click is never swallowed without something opening. */
function openPullRequest(e: MouseEvent<HTMLAnchorElement>, href: string) {
  if (e.button !== 0 || e.ctrlKey || e.metaKey || e.shiftKey || e.altKey) return;
  if (openWorkItemUrl(href)) e.preventDefault();
}

const TEAMS_HOSTS = ["teams.microsoft.com", "teams.cloud.microsoft"];

/** safeWatchUrl passes only an https URL on github.com or bitbucket.org, or on Teams for a Teams watch. A watch's `url` comes
 *  from a provider answer or an ext source, so anything else (another host, http:, javascript:,
 *  userinfo that makes a lookalike host) is dropped and the row stays plain text. A forge's
 *  server is the member's own, on any host: for its sources the URL must be exactly a page of
 *  that kind's MR / PR, as the session row's chip requires. */
export function safeWatchUrl(raw: string | undefined, source?: string): string | undefined {
  if (!raw) return undefined;
  if (source === "gitlab" || source === "gitea") return forgePRURL(raw, source) ?? undefined;
  let u: URL;
  try {
    u = new URL(raw);
  } catch {
    return undefined;
  }
  if (u.protocol !== "https:" || u.username || u.password || u.port) return undefined;
  const host = u.hostname.toLowerCase();
  if (source === "teams") return TEAMS_HOSTS.includes(host) ? u.href : undefined;
  return host === "github.com" || host === "bitbucket.org" ? u.href : undefined;
}

/** sourceIcon names the codicon for a watch's source. */
export function sourceIcon(source: string): string {
  switch (source) {
    case "github":
    case "bitbucket":
    case "gitlab":
    case "gitea":
      return "git-pull-request";
    case "time":
      return "clock";
    case "github_actions":
    case "bitbucket_pipelines":
      return "play-circle";
    case "teams":
      return "mention";
    case "github_issues":
    case "jira":
      return "issues";
    case "github_discussions":
    case "github_discussion":
      return "comment-discussion";
    case "github_releases":
    case "github_tags":
      return "tag";
    case "status":
      return "pulse";
    default:
      return "plug";
  }
}

// The built-in event types in words, and the patterns that ask for every type of a source. An unlisted type (every ext.<name> one) is shown as the
// text it is.
const TYPE_KEYS = {
  "pr.checks.completed": "mirror.watch_type_checks_completed",
  "pr.checks.failing": "mirror.watch_type_checks_failing",
  "pr.checks.failed": "mirror.watch_type_checks_failed",
  "pr.closed": "mirror.watch_type_closed",
  "pr.conflict": "mirror.watch_type_conflict",
  "pr.mergeable": "mirror.watch_type_mergeable",
  "pr.merged": "mirror.watch_type_merged",
  "pr.ready": "mirror.watch_type_ready",
  "pr.review.changes_requested": "mirror.watch_type_changes_requested",
  "pr.review.threads_unresolved": "mirror.watch_type_threads_unresolved",
  "ci.run.completed": "mirror.watch_type_run_completed",
  "ci.run.failed": "mirror.watch_type_run_failed",
  "time.fired": "mirror.watch_type_time",
  "teams.mention": "mirror.watch_type_teams_mention",
  "teams.*": "mirror.watch_type_teams_mention",
  "issue.closed": "mirror.watch_type_closed",
  "issue.reopened": "mirror.watch_type_reopened",
  "issue.labeled": "mirror.watch_type_labeled",
  "issue.commented": "mirror.watch_type_commented",
  "issue.commented.any": "mirror.watch_type_commented_any",
  "discussion.created": "mirror.watch_type_discussion_created",
  "discussion.commented": "mirror.watch_type_discussion_commented",
  "discussion.answered": "mirror.watch_type_discussion_answered",
  "jira.status.changed": "mirror.watch_type_status_changed",
  "jira.resolved": "mirror.watch_type_resolved",
  "github.release.published": "mirror.watch_type_release",
  "github.tag.created": "mirror.watch_type_tag",
  "status.degraded": "mirror.watch_type_degraded",
  "status.recovered": "mirror.watch_type_recovered",
  "status.incident.resolved": "mirror.watch_type_incident_resolved",
  "fleet.session.idle": "mirror.watch_type_session_idle",
  "fleet.session.stopped": "mirror.watch_type_session_stopped",
  "fleet.quota.reopened": "mirror.watch_type_quota_reopened",
  "pr.*": "mirror.watch_type_any",
  "ci.run.*": "mirror.watch_type_any",
  "issue.*": "mirror.watch_type_any",
  "discussion.*": "mirror.watch_type_any",
  "jira.*": "mirror.watch_type_any",
  "status.*": "mirror.watch_type_any",
  "fleet.*": "mirror.watch_type_any",
} as const;

/** typeLabel words one event type. */
export function typeLabel(type: string): string {
  const key = (TYPE_KEYS as Record<string, (typeof TYPE_KEYS)[keyof typeof TYPE_KEYS]>)[type];
  return key ? tr(key) : type;
}

/** sourceLabel is the short name of what the watch looks at. An ext source keeps its own name. */
export function sourceLabel(source: string): string {
  switch (source) {
    case "github":
    case "bitbucket":
    case "gitlab":
    case "gitea":
      return tr("mirror.watch_src_pr");
    case "time":
      return tr("mirror.watch_src_time");
    case "github_actions":
    case "bitbucket_pipelines":
      return tr("mirror.watch_src_run");
    case "teams":
      return "Microsoft Teams";
    case "github_issues":
      return tr("mirror.watch_src_issue");
    case "github_discussions":
    case "github_discussion":
      return tr("mirror.watch_src_discussion");
    case "jira":
      return "Jira";
    case "github_releases":
      return tr("mirror.watch_src_release");
    case "github_tags":
      return tr("mirror.watch_src_tag");
    case "status":
      return tr("mirror.watch_src_status");
    case "fleet":
      return tr("mirror.watch_src_fleet");
    default:
      return source;
  }
}

/** timeLeftMs is how long until a time watch fires, or null for one without a due time. */
export function timeLeftMs(w: SessionWatch, now: number): number | null {
  const at = Date.parse(w.due ?? "");
  return Number.isFinite(at) ? Math.max(0, at - now) : null;
}

// The panel's own clock, for the same reason as the shells panel's: an unchanged poll payload is
// not re-applied, so the time left would stop where it was first drawn.
const CLOCK_MS = 15 * 1000;

/** WatchesPanel lists the watches a session is waiting on, just above the composer (#3947), so
 *  a session idle on a PR's CI or a timer does not look like one that has stopped. `onEnd` is
 *  absent for a read-only viewer: the rows show, the button does not. */
export function WatchesPanel({
  watches,
  ending,
  onEnd,
  now: fixedNow,
  session,
}: {
  watches: SessionWatch[];
  ending: ReadonlySet<string>;
  onEnd?: (w: SessionWatch) => void;
  /** Pins the clock (tests). */
  now?: number;
  /** Keys the remembered open/closed choice (af.mirror-watches-open.<session>). */
  session?: string;
}) {
  const askConfirm = useConfirm();
  // The dialog outlives the row: the watch may fire or end (or the panel unmount) while it is
  // open, and ending by id afterwards is a call for nothing.
  const live = useRef({ watches, mounted: true });
  live.current.watches = watches;
  useEffect(() => {
    live.current.mounted = true;
    return () => {
      live.current.mounted = false;
    };
  }, []);
  const [tick, setTick] = useState(() => Date.now());
  const has = watches.length > 0;
  const { open, toggle, listRef, toggleRef } = usePanelOpen("af.mirror-watches-open", session, watches.length);
  const listId = useId();
  // The clock runs for a timer's countdown and for the "read N minutes ago" of a pull request.
  const timed = watches.some((w) => w.due || w.polledAt);
  useEffect(() => {
    if (!timed || fixedNow !== undefined) return;
    setTick(Date.now());
    const id = setInterval(() => setTick(Date.now()), CLOCK_MS);
    return () => clearInterval(id);
  }, [timed, fixedNow]);
  if (!has) return null;
  const now = fixedNow ?? tick;
  const attentionCount = watches.filter(needsAttention).length;
  return (
    <div className={"mirror-watches" + (open ? "" : " collapsed")} role="status">
      <div className="mw-head">
        <PanelToggle
          open={open}
          onToggle={toggle}
          controls={listId}
          buttonRef={toggleRef}
          icon="eye"
          msgClass="mw-msg"
          attention={attentionCount > 0 ? tCount("mirror.watches_attention", attentionCount) : undefined}
        >
          {tCount("mirror.watches", watches.length)}
        </PanelToggle>
      </div>
      <ul className="mw-items" ref={listRef as React.RefObject<HTMLUListElement>} id={listId} hidden={!open}>
        {watches.map((w) => {
          const left = timeLeftMs(w, now);
          const href = safeWatchUrl(w.url, w.source);
          const ref = w.name || w.ref || w.id;
          const label = w.source === "time" && w.due && left !== null
            ? fmtDateTime(w.due, DATETIME_FULL)
            : ref;
          const busy = ending.has(w.id);
          const fleet = w.source === "fleet" && Boolean(w.ref);
          const chips = isPullRequest(w.source) ? watchChips(w) : [];
          const title = isPullRequest(w.source) ? w.title : undefined;
          const refEl = fleet ? (
            <SessionRef name={w.ref} />
          ) : href ? (
            <a
              className="mw-ref"
              href={href}
              target="_blank"
              rel="noopener noreferrer"
              title={ref}
              onClick={isPullRequest(w.source) ? (e) => openPullRequest(e, href) : undefined}
            >
              {label}
            </a>
          ) : (
            <span className="mw-ref" title={ref}>
              {label}
            </span>
          );
          return (
            <li className={"mw-item" + (w.error ? " failing" : "") + (fleet ? " mw-fleet" : "") + (title || w.name || chips.length > 0 || w.stale ? " mw-pr" : "")} key={w.id}>
              <Icon name={sourceIcon(w.source)} title={sourceLabel(w.source)} />
              {title || w.name ? (
                // The reference and the title shrink together, so the chips and the End button
                // wrap onto their own line instead of the reference taking the whole row.
                <span className="mw-id">
                  {refEl}
                  {title && (
                    <span className="mw-title" title={title}>
                      {title}
                    </span>
                  )}
                </span>
              ) : (
                refEl
              )}
              {(chips.length > 0 || w.stale) && (
                <span className={"mw-chips" + (w.stale ? " mw-stale" : "")} title={seenTitle(w, now)}>
                  {w.stale && <Icon name="warning" />}
                  {chips.map((c) => (
                    <span className={"mw-chip " + c.tone} key={c.key}>
                      {c.text}
                    </span>
                  ))}
                </span>
              )}
              <span className="mw-meta">
                <span className="mw-types">
                  {chips.length > 0 && <span className="mw-awaiting">{tr("mirror.watch_awaiting")} </span>}
                  {w.types.map(typeLabel).join(" · ")}
                </span>
                {left !== null && (
                  <span className="mw-left">{left > 0 ? tr("mirror.watch_in", { time: elapsedShort(left) }) : tr("mirror.watch_due")}</span>
                )}
                {w.source === "teams" && w.expires && (
                  <span className="mw-left">{tr("mirror.watch_until", { time: fmtDateTime(w.expires) })}</span>
                )}
                {w.repliesUntil && <span className="mw-left">{tr("mirror.watch_replies")}</span>}
                {w.by && <span className="mw-by">{tr("mirror.watch_by", { name: w.by })}</span>}
                {w.error && (
                  <span className="mw-warn" title={tr("mirror.watch_error_title", { error: w.error })}>
                    <Icon name="warning" />
                    <span className="mw-err">{w.error}</span>
                  </span>
                )}
              </span>
              {onEnd && (
                <button
                  type="button"
                  className="ghost mw-end"
                  disabled={busy}
                  title={tr("mirror.watch_end_title")}
                  onClick={() =>
                    void (async () => {
                      const ok = await askConfirm({
                        title: tr("mirror.watch_end_confirm_title"),
                        body: (
                          <>
                            <pre className="ui-confirm-code">{ref}</pre>
                            <p>{tr("mirror.watch_end_confirm_body")}</p>
                          </>
                        ),
                        confirmLabel: tr("mirror.watch_end"),
                        danger: true,
                      });
                      const cur = live.current;
                      // Gone before the member confirmed: it is ended, so there is nothing to call.
                      if (ok && cur.mounted && cur.watches.some((x) => x.id === w.id)) onEnd(w);
                    })()
                  }
                >
                  {busy ? tr("mirror.watch_ending") : tr("mirror.watch_end")}
                </button>
              )}
            </li>
          );
        })}
      </ul>
    </div>
  );
}

/** needsAttention: a watch whose source is failing, or a pull request whose latest read shows
 *  failed CI or a conflict. A collapsed panel marks its header for these so a fold never hides
 *  trouble. A merged or closed PR has nothing left to fail. */
export function needsAttention(w: SessionWatch): boolean {
  if (w.error) return true;
  if (!isPullRequest(w.source) || w.state === "merged" || w.state === "closed") return false;
  return w.checks?.state === "failed" || (w.checks?.failed ?? 0) > 0 || w.merge === "conflict";
}

/** seenTitle is the chips' tooltip: they are what the last read saw, so it says when that was,
 *  and that part of them could not be refreshed when the Agent says so. */
function seenTitle(w: SessionWatch, now: number): string {
  const ago = w.polledAt ? relTime(w.polledAt, Math.max(now, Date.parse(w.polledAt))) : "";
  if (w.stale) return ago ? tr("mirror.watch_seen_title_stale", { time: ago }) : tr("mirror.watch_seen_title_stale_plain");
  return ago ? tr("mirror.watch_seen_title", { time: ago }) : tr("mirror.watch_seen_title_plain");
}

/** SessionRef shows a fleet watch's ref, the name of the session it waits on, as the shared
 *  session link (SessionRefLink), followed by the session's display name and branch. A session
 *  that no longer exists stays plain text. */
function SessionRef({ name }: { name: string }) {
  const session = useSessionsStore((st) => st.sessions.find((s) => s.name === name));
  if (!session) return <SessionRefLink name={name} className="mw-ref" />;
  const branch = session.currentBranch || session.branch;
  return (
    <span className="mw-fleet-ref">
      <SessionRefLink name={name} className="mw-ref" />{" "}
      <span>{displayName(session)}</span>
      {branch && <>{" "}<span className="mw-fleet-branch">{branch}</span></>}
    </span>
  );
}
