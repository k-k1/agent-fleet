// WorkCard — one work item or pull request in the lane view (ADR 0143). A different card from
// SessionCard, with the same state chip, session menu and open-beside click.
//
// The board writes nothing (decision 7). Every control leads to a path that already exists: the
// work item panel (start a session, unlink one, open the pull request, Merge), the tracker's page,
// or a session. The card itself is not clickable: it holds several targets.
import { useRef, useState } from "react";
import type { MouseEvent } from "react";
import { Icon } from "../../ui/Icon.tsx";
import { StateIcon } from "../../ui/WorkSpinner.tsx";
import { Button } from "../../ui/Button.tsx";
import { placeFixed } from "../../lib/placeFixed.ts";
import { useT } from "../../lib/i18n/index.ts";
import { useSharedNow } from "../../lib/useNow.ts";
import { kindClasses, kindIcon, kindLabel } from "../../lib/sessionkind.ts";
import { displayName, stateClass, stateInfo } from "../../lib/sessionview.ts";
import { agentOf } from "../../agents/registry.ts";
import { isContextMenuKey, menuAnchor } from "../project/contextMenuKey.ts";
import { openSessionFromList } from "../sessions/open.ts";
import { SessionMenu } from "../sessions/SessionMenu.tsx";
import type { SessionActions } from "../sessions/useSessionActions.tsx";
import { CHECK_ICON, LINK_ROLE_ICON, PR_FLAG_ICON, PR_ICON, prChecksWordKey } from "../sessions/sessionLinks.ts";
import type { PRFlag } from "../sessions/sessionLinks.ts";
import { JiraWorkTypeIcon } from "../workitems/JiraWorkTypeIcon.tsx";
import { openWorkItemRef } from "../workitems/openUrl.ts";
import { isOpenPR } from "./board.ts";
import type { BoardOnlooker, BoardPR } from "./board.ts";
import { asOfText, boardItemURL, boardPRURL } from "./laneView.ts";
import type { LaneEntry } from "./laneView.ts";
import { isForgeProvider, reposOfForgeItem } from "../workitems/pageUrl.ts";
import { useReposStore } from "../repos/store.ts";
import { shortKey } from "../workitems/read.ts";
import type { WorkItem } from "../workitems/read.ts";
import type { Session } from "../../types/session.ts";
import "../workitems/workitems.css";

interface Opening {
  /** Where a plain click on a session leads: beside the board, or into this pane (phone). */
  beside: boolean;
  running: boolean;
}

interface WorkCardProps extends Opening {
  entry: LaneEntry;
  items: WorkItem[];
  actions: SessionActions;
}

export function WorkCard({ entry, items, beside, running, actions }: WorkCardProps) {
  const tr = useT();
  // Today's times carry no date, so the card must notice midnight with nothing else changing.
  const now = useSharedNow();
  const { card, verdict } = entry;
  const url = boardItemURL(card, items);
  const open = () => openWorkItemRef({ provider: card.provider, key: card.key }, url ?? "");
  const title = card.title || card.key;
  // Offered only where the panel it opens can start one: a GitLab or Gitea / Forgejo item needs a
  // working copy of its own repository.
  const repos = useReposStore((s) => s.repos);
  const startable =
    !isForgeProvider(card.provider) ||
    reposOfForgeItem({ provider: card.provider, key: card.key, url: url ?? "" }, repos).some((r) => !r.worktree);
  return (
    <article
      className={"ui-card ovw-card ovw-wcard" + (verdict.lane === "needs_you" ? " ovw-wcard--needs" : "")}
      aria-label={`${card.key} ${card.title}`.trim()}
    >
      <header className="ovw-head">
        {card.provider === "jira" ? (
          <JiraWorkTypeIcon type={card.item?.type} />
        ) : (
          <Icon name={card.type === "pr" ? "git-pull-request" : "issues"} />
        )}
        <button type="button" className="ovw-wtitle" title={tr("ovw.board.open_item", { key: card.key, title: card.title })} onClick={open}>
          {title}
        </button>
        {url && <ExternalLink url={url} name={card.key} />}
      </header>
      {title !== card.key && <div className="ovw-wkey">{card.key}</div>}
      {card.prs.map((pr) => (
        <PRRow
          key={`${pr.provider}:${pr.key}`.toLowerCase() + pr.url}
          pr={pr}
          own={card.type === "pr"}
          merge={verdict.lane === "ready" && pr.ready}
        />
      ))}
      {card.sessions.map((s) => (
        <BoardSession key={s.name} s={s} beside={beside} running={running} actions={actions} />
      ))}
      {card.onlookers.length > 0 && (
        <div className="ovw-wonlookers">
          {card.onlookers.map((o) => (
            <Onlooker key={o.session.name} onlooker={o} beside={beside} running={running} />
          ))}
        </div>
      )}
      {(verdict.lane === "todo" || verdict.asOf !== null) && (
        <footer className="ovw-wfoot">
          {verdict.lane === "todo" && startable && (
            <Button small title={tr("ovw.board.start_hint")} onClick={open}>
              {tr("ovw.board.start")}
            </Button>
          )}
          {/* No time, no line: never an invented one (ADR 0143 decision 6). */}
          {verdict.asOf !== null && (
            <span className="ovw-wasof" title={tr("ovw.board.as_of_hint")}>
              {tr("ovw.board.as_of", { at: asOfText(verdict.asOf, now) })}
            </span>
          )}
        </footer>
      )}
    </article>
  );
}

function ExternalLink({ url, name }: { url: string; name: string }) {
  const tr = useT();
  const label = tr("ovw.board.open_external", { key: name });
  return (
    <a className="ovw-wext" href={url} target="_blank" rel="noreferrer noopener" title={label} aria-label={label}>
      <Icon name="link-external" />
    </a>
  );
}

/** own: the card is this pull request, so its head already carries the title and the link. merge
 * offers the way to the panel's Merge button. The panel decides whether that button is
 * there and enabled: the lane's `ready` is not its test. */
function PRRow({ pr, own, merge }: { pr: BoardPR; own: boolean; merge: boolean }) {
  const tr = useT();
  const url = boardPRURL(pr);
  const open = () => openWorkItemRef({ provider: pr.provider, key: pr.key }, url ?? "");
  // A state the board knows no name for (never observed, or only "over") gets the plain icon.
  const state = pr.state === "" || pr.state === "ended" ? null : pr.state;
  const ci = isOpenPR(pr) ? pr.checks : "";
  const flags: PRFlag[] = !isOpenPR(pr)
    ? []
    : [...(pr.changesRequested ? (["changes"] as const) : []), ...(pr.conflict ? (["conflict"] as const) : [])];
  const label =
    pr.key +
    (state ? ` — ${tr(`srow.pr_state.${state}`)}` : "") +
    (ci ? tr(prChecksWordKey(pr, ci)) : "") +
    flags.map((f) => tr(`srow.pr_flag.${f}`)).join("");
  const num = shortKey(pr.key);
  return (
    <div className="ovw-wpr">
      <button type="button" className={"sess-pr" + (state ? " pr-" + state : "")} title={label} aria-label={label} onClick={open}>
        <Icon name={state ? PR_ICON[state] : "git-pull-request"} />
        {num}
        {ci && <Icon name={CHECK_ICON[ci]} className={"sess-pr-ci ci-" + ci} />}
        {flags.map((f) => (
          <Icon key={f} name={PR_FLAG_ICON[f]} className={"sess-pr-flag flag-" + f} />
        ))}
      </button>
      <span className="ovw-wpr-title" title={own ? undefined : pr.title}>
        {own ? "" : pr.title}
      </span>
      {!own && url && <ExternalLink url={url} name={num} />}
      {merge && (
        <Button small title={tr("ovw.board.merge_hint")} onClick={open}>
          {tr("ovw.board.merge")}
        </Button>
      )}
    </div>
  );
}

const newPaneClick = (e: MouseEvent) => e.ctrlKey || e.metaKey || e.button === 1;

/** A driving session: the grid card's state chip, menu and click, on one line. */
function BoardSession({ s, beside, running, actions }: Opening & { s: Session; actions: SessionActions }) {
  const tr = useT();
  // An element anchor is read at every placement: the card may move to another lane under an
  // open menu. A right-click keeps the pointer's spot.
  const [menuAt, setMenuAt] = useState<{ x: number; y: number } | "button" | "key" | null>(null);
  const menuBtnRef = useRef<HTMLButtonElement>(null);
  const openBtnRef = useRef<HTMLButtonElement>(null);
  const st = stateInfo(s);
  const inert = !s.alive && s.resumable === false && !agentOf(s.kind).caps.transcript;
  const openIt = (newPane: boolean) => {
    if (!inert) openSessionFromList(s, newPane || beside, running);
  };
  const name = displayName(s);
  return (
    <div
      className="ovw-wsess"
      onContextMenu={(e) => {
        // The portal'd menu's own events arrive here through React's tree.
        if (!e.currentTarget.contains(e.target as Node)) return;
        e.preventDefault();
        setMenuAt({ x: e.clientX, y: e.clientY });
      }}
    >
      <button
        type="button"
        ref={openBtnRef}
        className="ovw-wsess-open"
        aria-disabled={inert || undefined}
        title={`${name}\n${kindLabel(s.kind)} · ${st.text}\nID: ${s.name}`}
        onClick={(e) => openIt(newPaneClick(e))}
        onAuxClick={(e) => {
          if (e.button !== 1) return;
          e.preventDefault();
          openIt(true);
        }}
        onKeyDown={(e) => {
          if (!isContextMenuKey(e)) return;
          e.preventDefault();
          setMenuAt("key");
        }}
      >
        <span className={"sess-kic " + kindClasses(s.kind, "sess-kic")}>
          <Icon name={kindIcon(s.kind)} />
        </span>
        <span className="ovw-wsess-name">{name}</span>
        <span className={stateClass("session-state", st.cls)}>
          <StateIcon state={st} seed={s.name} /> {st.text}
        </span>
      </button>
      <button
        type="button"
        className="ui-btn ui-btn-ghost ui-iconbtn"
        title={tr("srow.menu")}
        aria-label={tr("srow.menu")}
        ref={menuBtnRef}
        onClick={() => setMenuAt((m) => (m ? null : "button"))}
      >
        <Icon name="ellipsis" />
      </button>
      <SessionMenu
        s={s}
        actions={actions}
        running={running}
        open={menuAt !== null}
        place={(el) => {
          // A card folded away has no box: the open menu stays where it was.
          if (typeof menuAt === "string" && menuBtnRef.current?.closest("[hidden]")) return;
          if (menuAt === "button") {
            const a = menuBtnRef.current?.getBoundingClientRect();
            if (a) placeFixed(el, a.right - el.offsetWidth, a.bottom + 2);
          } else if (menuAt === "key") {
            if (!openBtnRef.current) return;
            const a = menuAnchor(openBtnRef.current);
            placeFixed(el, a.x, a.y);
          } else if (menuAt) {
            placeFixed(el, menuAt.x, menuAt.y);
          }
        }}
        keepOpenRefs={[menuBtnRef]}
        onClose={() => setMenuAt(null)}
      />
    </div>
  );
}

/** A session that only watches or reviews the item: shown, and moves nothing. */
function Onlooker({ onlooker, beside, running }: Opening & { onlooker: BoardOnlooker }) {
  const tr = useT();
  const { session, role } = onlooker;
  const label = tr("ovw.board.onlooker", { session: displayName(session), role: tr(`srow.link_role.${role}`) });
  return (
    <button
      type="button"
      className="sess-item"
      title={label}
      aria-label={label}
      onClick={(e) => openSessionFromList(session, newPaneClick(e) || beside, running)}
      onAuxClick={(e) => {
        if (e.button !== 1) return;
        e.preventDefault();
        openSessionFromList(session, true, running);
      }}
    >
      <Icon name={LINK_ROLE_ICON[role]} />
      <span className="ovw-wonlooker-name">{displayName(session)}</span>
    </button>
  );
}
