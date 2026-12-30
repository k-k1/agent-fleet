import { parseSearchQuery, matchesSearchText } from "../../lib/searchQuery.ts";
// SpacesSection — the Sessions view's Spaces section (ADR 0142 decision 9): sessions that run
// in a space (~/spaces/<folder>), grouped by space. Hidden while no session runs in one, like
// Other sessions. Which sessions belong here is the Agent's answer (Session.space, decided by
// the directory's root), never the folder name, so a space that shares a repository's name
// stays out of the repository tree. A space made by a session spawned from another space nests
// under that space (spaceTree); the folders themselves stay flat.
import { memo, useEffect, useId, useState, type CSSProperties } from "react";
import { Section } from "../../ui/Section.tsx";
import { IconButton } from "../../ui/Button.tsx";
import { useSessionsStore } from "../sessions/store.ts";
import { useSessionActions } from "../sessions/useSessionActions.tsx";
import { SessionRow } from "../sessions/SessionRow.tsx";
import type { SessionActions } from "../sessions/useSessionActions.tsx";
import { useLaunchSeed, useSpaceHandoff } from "../repos/store.ts";
import { useRepoRailContext, type RepoRailContext } from "../repos/useRepoRail.ts";
import { useShownSchedules } from "../schedules/store.ts";
import { shellPlaceKey, spaceGroups, spaceTree, type SpaceGroup, type SpaceTreeNode } from "../../lib/project.ts";
import { useActiveWorkingSet, sessionInSet } from "../../lib/workingSetsStore.ts";
import { useProjectFilter, sessionMatches } from "./filter.ts";
import { useRefIndex } from "../sessions/useRefIndex.ts";
import { useRailRoving } from "./useRailRoving.ts";
import { useUnreadSessions } from "../notifications/unread.ts";
import { spaceLabel, spacesOwner, type Space } from "../spaces/store.ts";
import { SpaceRenameModal } from "../spaces/SpaceRenameModal.tsx";
import { SpaceDeleteModal } from "../spaces/SpaceDeleteModal.tsx";
import { useSpaceNames } from "../spaces/useSpaceNames.ts";
import { useTerminalView } from "../terminals/useTerminalView.ts";
import type { Session } from "../../types/session.ts";
import { useT } from "../../lib/i18n/index.ts";
import { useQuickLaunch, type QuickLaunch } from "../repos/useQuickLaunch.ts";
import { SpaceRow } from "./SpaceRow.tsx";

export const SpacesSection = memo(function SpacesSection() {
  const tr = useT();
  const sessions = useSessionsStore((s) => s.sessions);
  const spaces = useSpaceNames(sessions);
  const ctx = useRepoRailContext();
  const quickLaunch = useQuickLaunch(ctx.access);
  const actions = useSessionActions();
  const terms = parseSearchQuery(useProjectFilter((f) => f.q));
  const refs = useRefIndex();
  const rail = useRailRoving();
  // The rename dialog that is open: the space, and the workspace it was opened in. A dialog of
  // another workspace is not shown (it would send its folder to this one), so a tenant or member
  // switch closes it.
  const [renaming, setRenaming] = useState<{ folder: string; owner: string } | null>(null);
  // The same for the delete dialog.
  const [deleting, setDeleting] = useState<{ folder: string; owner: string } | null>(null);
  const owner = spacesOwner();
  // The state of a dialog is dropped, not just hidden, when the workspace changes: coming back to
  // the first workspace must not bring back a form opened before the switch.
  useEffect(() => {
    setRenaming((cur) => (cur && cur.owner !== owner ? null : cur));
    setDeleting((cur) => (cur && cur.owner !== owner ? null : cur));
  }, [owner]);
  // A space session is repo-less, so a working set holds it by direct assignment only. The
  // search box matches a session's own text or the name its space is shown under.
  const wset = useActiveWorkingSet();
  // A space that only has shells keeps its row: the count chip on it is how the Sessions view
  // still leads to them. It is listed for the shells the Terminal view lists (under the working
  // set), and found by the name it is shown under, never by a shell's title.
  const { counts } = useTerminalView();
  const shellSpaces = [...counts.keys()].filter((k) => k.startsWith("shell:space:")).map((k) => k.slice("shell:space:".length));
  const base = spaceGroups(sessions, false, useShownSchedules());
  const known = new Set(base.map((g) => g.folder));
  const byFolder = new Map(spaces.map((space) => [space.folder, space]));
  const groups = [...base, ...shellSpaces.filter((f) => !known.has(f)).sort().map((folder) => ({ folder, sessions: [] as Session[] }))]
    .map((g) => {
      const space = byFolder.get(g.folder);
      const label = space?.name || g.folder;
      const byLabel = matchesSearchText(terms, label);
      const shells = counts.get(shellPlaceKey({ kind: "space", folder: g.folder })) ?? 0;
      const own = g.sessions.filter((s) => (!wset || sessionInSet(wset, s)) && sessionMatches(s, terms, refs, label));
      return { ...g, space, label, sessions: own, listed: own.length > 0 || (shells > 0 && byLabel) };
    })
    .filter((g) => g.listed);

  const idBase = useId();
  const unreadSessions = useUnreadSessions();
  const count = groups.reduce((n, g) => n + g.sessions.length, 0);
  const unread = groups.some((g) => g.sessions.some((s) => unreadSessions.has(s.name)));
  // Built from what is listed, so a space whose parent is filtered out stands as a root.
  const tree = spaceTree(groups, sessions);

  if (groups.length === 0) return null;

  // A fresh start in a new space: what an earlier opening left in the seed (a prompt, an existing
  // space) is not part of it. An open space handoff holds the screen and the hub would not open.
  const startNew = () => {
    if (useSpaceHandoff.getState().offerId) return;
    useLaunchSeed.getState().clear();
    useSessionsStore.getState().openStartAt("space");
  };

  return (
    <Section
      id="spaces"
      title={tr("pj.spaces")}
      icon="folder"
      count={count}
      unread={unread}
      actions={<IconButton icon="add" label={tr("start.space_launch")} disabled={!ctx.running} onClick={startNew} />}
    >
      <ul
        className="sess-list space-list"
        ref={rail.ref}
        role="tree"
        aria-label={tr("pj.spaces")}
        onKeyDown={rail.onKeyDown}
      >
        {tree.map((g) => (
          <SpaceNode
            key={g.folder}
            g={g}
            depth={0}
            idBase={idBase}
            owner={owner}
            ctx={ctx}
            quickLaunch={quickLaunch}
            actions={actions}
            onRename={(folder) => setRenaming({ folder, owner })}
            onDelete={(folder) => setDeleting({ folder, owner })}
          />
        ))}
      </ul>
      {renaming !== null && renaming.owner === owner && (
        <SpaceRenameModal
          space={{ folder: renaming.folder, name: spaces.find((x) => x.folder === renaming.folder)?.name ?? "" }}
          owner={renaming.owner}
          // Only this dialog's own close: a late one must not take down a newer dialog.
          onClose={() => setRenaming((cur) => (cur === renaming ? null : cur))}
        />
      )}
      {deleting !== null && deleting.owner === owner && (
        <SpaceDeleteModal
          folder={deleting.folder}
          label={spaceLabel(deleting.folder, spaces)}
          owner={deleting.owner}
          onClose={() => setDeleting((cur) => (cur === deleting ? null : cur))}
        />
      )}
    </Section>
  );
});

/** Deepest level that still adds indentation, as in the repository tree (RepoNode). */
const MAX_INDENT_DEPTH = 3;

type ListedSpace = SpaceGroup & { label: string; space?: Space };

interface SpaceNodeProps {
  g: SpaceTreeNode<ListedSpace>;
  depth: number;
  idBase: string;
  owner: string;
  ctx: RepoRailContext;
  quickLaunch: QuickLaunch;
  actions: SessionActions;
  onRename: (folder: string) => void;
  onDelete: (folder: string) => void;
}

// SpaceNode is one space and the spaces its sessions' children made (spaceTree). It is built like
// a repository node (RepoNode): the space's own row is the parent treeitem, focusable and a rail
// row, so arrow keys reach it and Left from a session returns to it (useRailRoving looks for
// .proj-node > .proj-node-head). The groups sit outside the row for that lookup, so aria-owns is
// what tells a screen reader the sessions and the child spaces belong to this space.
function SpaceNode({ g, depth, idBase, owner, ctx, quickLaunch, actions, onRename, onDelete }: SpaceNodeProps) {
  const tr = useT();
  // The kind of group leads, the folder follows: a suffix would let a folder named
  // "<other>-spaces" take another space's id.
  const sessId = `${idBase}-sessions-${g.folder}`;
  const kidsId = `${idBase}-children-${g.folder}`;
  const owns = [g.sessions.length > 0 ? sessId : "", g.children.length > 0 ? kidsId : ""].filter(Boolean).join(" ");
  return (
    <li
      // The row inside is the treeitem; a listitem around it would hide its level from the tree.
      role="presentation"
      className={"proj-node space-group" + (depth > 0 ? " space-child" : "") + (g.spine ? " proj-lineage" : "")}
      style={g.spine ? ({ "--proj-lineage": g.spine } as CSSProperties) : undefined}
    >
      <div className="proj-node-head space-group-head">
        <SpaceRow
          key={owner}
          folder={g.folder}
          label={g.label}
          space={g.space}
          owner={owner}
          level={depth + 1}
          owns={owns}
          ctx={ctx}
          quickLaunch={quickLaunch}
          onRename={() => onRename(g.folder)}
          onDelete={() => onDelete(g.folder)}
        />
      </div>
      {g.sessions.length > 0 && (
        <ul id={sessId} className="sess-list proj-sub-list" role="group" aria-label={g.label}>
          {g.sessions.map((s) => (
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
          ))}
        </ul>
      )}
      {g.children.length > 0 && (
        <ul
          id={kidsId}
          className={"space-children" + (depth + 1 >= MAX_INDENT_DEPTH ? " flat" : "")}
          role="group"
          aria-label={tr("pj.space_children_aria", { name: g.label })}
        >
          {g.children.map((c) => (
            <SpaceNode
              key={c.folder}
              g={c}
              depth={depth + 1}
              idBase={idBase}
              owner={owner}
              ctx={ctx}
              quickLaunch={quickLaunch}
              actions={actions}
              onRename={onRename}
              onDelete={onDelete}
            />
          ))}
        </ul>
      )}
    </li>
  );
}
