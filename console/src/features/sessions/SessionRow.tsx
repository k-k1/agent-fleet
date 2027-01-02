// SessionRow — one single-line session row plus its ⋯/right-click menu: a
// kind-colored leading icon, the title, and a compact state chip (icon-only for
// the calm states; question/plan/permission keep their text — they demand the
// user). Renders in the flat "other" list AND under each working-copy node of
// the project tree. Self-contained: it owns its menu open state (outside-click /
// Escape dismiss) and reads pane-hover + layout itself.
// Lifecycle ops come from useSessionActions; the menu items themselves live in
// SessionMenu, shared with the tabbed grid's tab right-click.
import { useRef, useState } from "react";
import type { CSSProperties, ReactNode } from "react";
import { Icon } from "../../ui/Icon.tsx";
import { useProjectLabel } from "../projects/useLeftProjects.ts";
import { StateIcon } from "../../ui/WorkSpinner.tsx";
import { placeFixed } from "../../lib/placeFixed.ts";
import { usePaneHover } from "../../lib/panehover.tsx";
import { kindClasses, kindIcon, kindLabel } from "../../lib/sessionkind.ts";
import { useT } from "../../lib/i18n/index.ts";
import { useCloseOnAnchorScroll } from "../../lib/useCloseOnAnchorScroll.ts";
import { stateClass, displayName, stateInfo, exitLabel, remainingShort } from "../../lib/sessionview.ts";
import { agentOf } from "../../agents/registry.ts";
import { useLayoutStore } from "../../layout/store.ts";
import { ordClass } from "../../layout/badges.ts";
import { useTtsStore } from "../../core/store/tts.ts";
import { lineageColorOf } from "../../lib/project.ts";
import { useSessionsStore } from "./store.ts";
import { openSessionByName, openSessionFromList } from "./open.ts";
import { useSessionUI } from "./ui.ts";
import { SessionMenu } from "./SessionMenu.tsx";
import { SessionLinks, hasSessionLinks } from "./SessionLinks.tsx";
import { offersMergedTidy } from "./sessionLinks.ts";
import { useMySharesStore } from "../sharing/store.ts";
import { useSessionUnread } from "../notifications/unread.ts";
import { isWaiting } from "./waiting.ts";
import type { SessionActions } from "./useSessionActions.tsx";
import type { Session } from "../../types/session.ts";

interface SessionRowProps {
  s: Session;
  selected: boolean;
  /** Panes showing this session (ordinal badges); empty when unsplit. */
  opens: { ordinal: number; id: string }[];
  /** True when the layout is split (badges/cross-highlight are dormant otherwise). */
  multi: boolean;
  running: boolean;
  actions?: SessionActions;
  /** History-only rail used while the workspace agent is unavailable. */
  readOnly?: boolean;
  /** aria-level of the treeitem. The wrapper elements carry no role, so the browser cannot derive
   * the level from the DOM nesting; a caller inside a `role="tree"` passes it. */
  level?: number;
  /** Custom presentation inside the row button, preserving its selection and menu behavior. */
  presentation?: { content: ReactNode; tooltip: string };
}

export function SessionRow({ s, selected, opens, multi, running, actions, readOnly = false, presentation, level }: SessionRowProps) {
  const setActive = useLayoutStore((st) => st.setActive);
  const { hover, setHover } = usePaneHover();
  const tr = useT();
  const menuRef = useRef<HTMLDivElement>(null);
  const menuBtnRef = useRef<HTMLButtonElement>(null);
  const rowRef = useRef<HTMLLIElement>(null);
  const [menuOpen, setMenuOpen] = useState(false);
  useCloseOnAnchorScroll(rowRef, menuOpen, () => setMenuOpen(false));
  const myShares = useMySharesStore((st) => st.shares);
  const isShared = myShares.some((sh) => sh.scope.type === "session" && sh.scope.key === s.name);

  const dead = !s.alive && s.resumable === false; // dir gone → can't resume
  // A dir-missing session keeps its transcript (stored under the agent's home,
  // e.g. ~/.claude, not in the deleted working dir), so a chat-capable one still
  // opens read-only history — only resume is gone. inert = truly non-clickable
  // (no transcript to show and can't resume): those stay grayed/disabled.
  const historyOnly = dead && agentOf(s.kind).caps.transcript;
  const inert = dead && !historyOnly;
  const open = opens.length > 0;
  const hl = open && hover?.session === s.name;
  const st = stateInfo(s);
  // For a stopped session that ended abnormally, the reason detail (OOM / crash) rides
  // the row tooltip alongside the resume hint.
  const ex = !s.alive ? exitLabel(s) : null;
  // question/plan/permission want the user — keep their text, and so does a handoff nobody
  // has launched (the session is done; the next step is a press away and shows up nowhere
  // else). Everything else (waiting for input / running / stopped …) collapses to an
  // icon-only chip; the text moves to title.
  // An input that never reached the CLI keeps its text too: the row reads idle otherwise.
  // A stopped row with a booked auto-resume keeps its text too (just the clock, st.short).
  const loud = st.cls.includes("question") || st.cls.includes("handoff") || st.cls.includes("resume") || st.cls.includes("undelivered");
  // Whether this session's answer is being read aloud. Mirror narration, summaries and
  // session notifications all put the originating session name into the tts store; a
  // pending synthesis (preparing) counts too.
  const speaking = useTtsStore((t) => t.sessionName === s.name && (t.speaking || t.preparing));
  // Spawn lineage (ADR 0073): a 2px spine in the family's colour, so a parent and the
  // sessions it raised read as one group wherever they sit — including the two places
  // the tree's nesting cannot reach, a child started in ANOTHER repository and a family
  // that shares one working copy (no worktree, so nothing to nest). "" for a session
  // with no family. The selector returns the colour string, so a row only re-renders
  // when its own family colour changes. A stripe, never a fill: hover / selection /
  // the active row and the working-set dimming all own the row's background.
  const lineage = useSessionsStore((st) => lineageColorOf(st.sessions, s.name));
  // An unseen notification for this session (the notification center's own unread flag,
  // per member and shared across devices). Clears the moment the session is shown in a
  // visible pane, so the dot means "something came back and nobody has looked".
  const unread = useSessionUnread(s.name);
  // Waiting on this person's answer (#1057): rings the whole row, the loudest thing in the rail,
  // because unlike the unread dot it does not clear by looking — only by answering.
  const needsYou = isWaiting(s);
  // The branch's PR and the session's listening ports (#1062), on a second line of their own.
  const links = hasSessionLinks(s, running);
  // Every PR of the session merged and nothing going on in it (#3131): offer to archive it,
  // never do it unasked. Not on a read-only row, and not while the workspace is stopped, when
  // the archive cannot reach the Agent.
  const projectName = useProjectLabel(s.projectId);
  const tidy = !readOnly && running && actions && offersMergedTidy(s) ? () => void actions.archiveMerged(s) : undefined;

  return (
    <li
      ref={rowRef}
      // In a tree (a level was given) a listitem around the treeitem would hide its level; in the
      // plain history list the item stays a listitem, as it was.
      role={level !== undefined ? "presentation" : undefined}
      className={
        "sess-row" +
        (presentation ? " term-card-row" : "") +
        (selected ? " sess-row--active" : "") +
        (hl ? " hover" : "") +
        (s.alive ? "" : " sess-row--stopped") +
        (inert ? " sess-row--dead" : "") +
        (lineage ? " lineage" : "") +
        (needsYou ? " sess-needs-you" : "") +
        (unread ? " sess-unread" : "") +
        (links || projectName || s.movedTo || s.moving ? " sess-has-links" : "")
      }
      style={lineage ? ({ "--sess-lineage": lineage } as CSSProperties) : undefined}
      onMouseEnter={open ? () => setHover({ session: s.name }) : undefined}
      onMouseLeave={open ? () => setHover(null) : undefined}
      // Right-click opens the same ⋯ menu (open on the trailing contextMenu event
      // so the outside-click listener doesn't immediately close it).
      onContextMenu={(e) => {
        if (readOnly) return;
        e.preventDefault();
        setMenuOpen(true);
      }}
    >
      <button
        type="button"
        className="sess-btn"
        data-rail-row=""
        role="treeitem"
        aria-level={level}
        title={
          // Full display name first — the row ellipsizes it in the narrow rail.
          (presentation?.tooltip ?? displayName(s)) +
          "\n" +
          (inert
            ? tr("srow.cant_resume")
            : historyOnly
              ? tr("srow.history_only")
              : !s.alive
                ? (ex ? ex.hint + "\n" : "") +
                  tr("srow.stopped_hint")
                : (s.dir || "") + (s.subdir ? "/" + s.subdir : "") + tr("srow.open_pane_suffix")) +
          `\n${kindLabel(s.kind)} · ${st.text}\nID: ${s.name}`
        }
        aria-disabled={inert || undefined}
        // openSessionFromList is the single source of truth for where a row leads: alive =
        // mirror/terminal, stopped = read-only history, a stopped session with no transcript
        // = terminal replay. The command palette's session rows call the same function.
        onClick={(e) => {
          openSessionFromList(s, e.ctrlKey || e.metaKey, running);
        }}
        onMouseDown={(e) => e.button === 1 && e.preventDefault()}
        onAuxClick={(e) => {
          if (e.button !== 1) return;
          e.preventDefault();
          openSessionFromList(s, true, running);
        }}
      >
        {/* Leading kind icon: color says claude/codex/… so the text tag is gone. It also
            carries the unread dot — a notification for this session that nobody has opened
            yet. Pinned to the icon's corner instead of taking a column of its own: the rail
            is narrow, and a leading dot would indent the unread rows alone and break the
            icon alignment down the list. */}
        <span className="sess-kic-wrap">
          <span className={"sess-kic " + kindClasses(s.kind, "sess-kic")} title={kindLabel(s.kind)}>
            <Icon name={kindIcon(s.kind)} />
          </span>
          {unread && <span className="unread-dot" role="img" aria-label={tr("noti.unread_session")} title={tr("noti.unread_session")} />}
        </span>
        {presentation?.content ?? <span className="sess-l1">{displayName(s)}</span>}
        {/* Branch drift: the working copy left the branch this session started
            on — the agent's tree may be swapped out under it. */}
        {s.branchDrift && (
          <span
            className="sess-drift"
            title={tr("srow.branch_switched", { from: s.branch ?? "", to: s.currentBranch ?? "" })}
          >
            <Icon name="warning" /> {s.currentBranch}
          </span>
        )}
        {speaking && (
          <Icon name="unmute" className="sess-speaking" title={tr("srow.speaking")} />
        )}
        {/* Deletion lock (docs/log/45): the lock badge, so the row itself says why delete
            is unavailable. */}
        {/* Bound to an image studio (ADR 0100 decision 10): the row opens the studio pane. */}
        {s.studio && <Icon name="wand" className="sess-studio" title={tr("srow.studio_badge")} />}
        {/* Launched from the member inbox (ADR 0111 decision 3): whose request this work is. */}
        {s.inboxOrigin && (
          <Icon name="inbox" className="sess-inbox-origin" title={tr("inbox.session_origin_badge", { who: s.inboxOrigin.sender })} />
        )}
        {s.locked && <Icon name="lock" className="sess-lock" title={tr("srow.locked_badge")} />}
        {/* Keep-awake pin (docs/log/75): shown only while the deadline is still live. An
            expired pin left on the badge would let the user believe they are still
            protected, so the clock is checked on the render side too. */}
        {remainingShort(s.keepAwakeUntil) && (
          <Icon
            name="debug-pause"
            className="sess-awake"
            title={tr("srow.keep_awake_badge", { left: remainingShort(s.keepAwakeUntil) })}
          />
        )}
        {/* Stop-after-turn arm (docs/log/85). The arm is usually set from inside the
            conversation, where the only trace is a sentence in a transcript nobody is
            watching — so the row is where a user who did not ask for it finds out, and the
            menu right here is how they take it back. The server drops an expired arm from the
            wire, so its presence alone means a stop is still coming. */}
        {s.alive && s.stopAfterTurnAt && (
          <Icon name="debug-stop" className="sess-stoparm" title={tr("srow.stop_after_turn_badge")} />
        )}
        {/* Spend budget (#1054): stopped because the estimate reached the cap. The menu's
            "raise and resume" is the way back. */}
        {!s.alive && s.spendCapHitAt && (
          <Icon name="pulse" className="sess-budget" title={tr("srow.budget_paused_hint")} />
        )}
        {isShared && <Icon name="broadcast" className="sess-shared" title={tr("srow.shared_badge")} />}
        <span className={stateClass("session-state", st.cls) + (loud ? "" : " mini")} title={st.text}>
          <StateIcon state={st} seed={s.name} />
          {/* The rail is narrow, so a chip whose wording names both the run state and what is
              waiting shows its short form here and keeps the full one in the tooltip. */}
          {loud && <> {st.short ?? st.text}</>}
        </span>
      </button>
      {/* Ordinal badges: pane numbers for a session shown in ≥1 panes; click
          focuses that pane. Only while split. */}
      {multi && opens.length > 0 && (
        <div className="sess-ords">
          {opens.map((o) => (
            <button
              key={o.id}
              type="button"
              className={"rail-ord " + ordClass(o.ordinal)}
              title={tr("common.focus_pane", { ordinal: o.ordinal })}
              onClick={(e) => {
                e.stopPropagation();
                setActive(o.id);
              }}
              onMouseEnter={() => setHover({ session: s.name, paneId: o.id })}
              onMouseLeave={() => setHover(null)}
            >
              {o.ordinal}
            </button>
          ))}
        </div>
      )}
      {!readOnly && actions && (
        <div className="sess-menu-wrap" ref={menuOpen ? menuRef : undefined}>
          <button type="button" className="sess-menu-btn" title={tr("srow.menu")} ref={menuBtnRef} onClick={() => setMenuOpen((v) => !v)}>
            <Icon name="ellipsis" />
          </button>
          <SessionMenu
            s={s}
            actions={actions}
            running={running}
            open={menuOpen}
            // Anchored under the ⋯ button, right-aligned to it, and clamped inside
            // the rail so a row near its foot doesn't push the menu off-screen.
            place={(el) => {
              const a = menuBtnRef.current?.getBoundingClientRect();
              if (!a) return;
              placeFixed(el, a.right - el.offsetWidth, a.bottom + 2, menuBtnRef.current?.closest<HTMLElement>(".app-rail"));
            }}
            keepOpenRefs={[menuRef]}
            onClose={() => setMenuOpen(false)}
          />
        </div>
      )}
      {projectName && (
        <div className="sess-project-line" title={tr("pjx.of_project", { name: projectName })}>
          <Icon name="project" />
          <span>{projectName}</span>
        </div>
      )}
      {links && <SessionLinks s={s} running={running} onTidy={tidy} />}
      {(s.movedTo || s.moving) && <SessionMoveLine s={s} running={running} readOnly={readOnly} />}
    </li>
  );
}

// SessionMoveLine — where a moved source's conversation went, or the move still waiting for
// retry or cancel (ADR 0115 decisions 11.4 and 11.7). Its own line, like the links: the rail is
// narrow, and this is the one thing a stopped moved row has to say. A moved source opens its
// target; a pending one opens the move dialog, which holds retry and cancel.
function SessionMoveLine({ s, running, readOnly }: { s: Session; running: boolean; readOnly: boolean }) {
  const tr = useT();
  const openMove = useSessionUI((u) => u.openMove);
  const target = s.movedTo || s.moving || "";
  const label = useSessionsStore((st) => {
    const t = st.sessions.find((x) => x.name === target);
    return t ? displayName(t) : target;
  });
  const moved = !!s.movedTo;
  const text = tr(moved ? "srow.moved_to" : "srow.moving_to", { target: label });
  const act = moved ? () => openSessionByName(target) : running && !readOnly ? () => openMove(s) : null;
  return (
    <div className={"sess-move-line" + (moved ? " moved" : " sess-move-pending")}>
      <Icon name={moved ? "arrow-right" : "warning"} />
      {act ? (
        <button type="button" className="sess-move-link" title={tr(moved ? "srow.moved_to_hint" : "srow.moving_to_hint")} onClick={act}>
          {text}
        </button>
      ) : (
        <span>{text}</span>
      )}
    </div>
  );
}
