import { parseSearchQuery } from "../../lib/searchQuery.ts";
// RepoNode — one working-copy node in the project tree: a collapsible node whose
// header is the repo row (RepoRowConnected: launch / SCM / branch / delete) and
// whose body nests the sessions running in that folder (directly — no
// "sessions" sub-header: it only duplicated the node's own fold) and the worktrees
// that hang off it. Collapsing a node hides the whole subtree — folding is how you
// focus on one project. The open state persists per folder (af-proj-<repo>). File
// browsing lives in the rail-bottom files section (FilesSection), not inside the node.
//
// The node RECURSES: a worktree's own worktrees (a child session's copy, and its
// child's) nest one level further, so a spawn chain reads as a chain. Indentation
// stops at three levels — a handoff chain has no bound and the rail is narrow — and
// past that the spine colour alone carries the relation.
import { useEffect, useId, useMemo } from "react";
import type { CSSProperties } from "react";
import { Icon } from "../../ui/Icon.tsx";
import { useSessionsStore } from "../sessions/store.ts";
import { SessionRow } from "../sessions/SessionRow.tsx";
import type { SessionActions } from "../sessions/useSessionActions.tsx";
import { RepoRowConnected } from "../repos/RepoRowConnected.tsx";
import { useRepoReveal, useReposStore } from "../repos/store.ts";
import { useActiveWorkingSet } from "../../lib/workingSetsStore.ts";
import type { RepoRailContext } from "../repos/useRepoRail.ts";
import type { Session } from "../../types/session.ts";
import { displayName } from "../../lib/sessionview.ts";
import { useShownSchedules } from "..//schedules/store.ts";
import { childNodes, placeByWorkingCopy, storedSession, sessionsActedOnInFolder, sessionsInFolder, shellPlaceKey, withoutTerminals, withoutUnattended } from "../../lib/project.ts";
import type { RepoTreeNode } from "../../lib/project.ts";
import { usePersistedOpen } from "../../lib/usePersistedOpen.ts";
import { useProjectFilter, sessionMatches } from "./filter.ts";
import { useRefIndex } from "../sessions/useRefIndex.ts";
import { useT } from "../../lib/i18n/index.ts";
import { useUnreadSessions } from "../notifications/unread.ts";
import { usePublishedHeight } from "../../lib/usePublishedHeight.ts";
import { TerminalChip } from "../terminals/TerminalChip.tsx";

/** Deepest level that still adds indentation; below it nodes stay at this inset. */
const MAX_INDENT_DEPTH = 3;

/** Folder names of every working copy below this node (its own excluded). */
const descendantFolders = (n: RepoTreeNode): string[] =>
  childNodes(n).flatMap((c) => [c.repo.name, ...descendantFolders(c)]);

interface RepoNodeProps {
  node: RepoTreeNode;
  /** 0 for a group's root; each nested worktree adds one. */
  depth: number;
  ctx: RepoRailContext;
  actions: SessionActions;
}

export function RepoNode({ node: n, depth, ctx, actions }: RepoNodeProps) {
  const r = n.repo;
  const tr = useT();
  // Ids of the two groups under this node, named by the row's aria-owns.
  const gid = useId();
  const sessId = `${gid}-sessions`;
  const kidsId = `${gid}-children`;
  const sessions = useSessionsStore((s) => s.sessions);
  const terms = parseSearchQuery(useProjectFilter((f) => f.q));
  const refs = useRefIndex();
  // What the tree draws: a session an auto-run started is the Auto-run view's, and a shell or an
  // SSM login the Terminal view's, so neither is in any count, preview or match here (stop /
  // delete read the full list through `detached`). The shells of this copy show as a count chip.
  const shownSchedules = useShownSchedules();
  const repos = useReposStore((s) => s.repos);
  // A session started through a link sits under the copy its working-copy id names.
  const wset = useActiveWorkingSet();
  const placed = useMemo(() => placeByWorkingCopy(sessions, repos, wset), [sessions, repos, wset]);
  const shown = useMemo(() => withoutTerminals(withoutUnattended(placed, shownSchedules)), [placed, shownSchedules]);
  const mine = sessionsInFolder(shown, r.name).map(storedSession);
  const below = descendantFolders(n);
  // Empty repos (no sessions anywhere under them, worktrees included) default
  // folded — an unused clone shouldn't take up rail space. The default is live
  // until the user pins a choice (see usePersistedOpen).
  const subtreeTotal = mine.length + below.reduce((c, f) => c + sessionsInFolder(shown, f).length, 0);
  const openState = usePersistedOpen(`af-proj-${r.name}`, subtreeTotal > 0);
  // Reveal-in-rail (command palette repo row): expand this node when it's the target —
  // or an ancestor of a target worktree, so the chain down to it mounts and the target
  // focuses itself — then scroll + focus the target's row. Keyed on the reveal counter
  // so a repeat reveal of the same repo still fires.
  const revealN = useRepoReveal((s) => s.n);
  useEffect(() => {
    const target = useRepoReveal.getState().name;
    if (!target) return;
    const isTarget = target === r.name;
    if (isTarget || below.includes(target)) openState.set(true);
    if (isTarget) {
      requestAnimationFrame(() => {
        const sel = `[data-rail-repo="${typeof CSS !== "undefined" && CSS.escape ? CSS.escape(r.name) : r.name}"]`;
        const el = document.querySelector<HTMLElement>(sel);
        if (el) {
          el.scrollIntoView({ block: "nearest" });
          el.focus();
        }
      });
    }
    // openState.set identity is stable enough; depend on the reveal counter only.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [revealN]);
  // While filtering, every visible node is forced open (the parent already
  // pruned the tree to matches) and only matching sessions render.
  const open = terms.length ? true : openState.open;
  const ownSessions = mine;
  const shownSessions = terms.length ? ownSessions.filter((s) => sessionMatches(s, terms, refs)) : ownSessions;
  // Session tally for the repo row's badge — real counts, not the filtered view:
  // own folder while open (the rows are visible right below); the whole subtree folds
  // in while collapsed, so a folded project still shows what's running inside.
  let sessAlive = mine.filter((s) => s.alive).length;
  let sessTotal = mine.length;
  // The right-click "archive all stopped sessions" applies only to the sessions in this node's
  // own folder: mine comes from sessionsInFolder(r.name), so a worktree counts as a separate
  // folder name and is naturally excluded from the base repo's bulk action.
  // Read from the whole folder, an auto-run's stopped sessions included: this is an action, not a count.
  // An action, so only what it may touch (sessionsActedOnInFolder).
  const stoppedMine = sessionsActedOnInFolder(sessions, r.name).filter((s) => !s.alive && !s.locked);
  if (!open) {
    for (const f of below) {
      const cs = sessionsInFolder(shown, f);
      sessAlive += cs.filter((s) => s.alive).length;
      sessTotal += cs.length;
    }
  }
  // Unread dot, folded in the same way and for the same reason as the tally: while the node
  // is collapsed its row is the only thing on screen for every session underneath, so a dot
  // down there has to surface here or it is simply invisible. While open the rows carry
  // their own and repeating it on the head would say nothing new.
  const unreadSessions = useUnreadSessions();
  const unread =
    !open &&
    [...mine, ...below.flatMap((f) => sessionsInFolder(shown, f))].some((s) => unreadSessions.has(s.name));
  // A folded node summarises its own sessions on the repo row: the newest live one, else the
  // newest stopped one (shown muted), plus the names of the other live ones for the badge tooltip.
  // The summarised row is the own folder's; the "also running" names cover the whole subtree so
  // the list adds up to the badge, which folds the descendants in. `mine` is newest-first like
  // the open list; filtering forces every node open, so the summary never competes with filtered rows.
  const live = mine.filter((s) => s.alive);
  const top = live[0] ?? mine[0];
  const liveBelow = below.flatMap((f) => sessionsInFolder(shown, f).filter((s) => s.alive));
  const others = [...live.slice(1), ...liveBelow].map(displayName);
  const peek = !open && top ? { s: top } : undefined;
  // Independent of `peek`: a parent with no sessions of its own has no summary row but its badge
  // still counts the live descendants.
  const alsoRunning = !open ? others : undefined;
  // A root's header height sets where its worktrees' headers pin (project.css). Only roots:
  // deeper worktree headers do not pin, and a nested value would shadow the root's.
  const headRef = usePublishedHeight<HTMLDivElement>("--proj-base-head-h", depth === 0);
  // Only the groups that are rendered: a folded node owns nothing.
  const owns =
    [open && shownSessions.length > 0 ? sessId : "", open && n.children.length > 0 ? kidsId : ""].filter(Boolean).join(" ") ||
    undefined;
  const row = (s: Session) => (
    <SessionRow
      key={s.name}
      s={s}
      selected={ctx.activeSession === s.name}
      opens={ctx.sPanes?.get(s.name) || []}
      multi={ctx.multiPane}
      running={ctx.running}
      actions={actions}
      level={depth + 2}
    />
  );
  return (
    <li
      // The repo row inside is the treeitem; a listitem around it would hide its level from the tree.
      role="presentation"
      className={
        "proj-node" +
        (open ? "" : " collapsed") +
        (r.worktree ? " wt" : " base") +
        (n.spine ? " proj-lineage" : "")
      }
      // The spine reads this; a node without a family leaves the default accent alone.
      style={n.spine ? ({ "--proj-lineage": n.spine } as CSSProperties) : undefined}
    >
      <div ref={headRef} className="proj-node-head">
        <button
          type="button"
          className="proj-node-caret"
          onClick={openState.toggle}
          aria-expanded={open}
          title={open ? tr("pj.collapse") : tr("pj.expand")}
        >
          <Icon name={open ? "chevron-down" : "chevron-right"} />
        </button>
        <ul className="sess-list proj-node-repo" role="presentation">
          <RepoRowConnected
            r={r}
            level={depth + 1}
            owns={owns}
            expanded={shownSessions.length > 0 || n.children.length > 0 ? open : undefined}
            ctx={ctx}
            node={n}
            onToggle={openState.toggle}
            sess={{ alive: sessAlive, total: sessTotal }}
            termChip={<TerminalChip groupKey={shellPlaceKey({ kind: "repo", folder: r.name })} />}
            unread={unread}
            peek={peek}
            alsoRunning={alsoRunning}
            stoppedCount={stoppedMine.length}
            onArchiveStopped={() => void actions.archiveStopped(stoppedMine)}
          />
        </ul>
      </div>
      {open && (
        <>
          {/* Sessions sit directly under the repo row — no sub-header, no empty
              placeholder: a repo with none simply shows nothing here. Only the
              base's own direct sessions get the gray guide line (they have no
              accent spine of their own). */}
          {shownSessions.length > 0 && (
            <div className="proj-node-body">
              <ul id={sessId} className="sess-list proj-sub-list" role="group" aria-label={r.name}>{shownSessions.map(row)}</ul>
            </div>
          )}

          {/* Worktrees as real child nodes — each carries its own accent spine,
              so they hang directly off the node (NOT wrapped in the bordered
              body) to avoid a second, redundant gray guide left of the spine.
              The spine is indented to sit where that guide used to be, and stops
              being indented once the chain is deeper than MAX_INDENT_DEPTH. */}
          {n.children.length > 0 && (
            <ul id={kidsId} className={"proj-children" + (depth >= MAX_INDENT_DEPTH ? " flat" : "")} role="group" aria-label={r.name}>
              {n.children.map((c) => (
                <RepoNode key={c.repo.name} node={c} depth={depth + 1} ctx={ctx} actions={actions} />
              ))}
            </ul>
          )}
        </>
      )}
    </li>
  );
}
