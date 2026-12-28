// RepoRow — one working-copy row: click the card to open Source Control, launch to
// spawn a session (start-work modal / quick ▼ / right-click menu with branch
// switch, fast-forward, delete). Presentational: every handler is a prop, so the
// same row renders in the flat Repos list AND as each node's header in the project
// tree (see RepoRowConnected, which wires the handlers from the stores).
// `active` = open in the SCM pane; `selected` = the attached session's repo — both
// just highlight in place (no reordering).
import { createPortal } from "react-dom";
import { Suspense, lazy, useLayoutEffect, useRef, useState } from "react";
import type { MouseEvent as RMouseEvent, ReactNode } from "react";
import { kindClasses } from "../../lib/sessionkind.ts";
import { stateClass, displayName, stateInfo } from "../../lib/sessionview.ts";
import type { Session } from "../../types/session.ts";
import { Icon } from "../../ui/Icon.tsx";
import { StateIcon } from "../../ui/WorkSpinner.tsx";
import { useToast } from "../../ui/ToastProvider.tsx";
import { useDismiss } from "../../lib/useDismiss.ts";
import { useMenuRoving } from "../../lib/useMenuRoving.ts";
import { copyText } from "../../lib/clipboard.ts";
import { placeFixed } from "../../lib/placeFixed.ts";
import { useCloseOnAnchorScroll } from "../../lib/useCloseOnAnchorScroll.ts";
import { kindIcon, kindLabel } from "../../lib/sessionkind.ts";
import { useSettings } from "../../lib/settings.ts";
import { workingSetList, toggleWorkingSetMember, repoBaseName } from "../../lib/workingSetsStore.ts";
import { agentOf, repoLaunchKinds } from "../../agents/registry.ts";
import { useT } from "../../lib/i18n/index.ts";
import { ordClass } from "../../layout/badges.ts";
import { BranchModal } from "./BranchModal.tsx";
import { ProjectModal } from "./ProjectModal.tsx";
import { ShareCreateModal } from "../sharing/ShareCreateModal.tsx";
import { useMySharesStore } from "../sharing/store.ts";
import { openRepoScm } from "../scm/open.ts";
import { LaunchModal } from "./LaunchModal.tsx";
import { LaunchKindItems, LaunchSplit } from "./LaunchSplit.tsx";
import { usedUpKinds } from "../../agents/launchAccess.ts";
import { AheadBehind } from "./AheadBehind.tsx";
import type { LaunchAccess, LaunchOpts, LaunchResult } from "./LaunchModal.tsx";
import { canFastForwardFromParent, parentFFMenuLabel, parentSyncLabel, parentSyncTitle } from "./parentSync.ts";
import type { Repo } from "./store.ts";
import { useImagegenAvailable } from "../imagegen/available.ts";

// Loaded on first use: the dialog's image-model picker lives with the generation form, which the
// rail's bundle has no other reason to carry.
const StartStudioModal = lazy(() =>
  import("../imagegen/parts/StartStudioModal.tsx").then((m) => ({ default: m.StartStudioModal })),
);

// Loaded on first use too: it carries the skills viewer (Markdown renderer included).
const RepoSkillsModal = lazy(() => import("./RepoSkillsModal.tsx").then((m) => ({ default: m.RepoSkillsModal })));

// Provider display: known SaaS hosts get a friendly label; unknown slugs show as-is.
const PROVIDER_LABEL: Record<string, string> = {
  github: "GitHub",
  bitbucket: "Bitbucket",
  gitlab: "GitLab",
  gitea: "Gitea / Forgejo",
};
const providerLabel = (p: string) => PROVIDER_LABEL[p] || p;

export interface RepoRowProps {
  r: Repo;
  /** aria-level of the row's treeitem (the wrapper elements carry no role; see SessionRow.level). */
  level?: number;
  /** Ids of the groups holding this row's sessions and worktrees (aria-owns), and whether it has any. */
  owns?: string;
  /** Fold state, given only for a row that has sessions or worktrees to fold (aria-expanded). */
  expanded?: boolean;
  kinds?: string[];
  /** The credential policy as the member sees it, for the launch dialog (RepoRailContext.access).
   *  Absent: nothing is known, so the dialog launches nothing. */
  access?: LaunchAccess;
  /** The workspace's Claude login has expired; forwarded to the launch dialog's notice. */
  claudeExpired?: boolean;
  running?: boolean;
  active?: boolean;
  selected?: boolean;
  /** Session tally shown as a compact badge: green ●n while any are alive, else a
   * muted count of stopped ones. The caller decides the scope (own folder while
   * the node is open; descendants folded in while collapsed). */
  sess?: { alive: number; total: number };
  /** The count chip of the shells opened in this working copy (features/terminals/TerminalChip);
   * the Sessions view lists none of them. */
  termChip?: ReactNode;
  /** At least one session this row currently HIDES carries an unseen notification. Only a
   * folded node passes it: while the sessions are on screen they wear their own dot. */
  unread?: boolean;
  /** A folded node's own session summary, drawn as a second line under the name: the newest
   * live session, else the newest stopped one (muted). `others` names the remaining live ones
   * for the tally badge's tooltip. Display only — the row click still folds/unfolds. */
  peek?: { s: Session };
  /** Names for the badge tooltip's "also running" list; independent of `peek` (no summary row
   * when the node has no sessions of its own). */
  alsoRunning?: string[];
  onOpen: (e?: RMouseEvent) => void;
  /** Plain click on the card toggles the node's fold (SCM moved to the right-click
   * menu). Ctrl/⌘/middle-click still opens Source Control in a split. */
  onToggle?: () => void;
  onOpenFolder?: () => void;
  onOpenChanges?: () => void;
  onFF?: () => void;
  /** Advances this WT to the parent branch's upstream (else the parent's HEAD) when it is a strict FF. */
  onParentFF?: () => void;
  onDelete?: () => void;
  /** Archive every stopped session (right-click menu). Only sessions directly under this
   * folder are in scope: a worktree is a separate folder, so it is not swept up by the
   * parent repo's bulk action (the caller passes a count and handler already scoped with
   * sessionsInFolder). */
  onArchiveStopped?: () => void;
  stoppedCount?: number;
  /** Open the shelf scoped to this folder: the archived sessions that ran here, including
   * older generations of a folder reused for a branch of the same name. */
  onOpenArchived?: () => void;
  /** Stop every LIVE session in this row's subtree (right-click menu → StopSessionsModal).
   * Unlike the bulk archive above, the scope is the whole subtree the rail nests under this
   * row — a spawn's worktrees are exactly what one wants to put down in one go — so the
   * count comes from the caller that knows the tree. */
  onStopSessions?: () => void;
  aliveCount?: number;
  /** Toggle the deletion lock (docs/log/45). While locked the delete menu is disabled and
   * the automatic prune of an emptied worktree stops too (the protection itself is the
   * Agent's 403). */
  onToggleLock?: (locked: boolean) => void;
  /** SVN (docs/log/41): update to the latest revision / clear a wedged working-copy lock. */
  onUpdate?: () => void;
  onCleanup?: () => void;
  /** SVN only: open the re-authentication dialog (docs/log/41 amendment). */
  onReauth?: () => void;
  /** Git parent clones only: open Initialize Git Flow (ADR 0103 decision 9). */
  onGitflowInit?: () => void;
  /** A quick launch. "dialog": it needs a choice only the launch dialog offers (a route), so the
   *  row opens the dialog on that kind instead. */
  onLaunch: (kind: string, split: boolean) => void | "dialog" | Promise<void | "dialog">;
  onStartWork: (opts: LaunchOpts) => Promise<LaunchResult>;
  onBranchChanged?: () => void;
  opens?: { ordinal: number; id: string }[];
  onFocusPane?: (id: string) => void;
}

// The folded row's second line: kind icon (colour = agent), title, run state. A stopped session
// is dimmed so it never reads as running.
function RepoPeek({ s }: { s: Session }) {
  const st = stateInfo(s);
  return (
    <span className={"repo-peek" + (s.alive ? "" : " repo-peek--stopped")} title={displayName(s)}>
      <span className={"sess-kic " + kindClasses(s.kind, "sess-kic")} title={kindLabel(s.kind)}>
        <Icon name={kindIcon(s.kind)} />
      </span>
      <span className="repo-peek-title">{displayName(s)}</span>
      <span className={stateClass("session-state", st.cls) + " mini"} title={st.text}>
        <StateIcon state={st} seed={s.name} />
      </span>
    </span>
  );
}

const NO_ACCESS: LaunchAccess = { kinds: null, noRoute: false, allOff: false };

export function RepoRow({ r, level, owns, expanded, kinds = repoLaunchKinds, access = NO_ACCESS, claudeExpired = false, running = true, active, selected, sess, termChip, unread, peek, alsoRunning, onOpen, onToggle, onOpenFolder, onOpenChanges, onFF, onParentFF, onDelete, onToggleLock, onUpdate, onCleanup, onReauth, onGitflowInit, onLaunch, onStartWork, onBranchChanged, opens, onFocusPane, onArchiveStopped, stoppedCount = 0, onOpenArchived, onStopSessions, aliveCount = 0 }: RepoRowProps) {
  // SVN working copies (docs/log/41) are flat: no branch/SCM view/worktree, so the card
  // never opens Source Control and the menu shows svn actions (update/cleanup) instead
  // of git ones (branch switch / FF / commit).
  const isSvn = r.vcs === "svn";
  const [showLaunch, setShowLaunch] = useState(false);
  const [launchModal, setLaunchModal] = useState(false);
  // The kind a quick launch handed over to the dialog ("" = the dialog's own pick).
  const [launchKind, setLaunchKind] = useState("");
  const quick = (k: string, split: boolean) =>
    void Promise.resolve(onLaunch(k, split)).then((res) => {
      if (res !== "dialog") return;
      setLaunchKind(k);
      setLaunchModal(true);
    });
  const [studioModal, setStudioModal] = useState(false);
  const imagegenAvailable = useImagegenAvailable({ passive: true });
  // Coding agents only (runsInDir) — shell/ssm have no model/prompt, so the
  // modal excludes them; they keep the ▼ quick path. Not caps.chat: agy is
  // terminal-only (no chat mirror) but still launches through the modal.
  const agentKinds = kinds.filter((k) => agentOf(k).caps.runsInDir);
  const usedUp = usedUpKinds(access.kinds);
  const wrapRef = useRef<HTMLDivElement>(null);
  const rowRef = useRef<HTMLLIElement>(null);
  const [menu, setMenu] = useState<{ x: number; y: number } | null>(null);
  const [branchOpen, setBranchOpen] = useState(false);
  const [projectOpen, setProjectOpen] = useState(false);
  const [skillsOpen, setSkillsOpen] = useState(false);
  const [shareOpen, setShareOpen] = useState(false);
  const myShares = useMySharesStore((st) => st.shares);
  const isShared = myShares.some((sh) => (sh.scope.type === "repo" || sh.scope.type === "worktree") && sh.scope.key === r.workingCopyId);
  const menuRef = useRef<HTMLUListElement>(null);
  const toast = useToast();
  const tr = useT();
  // Working sets (docs/log/52): base clones toggle membership from the context menu.
  // Worktrees follow their base (no per-worktree assignment), so they get no block.
  const wsets = workingSetList(useSettings());
  const copyBranch = () => {
    const b = r.branch || "";
    void copyText(b).then((ok) =>
      ok ? toast(tr("repo.branch_copied", { branch: b }), { kind: "success" }) : toast(tr("common.copy_failed")),
    );
  };
  // A working copy is only ever created directly under ~/repos (the Agent's GetRepos walks
  // the repos root one level deep), so the folder name IS the path relative to repos.
  const copyDir = () => {
    void copyText(r.name).then((ok) =>
      ok ? toast(tr("repo.dir_copied", { dir: r.name }), { kind: "success" }) : toast(tr("common.copy_failed")),
    );
  };

  // Context menu: open at the cursor, clamp within the rail, close on outside
  // click / Esc / window blur. Clamped every render (no deps): the JSX re-applies
  // the raw cursor coords as inline style on re-renders, undoing a one-shot clamp.
  useLayoutEffect(() => {
    if (menu && menuRef.current)
      placeFixed(menuRef.current, menu.x, menu.y, wrapRef.current?.closest<HTMLElement>(".app-rail"));
  });
  // The launch ▼ quick menu is position:fixed (an absolute dropdown under a row
  // near the rail's foot ran off-screen) — anchor it under the split button,
  // clamped like the context menus.
  const launchMenuRef = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    const el = launchMenuRef.current;
    const anchor = wrapRef.current;
    if (!showLaunch || !el || !anchor) return;
    const a = anchor.getBoundingClientRect();
    placeFixed(el, a.right - el.offsetWidth, a.bottom + 2, wrapRef.current?.closest<HTMLElement>(".app-rail"));
  });
  // Close the launch dropdown on outside click (containment check, so opening
  // another menu closes this one).
  useDismiss([wrapRef, launchMenuRef], showLaunch, () => setShowLaunch(false));
  useCloseOnAnchorScroll(wrapRef, showLaunch, () => {
    // A focused item is about to unmount: hand the focus back to the caret, without scrolling.
    if (launchMenuRef.current?.contains(document.activeElement))
      wrapRef.current?.querySelector<HTMLElement>(".launch-caret")?.focus({ preventScroll: true });
    setShowLaunch(false);
  });
  useDismiss([wrapRef, menuRef], !!menu, () => setMenu(null));
  useCloseOnAnchorScroll(rowRef, !!menu, () => setMenu(null));
  useMenuRoving(menuRef, !!menu);
  // Closing the menu unmounts the item that had focus, and focus would fall to <body>: after a
  // Menu-key open, or a reveal from the session menu, the user is left nowhere to arrow from.
  // Hand it back to whatever opened the menu, but only if nothing else took it meanwhile (a
  // click on another control keeps the focus the user chose). A layout effect so the opener is
  // read before useMenuRoving's passive effect moves focus onto the first item.
  const menuOpen = !!menu;
  useLayoutEffect(() => {
    if (!menuOpen) return;
    const opener = document.activeElement as HTMLElement | null;
    if (!opener || opener === document.body) return;
    return () => {
      const now = document.activeElement;
      // preventScroll: a close by scroll must not pull the rail back to the row.
      if ((!now || now === document.body) && opener.isConnected) opener.focus({ preventScroll: true });
    };
  }, [menuOpen]);

  return (
    <li
      ref={rowRef}
      role="presentation"
      className={"repo-row" + (active || selected ? " repo-row--active" : "")}
      onContextMenu={(e) => {
        if (!running) return;
        e.preventDefault();
        setMenu({ x: e.clientX, y: e.clientY });
      }}
    >
      <div
        className={"repo-card" + (running ? "" : " disabled")}
        data-rail-row=""
        data-rail-repo={r.name}
        role="treeitem"
        aria-level={level}
        aria-expanded={expanded}
        aria-owns={owns}
        tabIndex={-1}
        title={
          (running ? tr("repo.row_title_running") + "\n" : tr("repo.row_title") + "\n") +
          // A worktree row shows the branch as its name (the branch is the identity), so the
          // row itself never says which folder it is. Spell the directory out in the tooltip.
          (r.worktree ? tr("repo.dir_line", { dir: r.name }) + "\n" : "") +
          (r.path || "") +
          (isSvn && r.url ? "\n" + r.url : "") +
          (r.provider ? "\n" + tr("repo.remote_line", { remote: r.remote || providerLabel(r.provider) }) : "")
        }
        // Plain click folds/unfolds the node (SCM is on the right-click menu now).
        // Ctrl/⌘ still opens Source Control in a split (a power gesture) — git only;
        // an svn copy has no SCM view, so it always just folds.
        onClick={(e) => {
          if (running && !isSvn && (e.ctrlKey || e.metaKey)) {
            onOpen(e);
            return;
          }
          onToggle?.();
        }}
        onMouseDown={(e) => e.button === 1 && e.preventDefault()}
        onAuxClick={(e) => e.button === 1 && running && !isSvn && onOpen(e)}
      >
        <div className="repo-info">
          {/* One line for every row. Worktrees: the BRANCH is the identity (the
              provider/remote is identical to the parent). Base clones: name, with
              the current branch inline in muted small type — the old second meta
              line (branch + provider) is gone; the provider lives in the tooltip. */}
          <div className={"repo-lines" + (peek ? " peeked" : "")}>
          <span className="repo-id">
            <span className="repo-name" title={r.worktree ? tr("repo.dir_line", { dir: r.name }) : undefined}>
              {/* Folder-flavored icons (shared with the Files tree's top level):
                  base clone = root-folder, worktree = git-branch. */}
              <Icon name={r.worktree ? "git-branch" : "root-folder"} />
              {r.worktree ? r.branch || r.name : r.name}
            </span>
            {!r.worktree && r.branch && (
              <span className="repo-branch-inline" title={tr("repo.current_branch", { branch: r.branch })}>
                {r.branch}
              </span>
            )}
            {isSvn && r.revision && (
              <span className="repo-branch-inline" title={tr("repo.revision", { rev: r.revision })}>
                r{r.revision}
              </span>
            )}
            {/* Deletion lock (docs/log/45): the lock badge, which is where the greyed-out
                delete menu gets its explanation. */}
            {r.locked && <Icon name="lock" className="repo-lock" title={tr("repo.locked_hint")} />}
            {isShared && <Icon name="broadcast" className="repo-shared" title={tr("repo.shared_badge")} />}
          </span>
          {peek && <RepoPeek s={peek.s} />}
          </div>
          {/* Right after the name in DOM order so Tab / screen readers meet it where the touch layout shows it. Hidden until the row is hovered/focused (kept while the quick menu is
              open); touch devices show it always — see repos.css. */}
          <div className={"launch-wrap" + (showLaunch ? " launch-wrap--open" : "")} ref={wrapRef} onClick={(e) => e.stopPropagation()}>
            {/* Split button: launch opens the modal; the ▼ caret opens the quick
                per-kind dropdown (instant launch, no prompt). */}
            <LaunchSplit
              running={running}
              hasAgents={agentKinds.length > 0}
              usedUp={usedUp}
              onMain={() => {
                setLaunchKind("");
                setLaunchModal(true);
              }}
              onCaret={() => setShowLaunch((v) => !v)}
            />
            {showLaunch &&
              createPortal(
                <div className="ui-menu launch-menu" ref={launchMenuRef} onMouseDown={(e) => e.stopPropagation()}>
                  <LaunchKindItems
                    kinds={kinds}
                    usedUp={usedUp}
                    onPick={(k, split) => {
                      setShowLaunch(false);
                      quick(k, split);
                    }}
                  >
                    {imagegenAvailable && (
                      <button
                        type="button"
                        className="ui-menu-item"
                        onClick={() => {
                          setShowLaunch(false);
                          setStudioModal(true);
                        }}
                      >
                        <Icon name="wand" /> {tr("repo.start_studio")}
                      </button>
                    )}
                  </LaunchKindItems>
                </div>,
                document.body,
              )}
          </div>
          {(r.dirty || r.integration || ((r.ahead || r.behind) ?? 0) > 0) && (
            <span className="repo-state">
              {r.dirty && (
                <span className="ui-badge repo-chip dirty" title={tr("repo.uncommitted_title")}>
                  <Icon name="circle-filled" /> {tr("repo.uncommitted")}
                </span>
              )}
              {r.integration && (
                <span
                  className={`ui-badge repo-chip integration repo-chip--${r.integration.relation}`}
                  title={parentSyncTitle(r.integration)}
                >
                  {parentSyncLabel(r.integration)}
                </span>
              )}
              {/* Distance from origin: behind only = a clean fast-forward is possible / both =
                  diverged and needs a merge / ahead only = not pushed. The Agent's auto-fetch
                  keeps the origin refs current, so this appears without pressing anything. */}
              {((r.ahead || r.behind) ?? 0) > 0 && (
                <span
                  className={"ui-badge repo-chip ab" + (r.behind ? (r.ahead ? " diverged" : " ff") : "")}
                  title={
                    r.behind
                      ? r.ahead
                        ? tr("repo.origin.diverged", { ahead: r.ahead ?? 0, behind: r.behind ?? 0 })
                        : tr("repo.origin.behind", { behind: r.behind ?? 0 })
                      : tr("repo.origin.ahead", { ahead: r.ahead ?? 0 })
                  }
                >
                  <AheadBehind ahead={r.ahead} behind={r.behind} />
                  {r.behind ? <span>{r.ahead ? tr("repo.need_merge") : tr("repo.ff_ok")}</span> : null}
                </span>
              )}
            </span>
          )}
          {/* A folded node hides its session rows, so their unread dot rolls up here next
              to the tally — same reason the tally folds descendants in. */}
          {unread && (
            <span className="unread-dot" role="img"
              aria-label={tr("noti.unread_session")} title={tr("noti.unread_session")} />
          )}
          {termChip}
          {/* Session tally: alive count (green) wins; otherwise stopped count in
              muted — so a folded project still shows what's running inside. */}
          {sess && sess.alive > 0 && (
            <span
              className="repo-sess-badge run"
              title={
                tr("repo.sess_running", { n: sess.alive }) +
                (alsoRunning && alsoRunning.length > 0 ? "\n" + tr("pj.peek_more", { names: alsoRunning.join("\n") }) : "")
              }
            >
              ●{sess.alive}
            </span>
          )}
          {sess && sess.alive === 0 && sess.total > 0 && (
            <span className="repo-sess-badge" title={tr("repo.sess_stopped", { n: sess.total })}>
              {sess.total}
            </span>
          )}
          {opens && opens.length > 0 && (
            <span className="sess-ords repo-ords">
              {opens.map((o) => (
                <button
                  key={o.id}
                  type="button"
                  className={"rail-ord " + ordClass(o.ordinal)}
                  title={tr("common.focus_pane", { ordinal: o.ordinal })}
                  onClick={(e) => {
                    e.stopPropagation();
                    onFocusPane?.(o.id);
                  }}
                >
                  {o.ordinal}
                </button>
              ))}
            </span>
          )}
        </div>
      </div>

      {menu &&
        createPortal(
          <ul className="ui-menu repo-ctxmenu" ref={menuRef} style={{ left: menu.x, top: menu.y }} role="menu" onMouseDown={(e) => e.stopPropagation()}>
            {/* Source Control view + git-only ops — hidden for svn (flat working copy), which
                gets the read-only Show log and local-changes panes instead (#1705). */}
            {!isSvn && (
              <li>
                <button type="button" className="ui-menu-item" onClick={() => { setMenu(null); onOpen(); }}>
                  <Icon name="source-control" /> {tr("repo.open_scm")}
                </button>
              </li>
            )}
            {isSvn && (
              <li>
                <button type="button" className="ui-menu-item" onClick={() => { setMenu(null); onOpen(); }}>
                  <Icon name="history" /> {tr("repo.svn_show_log")}
                </button>
              </li>
            )}
            {onOpenFolder && (
              <li>
                <button type="button" className="ui-menu-item" onClick={() => { setMenu(null); onOpenFolder(); }}>
                  <Icon name="folder-opened" /> {tr("repo.open_folder")}
                </button>
              </li>
            )}
            {!isSvn && onOpenChanges && (
              <li>
                <button type="button" className="ui-menu-item" onClick={() => { setMenu(null); onOpenChanges(); }}>
                  <Icon name="git-commit" /> {tr("repo.commit_changes")}
                </button>
              </li>
            )}
            {isSvn && onOpenChanges && (
              <li>
                <button type="button" className="ui-menu-item" onClick={() => { setMenu(null); onOpenChanges(); }}>
                  <Icon name="git-commit" /> {tr("repo.svn_changes")}
                </button>
              </li>
            )}
            {!isSvn && (
              <li>
                <button type="button" className="ui-menu-item" onClick={() => { setMenu(null); setBranchOpen(true); }}>
                  <Icon name="git-branch" /> {tr("repo.switch_branch")}
                </button>
              </li>
            )}
            {!isSvn && r.branch && (
              <li>
                <button type="button" className="ui-menu-item" onClick={() => { setMenu(null); copyBranch(); }}>
                  <Icon name="copy" /> {tr("repo.copy_branch")}
                </button>
              </li>
            )}
            <li>
              <button type="button" className="ui-menu-item" onClick={() => { setMenu(null); copyDir(); }}>
                <Icon name="copy" /> {tr("repo.copy_dir")}
              </button>
            </li>
            {!isSvn && onFF && !canFastForwardFromParent(r) && (
              <li>
                <button type="button" className="ui-menu-item" onClick={() => { setMenu(null); onFF(); }}>
                  <Icon name="arrow-down" /> Fast-Forward
                </button>
              </li>
            )}
            {!isSvn && onParentFF && canFastForwardFromParent(r) && (
              <li>
                <button type="button" className="ui-menu-item" onClick={() => { setMenu(null); onParentFF(); }}>
                  <Icon name="arrow-up" /> {parentFFMenuLabel(r)}
                </button>
              </li>
            )}
            {/* The parent clone owns the config every worktree reads, so it is offered there only. */}
            {!isSvn && !r.worktree && onGitflowInit && (
              <li>
                <button type="button" className="ui-menu-item" onClick={() => { setMenu(null); onGitflowInit(); }}>
                  <Icon name="git-branch" /> {tr("repo.gitflow_init")}
                </button>
              </li>
            )}
            {/* SVN: update to the latest revision / clear a wedged lock. */}
            {isSvn && onUpdate && (
              <li>
                <button type="button" className="ui-menu-item" onClick={() => { setMenu(null); onUpdate(); }}>
                  <Icon name="sync" /> {tr("repo.svn_update")}
                </button>
              </li>
            )}
            {isSvn && onCleanup && (
              <li>
                <button type="button" className="ui-menu-item" onClick={() => { setMenu(null); onCleanup(); }}>
                  <Icon name="unlock" /> {tr("repo.svn_cleanup")}
                </button>
              </li>
            )}
            {/* Re-authenticate: the way back from a checkout that did not save its
                credentials (docs/log/41 amendment). Named for the act, not for the store —
                what the user has in hand is an update that just failed. */}
            {isSvn && onReauth && (
              <li>
                <button type="button" className="ui-menu-item" onClick={() => { setMenu(null); onReauth(); }}>
                  <Icon name="key" /> {tr("repo.svn_reauth")}
                </button>
              </li>
            )}
            {/* Project-scoped MCP settings (docs/log/56 P0) — a separate modal: the settings
                modal is the place for workspace-wide (user-scope) settings and the two must
                not be mixed (docs/log/57 §3). */}
            <li>
              <button type="button" className="ui-menu-item" onClick={() => { setMenu(null); setProjectOpen(true); }}>
                <Icon name="gear" /> {tr("repo.project_settings")}
              </button>
            </li>
            {/* Read-only view of the skills this working copy gives each agent (#2795). */}
            <li>
              <button type="button" className="ui-menu-item" onClick={() => { setMenu(null); setSkillsOpen(true); }}>
                <Icon name="book" /> {tr("repo.skills")}
              </button>
            </li>
            {/* Session sharing (docs/log/59): a working copy that cannot hold a persistent
                marker (read-only, corrupted, …) has no workingCopyId and so cannot be a
                repo/worktree-level share target (the same constraint as ShareCreateModal's
                candidates). */}
            {r.workingCopyId && (
              <li>
                <button type="button" className="ui-menu-item" onClick={() => { setMenu(null); setShareOpen(true); }}>
                  <Icon name="broadcast" /> {tr("repo.share")}
                </button>
              </li>
            )}
            {/* Launching belongs to the modal and the ▼ quick menu. Listing every kind here
                would only duplicate that path, so only shell — which the modal omits — stays. */}
            {kinds.includes("shell") && (
              <>
                <li className="ui-menu-sep" role="separator" />
                <li>
                  <button type="button" className="ui-menu-item" onClick={() => { setMenu(null); onLaunch("shell", false); }}>
                    <Icon name={kindIcon("shell")} /> {tr("repo.launch_kind", { label: kindLabel("shell") })}
                  </button>
                </li>
              </>
            )}
            {running && imagegenAvailable && (
              <>
                <li className="ui-menu-sep" role="separator" />
                <li>
                  <button type="button" className="ui-menu-item" onClick={() => { setMenu(null); setStudioModal(true); }}>
                    <Icon name="wand" /> {tr("repo.start_studio")}
                  </button>
                </li>
              </>
            )}
            {/* Working sets (docs/log/52): membership toggles — base rows only, and a listed
                worktree that names no parent (it is filed by its own folder name). */}
            {(!r.worktree || !r.parent) && wsets.length > 0 && (
              <>
                <li className="ui-menu-sep" role="separator" />
                <li className="ui-menu-caption">{tr("wset.menu_caption")}</li>
                {wsets.map((w) => (
                  <li key={w.id}>
                    <button
                      type="button"
                      className="ui-menu-item"
                      onClick={() => {
                        setMenu(null);
                        toggleWorkingSetMember(w.id, "repos", repoBaseName(r));
                      }}
                    >
                      <Icon name="check" className={w.repos.includes(repoBaseName(r)) ? "wset-check" : "wset-check wset-check--off"} /> {w.name}
                    </button>
                  </li>
                ))}
              </>
            )}
            {/* The two bulk session actions, tidiest first in the order one reaches for them:
                put the running ones down, then shelve what is already stopped. */}
            {((onStopSessions && aliveCount > 0) || (onArchiveStopped && stoppedCount > 0) || onOpenArchived) && (
              <li className="ui-menu-sep" role="separator" />
            )}
            {onStopSessions && aliveCount > 0 && (
              <li>
                <button type="button" className="ui-menu-item" onClick={() => { setMenu(null); onStopSessions(); }}>
                  <Icon name="debug-stop" /> {tr("repo.stop_sessions")}
                  {tr("common.paren", { v: aliveCount })}
                </button>
              </li>
            )}
            {onArchiveStopped && stoppedCount > 0 && (
              <li>
                <button type="button" className="ui-menu-item" onClick={() => { setMenu(null); onArchiveStopped(); }}>
                  <Icon name="archive" /> {tr("repo.archive_stopped")}
                  {tr("common.paren", { v: stoppedCount })}
                </button>
              </li>
            )}
            {onOpenArchived && (
              <li>
                <button type="button" className="ui-menu-item" onClick={() => { setMenu(null); onOpenArchived(); }}>
                  <Icon name="history" /> {tr("repo.open_archived")}
                </button>
              </li>
            )}
            {(onDelete || onToggleLock) && <li className="ui-menu-sep" role="separator" />}
            {onToggleLock && (
              <li>
                <button type="button" className="ui-menu-item" onClick={() => { setMenu(null); onToggleLock(!r.locked); }}>
                  <Icon name={r.locked ? "unlock" : "lock"} /> {r.locked ? tr("repo.unlock") : tr("repo.lock")}
                </button>
              </li>
            )}
            {onDelete && (
              <li>
                <button
                  type="button"
                  className="ui-menu-item danger"
                  disabled={!!r.locked}
                  title={r.locked ? tr("repo.locked_hint") : undefined}
                  onClick={() => { setMenu(null); onDelete(); }}
                >
                  <Icon name="trash" /> {tr("repo.delete_wc")}
                </button>
              </li>
            )}
          </ul>,
          document.body,
        )}
      {branchOpen && (
        <BranchModal
          repoName={r.name}
          onClose={() => setBranchOpen(false)}
          onOpenWorktree={(folder) => {
            setBranchOpen(false);
            openRepoScm(folder);
          }}
          onChecked={() => {
            setBranchOpen(false);
            onBranchChanged?.();
          }}
        />
      )}
      {projectOpen && <ProjectModal repo={r.name} onClose={() => setProjectOpen(false)} />}
      {skillsOpen && (
        <Suspense fallback={null}>
          <RepoSkillsModal repo={r.name} onClose={() => setSkillsOpen(false)} />
        </Suspense>
      )}
      {shareOpen && r.workingCopyId && (
        <ShareCreateModal
          initialTarget={`${r.worktree ? "worktree" : "repo"}:${r.workingCopyId}`}
          onClose={() => setShareOpen(false)}
        />
      )}
      {launchModal && (
        <LaunchModal
          repo={r.name}
          branch={r.branch}
          path={r.path}
          kinds={agentKinds}
          access={access}
          initialKind={launchKind || undefined}
          claudeExpired={claudeExpired}
          // From a worktree, only in-place launch is offered — spawning a worktree
          // OFF a worktree yields a confusing double-@ name off the wrong base. New
          // worktrees are created from the base clone (any base branch). SVN has no
          // worktree at all (docs/log/41), so it too launches in place only.
          allowWorktree={!r.worktree && !isSvn && !r.unborn}
          isSvn={isSvn}
          isUnborn={!!r.unborn}
          onClose={() => setLaunchModal(false)}
          onLaunch={onStartWork}
        />
      )}
      {studioModal && (
        <Suspense fallback={null}>
          <StartStudioModal repo={r} onClose={() => setStudioModal(false)} />
        </Suspense>
      )}
    </li>
  );
}
