// transcript/NoticeCard — an Agent notice in words for the member.
//
// The turn's text is written for the model: header tokens, ids and instructions, in English. The
// card says what happened from the data the Agent recorded beside it (Turn.notice), and keeps that
// text one click away. It never reads the text: rewording a notice must not change the card.

import { useState, type ReactNode } from "react";
import { Icon } from "../../../ui/Icon.tsx";
import { t as tr, tCount, useT } from "../../../lib/i18n/index.ts";
import { fmtDateTime } from "../../../lib/intl.ts";
import { displayName } from "../../../lib/sessionview.ts";
import { useSessionsStore } from "../../sessions/store.ts";
import { openSessionChat } from "../../sessions/open.ts";
import { safeWatchUrl, sourceIcon } from "../parts/WatchesPanel.tsx";
import { DisclosureContent } from "./blocks.tsx";
import type { Notice, NoticeEvent, NoticeItem } from "./types.ts";

type Linked = { text: string; href?: string };
/** `note` follows the name (a state, a time); `open` is a link of its own after it. */
type LineItem = ((Linked & { note?: string; open?: string }) | { session: string }) & { label?: string };

/** One thing that happened, and what it happened to. `href` and `open` have passed safeWatchUrl. */
export interface NoticeLine {
  icon: string;
  text: string;
  ref?: Linked | { session: string };
  items: LineItem[];
}

function eventText(e: NoticeEvent): string | null {
  switch (e.type) {
    case "pr.checks.failed":
      return tr("mirror.notice_checks_failed");
    case "pr.review.changes_requested":
      return tr("mirror.notice_changes_requested");
    case "pr.review.threads_unresolved":
      return e.count ? tCount("mirror.notice_threads", e.count) : null;
    default:
      return null;
  }
}

/** runText words how a CI run ended, in GitHub's and Bitbucket's words for it. */
function runText(result: string | undefined): string | null {
  switch (result) {
    case "success":
    case "successful":
      return tr("mirror.notice_run_passed");
    case "failure":
    case "startup_failure":
    case "failed":
    case "error":
      return tr("mirror.notice_run_failed");
    case "timed_out":
    case "expired":
      return tr("mirror.notice_run_timed_out");
    case "cancelled":
    case "stopped":
      return tr("mirror.notice_run_cancelled");
    case "action_required":
      return tr("mirror.notice_run_held");
    case "skipped":
    case "neutral":
    case "stale":
    case "unknown":
      return tr("mirror.notice_run_finished");
    default:
      return null;
  }
}

/** watchText words one event of a watch, or returns null for one it does not know or that lacks
 *  what its words need. */
function watchText(e: NoticeEvent): string | null {
  switch (e.type) {
    case "pr.checks.completed":
      if (e.result === "passed") return tr("mirror.notice_checks_passed");
      return e.result === "failed" ? tr("mirror.notice_checks_failed") : null;
    case "pr.checks.failing":
      return tr("mirror.notice_checks_failing");
    case "pr.merged":
      return tr("mirror.notice_pr_merged");
    case "pr.closed":
      return tr("mirror.notice_pr_closed");
    case "pr.conflict":
      return tr("mirror.notice_pr_conflict");
    case "pr.mergeable":
      return tr("mirror.notice_pr_mergeable");
    case "pr.ready":
      return tr("mirror.notice_pr_ready");
    case "ci.run.completed":
    case "ci.run.failed":
      return runText(e.result);
    case "time.fired":
      return tr("mirror.notice_time");
    case "issue.closed":
      if (e.result === "completed") return tr("mirror.notice_issue_completed");
      if (e.result === "not_planned") return tr("mirror.notice_issue_not_planned");
      if (e.result === "duplicate") return tr("mirror.notice_issue_duplicate");
      return e.result === "unspecified" ? tr("mirror.notice_issue_closed") : null;
    case "issue.reopened":
      return tr("mirror.notice_issue_reopened");
    case "issue.labeled":
      return tr("mirror.notice_issue_labeled");
    case "discussion.answered":
      return tr("mirror.notice_discussion_answered");
    case "jira.status.changed":
      if (e.result === "changed") return tr("mirror.notice_jira_changed");
      return e.result === "reached" ? tr("mirror.notice_jira_reached") : null;
    case "jira.resolved":
      return tr("mirror.notice_jira_resolved");
    case "github.release.published":
      if (e.result === "release") return tr("mirror.notice_release");
      return e.result === "pre-release" ? tr("mirror.notice_prerelease") : null;
    case "github.tag.created":
      return tr("mirror.notice_tag");
    case "status.degraded":
      return tr("mirror.notice_status_degraded");
    case "status.recovered":
      return tr("mirror.notice_status_recovered");
    case "status.incident.resolved":
      return tr("mirror.notice_status_incident");
    case "fleet.session.idle":
      return tr("mirror.notice_session_idle");
    case "fleet.session.stopped":
      return tr("mirror.notice_session_stopped");
    case "fleet.quota.reopened":
      return tr("mirror.notice_session_quota");
    case "watch.ended":
      return tr("mirror.notice_watch_ended");
    default:
      // A member's own watch source (ext.<name>) names its types itself: they are shown as they are.
      return e.source.startsWith("ext.") && e.type.startsWith(e.source + ".")
        ? tr("mirror.notice_ext", { source: e.source.slice(4), type: e.type.slice(e.source.length + 1) })
        : eventText(e);
  }
}

const ROLE_KEYS = {
  run: "mirror.notice_role_run",
  job: "mirror.notice_role_job",
  step: "mirror.notice_role_step",
  closer: "mirror.notice_role_closer",
  linked: "mirror.notice_role_linked",
  label: "mirror.notice_role_label",
  labels: "mirror.notice_role_labels",
  status: "mirror.notice_role_status",
  resolution: "mirror.notice_role_resolution",
  tag: "mirror.notice_role_tag",
  release: "mirror.notice_role_release",
  component: "mirror.notice_role_component",
  incident: "mirror.notice_role_incident",
  discussion: "mirror.notice_role_discussion",
  comment: "mirror.notice_role_comment",
  reply: "mirror.notice_role_reply",
  answer: "mirror.notice_role_answer",
} as const;

// The states of the status pages' components and incidents. Any other is shown as it is.
const STATE_KEYS = {
  degraded_performance: "mirror.notice_state_degraded",
  partial_outage: "mirror.notice_state_partial",
  major_outage: "mirror.notice_state_major",
  under_maintenance: "mirror.notice_state_maintenance",
  investigating: "mirror.notice_state_investigating",
  identified: "mirror.notice_state_identified",
  monitoring: "mirror.notice_state_monitoring",
  resolved: "mirror.notice_state_resolved",
  postmortem: "mirror.notice_state_postmortem",
} as const;

const own = <T extends object>(map: T, key: string): T[keyof T] | undefined =>
  Object.hasOwn(map, key) ? map[key as keyof T] : undefined;

const timeText = (at: string | undefined) => (at && Number.isFinite(Date.parse(at)) ? fmtDateTime(at) : undefined);

// The sources whose items need no role: the names of checks and reviewers, and a member's own source.
const plainItems = (source: string) => ["github", "bitbucket", "gitlab", "gitea"].includes(source) || source.startsWith("ext.");

/** watchItem is one item in words, or null for one this Console cannot word. An event an older Agent
 *  saved before an update has no roles, only English text with the role in it. */
function watchItem(i: NoticeItem, source: string): LineItem | null {
  if (!i.role && !plainItems(source)) return null;
  const href = safeWatchUrl(i.url, source === "teams" ? source : undefined);
  if (i.role === "mention") return { text: i.text, note: timeText(i.at), open: href };
  const label = i.role ? own(ROLE_KEYS, i.role) : undefined;
  if (i.role && !label) return null;
  const state = i.state ? own(STATE_KEYS, i.state) : undefined;
  return { label: label && tr(label), text: i.text, href, note: state ? tr(state) : i.state };
}

/** The events that stand for a list: how many there are, and what to say when some may be missing. */
const LISTS = {
  "teams.mention": { count: "mirror.notice_mentions", missed: "mirror.notice_mentions_missed" },
  "issue.commented": { count: "mirror.notice_issue_comments", missed: "mirror.notice_discussions_missed" },
  "issue.commented.any": { count: "mirror.notice_issue_comments", missed: "mirror.notice_discussions_missed" },
  "discussion.created": { count: "mirror.notice_discussions", missed: "mirror.notice_discussions_missed" },
  "discussion.commented": { count: "mirror.notice_discussion_posts", missed: "mirror.notice_discussions_missed" },
} as const;

const SERVICES: Record<string, string> = { github: "GitHub", bitbucket: "Bitbucket", jira: "Jira", confluence: "Confluence" };

/** watchLines words one event of a watch, or returns none for one this Console does not know. */
function watchLines(e: NoticeEvent): NoticeLine[] {
  // Without the tag's name the card would say less than the text does.
  if ((e.type === "github.tag.created" || e.type === "github.release.published") && !e.items?.some((i) => i.role === "tag")) return [];
  const icon = e.source === "fleet" ? "comment-discussion" : sourceIcon(e.source);
  const items: LineItem[] = [];
  for (const i of e.items ?? []) {
    const item = watchItem(i, e.source);
    if (!item) return [];
    items.push(item);
  }
  const more = e.more && e.more > 0 ? e.more : 0;
  if (more) items.push({ text: tr("mirror.notice_more", { count: more }) });
  const name = e.name || (e.source === "status" && e.ref ? (own(SERVICES, e.ref) ?? e.ref) : e.ref) || timeText(e.at);
  const ref = !name
    ? undefined
    : e.source === "fleet"
      ? { session: name }
      : { text: name, href: safeWatchUrl(e.url, e.source) };
  const list = own(LISTS, e.type);
  if (list) {
    if (e.result && e.result !== "incomplete") return [];
    const lines: NoticeLine[] = [];
    if (items.length > 0) lines.push({ icon, text: tCount(list.count, (e.items ?? []).length + more), ref, items });
    if (e.result === "incomplete")
      lines.push({ icon: "warning", text: tr(list.missed), ref: items.length > 0 ? undefined : ref, items: [] });
    return lines;
  }
  const text = watchText(e);
  return text ? [{ icon, text, ref, items }] : [];
}

/** noticeLines words a notice, or returns none for one this Console does not know in full (a newer
 *  Agent's kind or event type): the turn then shows its text, rather than a card with a gap. */
export function noticeLines(n: Notice): NoticeLine[] {
  const sessions = (n.sessions ?? []).map((session) => ({ session }));
  const detail = n.detail ? [{ text: n.detail }] : [];
  switch (n.kind) {
    case "stalled-tree":
      return [{ icon: "clock", text: tr("mirror.notice_stalled", { minutes: n.minutes ?? 0 }), items: sessions }];
    case "background-done":
      return [{ icon: "check", text: tr("mirror.notice_background"), items: [] }];
    case "limit-resume":
      return [{ icon: "sync", text: tr("mirror.notice_limit_resume"), items: [] }];
    case "af-mcp-missing":
      return [
        {
          icon: "warning",
          text: tr(sessions.length ? "mirror.notice_af_missing_child" : "mirror.notice_af_missing_self"),
          items: [...sessions, ...detail],
        },
      ];
    case "shared-copy":
      return [{ icon: "repo-forked", text: tr("mirror.notice_shared_copy"), items: sessions }];
    case "pr-feedback": {
      const lines: NoticeLine[] = [];
      for (const e of n.events ?? []) {
        const text = eventText(e);
        if (!text) return [];
        lines.push({
          icon: "git-pull-request",
          text,
          ref: e.ref ? { text: e.ref, href: safeWatchUrl(e.url, e.source) } : undefined,
          items: (e.items ?? []).map((i) => ({ text: i.text, href: safeWatchUrl(i.url) })),
        });
      }
      return lines;
    }
    case "watch": {
      const lines: NoticeLine[] = [];
      for (const e of n.events ?? []) {
        const said = watchLines(e);
        if (said.length === 0) return [];
        lines.push(...said);
      }
      const last = lines[lines.length - 1];
      last?.items.push(...sessions.map((s) => ({ ...s, label: tr("mirror.notice_role_requester") })));
      return lines;
    }
    default:
      return [];
  }
}

function MaybeLink({ text, href }: Linked) {
  if (!href) return <span>{text}</span>;
  return (
    <a href={href} target="_blank" rel="noopener noreferrer">
      {text}
    </a>
  );
}

/** NoticeSession names a session by its title, opening its chat. One the list no longer has, or any
 *  session for a reader who is not the owner, is its name as text. */
function NoticeSession({ name, refs }: { name: string; refs?: boolean }) {
  const title = useSessionsStore((st) => {
    const s = refs ? st.sessions.find((x) => x.name === name) : undefined;
    return s ? displayName(s) : null;
  });
  if (title === null) return <span>{name}</span>;
  return (
    <button type="button" className="mt-notice-session" title={name} onClick={() => openSessionChat(name)}>
      {title}
    </button>
  );
}

export function NoticeCard({
  lines,
  sessionRefs,
  children,
}: {
  lines: NoticeLine[];
  sessionRefs?: boolean;
  /** The full text given to the agent. */
  children: ReactNode;
}) {
  useT();
  const [open, setOpen] = useState(false);
  return (
    <div className="mt-notice">
      {lines.map((l, i) => (
        <div className="mt-notice-line" key={i}>
          <Icon name={l.icon} />
          <div className="mt-notice-what">
            <span>{l.text}</span>
            {l.ref && (
              <span className="mt-notice-ref">
                {"session" in l.ref ? <NoticeSession name={l.ref.session} refs={sessionRefs} /> : <MaybeLink {...l.ref} />}
              </span>
            )}
            {l.items.length > 0 && (
              <ul className="mt-notice-items">
                {l.items.map((it, k) => (
                  <li key={k}>
                    {it.label && <span className="mt-notice-label">{it.label}</span>}
                    {"session" in it ? (
                      <NoticeSession name={it.session} refs={sessionRefs} />
                    ) : (
                      <>
                        <MaybeLink text={it.text} href={it.href} />
                        {it.note && <span className="mt-notice-note">{it.note}</span>}
                        {it.open && (
                          <a className="mt-notice-open" href={it.open} target="_blank" rel="noopener noreferrer">
                            {tr("mirror.notice_open_post")}
                          </a>
                        )}
                      </>
                    )}
                  </li>
                ))}
              </ul>
            )}
          </div>
        </div>
      ))}
      <section className={"mt-notice-full mirror-disclosure" + (open ? " mirror-disclosure--open" : "")}>
        <button type="button" className="mt-notice-toggle" aria-expanded={open} onClick={() => setOpen(!open)}>
          <Icon name={open ? "chevron-down" : "chevron-right"} />
          <span>{tr("mirror.notice_full_text")}</span>
        </button>
        <DisclosureContent open={open} className="mt-notice-text">
          {children}
        </DisclosureContent>
      </section>
    </div>
  );
}
