// transcript/NoticeCard — an Agent notice in words for the member.
//
// The turn's text is written for the model: header tokens, ids and instructions, in English. The
// card says what happened from the data the Agent recorded beside it (Turn.notice), and keeps that
// text one click away. It never reads the text: rewording a notice must not change the card.

import { useRef, useState, type ReactNode } from "react";
import { Icon } from "../../../ui/Icon.tsx";
import { t as tr, tCount, useT } from "../../../lib/i18n/index.ts";
import { displayName } from "../../../lib/sessionview.ts";
import { useSessionsStore } from "../../sessions/store.ts";
import { openSessionChat } from "../../sessions/open.ts";
import { safeWatchUrl } from "../parts/WatchesPanel.tsx";
import { DisclosureContent } from "./blocks.tsx";
import type { Notice, NoticeEvent } from "./types.ts";

/** One thing that happened, and what it happened to. `href` has passed safeWatchUrl. */
export interface NoticeLine {
  icon: string;
  text: string;
  ref?: { text: string; href?: string };
  items: Array<{ text: string; href?: string } | { session: string }>;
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
    default:
      return [];
  }
}

function MaybeLink({ text, href }: { text: string; href?: string }) {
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
  const head = useRef<HTMLButtonElement>(null);
  return (
    <div className="mt-notice">
      {lines.map((l, i) => (
        <div className="mt-notice-line" key={i}>
          <Icon name={l.icon} />
          <div className="mt-notice-what">
            <span>{l.text}</span>
            {l.ref && (
              <span className="mt-notice-ref">
                <MaybeLink {...l.ref} />
              </span>
            )}
            {l.items.length > 0 && (
              <ul className="mt-notice-items">
                {l.items.map((it, k) => (
                  <li key={k}>{"session" in it ? <NoticeSession name={it.session} refs={sessionRefs} /> : <MaybeLink {...it} />}</li>
                ))}
              </ul>
            )}
          </div>
        </div>
      ))}
      <section className={"mt-notice-full mirror-disclosure" + (open ? " mirror-disclosure--open" : "")}>
        <button type="button" ref={head} className="mt-notice-toggle" aria-expanded={open} onClick={() => setOpen(!open)}>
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
