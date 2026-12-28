import { parseSearchQuery } from "../../lib/searchQuery.ts";
// The Auto-run view (ADR 0140, note of 2026-11-21): one compact row per run of a memo auto-run
// queue, grouped by the queue's category. Unattended work is listed here and not in the
// repository tree. A row opens the run's session; the sessions the run started (reviewers) sit
// one level under it, and finished runs fold into "Ended N".
import { NO_AUTOFILL } from "../../ui/noAutofill.ts";
import { queueLabel } from "../memo/queueLabel.ts";
import { memo, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { createPortal } from "react-dom";
import type { KeyboardEvent, MouseEvent } from "react";
import { Icon } from "../../ui/Icon.tsx";
import { Section } from "../../ui/Section.tsx";
import { IconButton } from "../../ui/Button.tsx";
import { usePublishedHeight } from "../../lib/usePublishedHeight.ts";
import { useActiveWorkingSet } from "../../lib/workingSetsStore.ts";
import { useLeftRail } from "../../core/store/leftRail.ts";
import { useMemoStore } from "../memo/store.ts";
import { useRunNow } from "../memo/runNow.ts";
import { MemoQueueSettingsModal } from "../memo/MemoQueueSettingsModal.tsx";
import { queueScope } from "../memo/queueSettingsCache.ts";
import { useT } from "../../lib/i18n/index.ts";
import { displayName, resumeClock, usageLimitState } from "../../lib/sessionview.ts";
import { useViewShown } from "../../lib/viewShown.ts";
import { raw, errText, sessionDelete } from "../../core/api/client.ts";
import { useDismiss } from "../../lib/useDismiss.ts";
import { useCloseOnAnchorScroll, useRowAnchor } from "../../lib/useCloseOnAnchorScroll.ts";
import { useMenuRoving } from "../../lib/useMenuRoving.ts";
import { placeFixed } from "../../lib/placeFixed.ts";
import { askConfirm } from "../../ui/confirmBridge.ts";
import { toast } from "../../ui/toast.ts";
import { agentOf } from "../../agents/registry.ts";
import { useLayoutStore } from "../../layout/store.ts";
import { activePane } from "../../layout/ops.ts";
import { useReposStore } from "../repos/store.ts";
import { StopSessionsModal } from "../repos/StopSessionsModal.tsx";
import { DeleteCopyModal } from "../repos/DeleteCopyModal.tsx";
import { sessionFolder, type RepoTreeNode } from "../../lib/project.ts";
import type { MemoQueue } from "../../types/memo.ts";
import { useSessionsStore } from "../sessions/store.ts";
import { SessionMenu } from "../sessions/SessionMenu.tsx";
import { useSessionActions } from "../sessions/useSessionActions.tsx";
import { isContextMenuKey, menuAnchor } from "../project/contextMenuKey.ts";
import { useWorkspaceStore } from "../../core/store/workspace.ts";
import type { Session } from "../../types/session.ts";
import { openSessionChat } from "../sessions/open.ts";
import { useLedgerWhile, useRefIndex } from "../sessions/useRefIndex.ts";
import { refQuery } from "../sessions/refSearch.ts";
import { runMatches } from "./filter.ts";
import { refreshAutoRuns, reloadAutoRuns, useAutoRunFeed, useScopedAutoRuns } from "./store.ts";
import { buildRuns, fmtElapsed, scopeRuns, waitsForMember, type RunRow } from "./runs.ts";
import { ancestorNames, planClearFinished, survivingDescendants, runStopScope, runWorktreeNode } from "./runActions.ts";
import "./autorun.css";

const STATE_KEY = { running: "autorun.state_running", waiting: "autorun.state_waiting", ended: "autorun.state_ended" } as const;

type RunPr = { state: "open" | "merged" | "closed"; draft?: boolean };
const prKind = (pr: RunPr) => (pr.draft && pr.state === "open" ? "draft" : pr.state);
// Draft keeps the plain (muted) badge; merged and closed tones live in autorun.css.
const prTone = (pr: RunPr) => ({ draft: "", open: "ui-badge-ok", merged: "autorun-pr-merged", closed: "autorun-pr-closed" })[prKind(pr)];
const PR_KEY = { open: "autorun.pr_open", merged: "autorun.pr_merged", closed: "autorun.pr_closed" } as const;

/** What an open dialog acts on, frozen when the menu item is chosen. The view owns the dialog
 *  (not the row) so it survives the row moving to "Ended" or the list refreshing under it. */
type RunDialog = { kind: "stop"; node: RepoTreeNode; only: Set<string> } | { kind: "delete"; node: RepoTreeNode };

/** Only one of the view's menus is open at a time. The menus dismiss on a pointer press or Escape,
 *  not on keyboard focus moving, so opening one announces itself and the others close. */
const MENU_OPENED = "autorun-menu-opened";
const announceMenu = (who: string) => window.dispatchEvent(new CustomEvent(MENU_OPENED, { detail: who }));
function useCloseOnOtherMenu(who: string, close: () => void) {
  const closeRef = useRef(close);
  closeRef.current = close;
  useEffect(() => {
    const h = (e: Event) => {
      if ((e as CustomEvent<string>).detail !== who) closeRef.current();
    };
    window.addEventListener(MENU_OPENED, h);
    return () => window.removeEventListener(MENU_OPENED, h);
  }, [who]);
}

/** Opens the session menu for one session at a screen point. The view owns the menu itself. */
type OpenSessionMenu = (s: Session, at: { x: number; y: number }) => void;

/** Right-click and the Menu key / Shift+F10 on a row button open the session menu for that row's
 *  session. Not on the li: the row's own "..." button must keep its run menu to itself. */
function menuHandlers(s: Session, openMenu: OpenSessionMenu) {
  return {
    onContextMenu: (e: MouseEvent<HTMLElement>) => {
      e.preventDefault();
      openMenu(s, { x: e.clientX, y: e.clientY });
    },
    onKeyDown: (e: KeyboardEvent<HTMLElement>) => {
      if (e.target !== e.currentTarget || !isContextMenuKey(e)) return;
      e.preventDefault();
      openMenu(s, menuAnchor(e.currentTarget));
    },
  };
}

/** The row's "..." menu: stop the run's sessions, delete its worktree. Both open the repository
 *  tree's own plan dialogs, which carry the confirmation. */
function RunMenu({ run, onDialog }: { run: RunRow; onDialog: (d: RunDialog) => void }) {
  const tr = useT();
  const repos = useReposStore((s) => s.repos);
  const [at, setAt] = useState<{ x: number; y: number } | null>(null);
  const btnRef = useRef<HTMLButtonElement>(null);
  const menuRef = useRef<HTMLUListElement>(null);
  const stop = runStopScope(run, repos);
  const sessions = useSessionsStore((s) => s.sessions);
  const wt = runWorktreeNode(run, repos, sessions);
  useDismiss([btnRef, menuRef], !!at, () => setAt(null));
  useCloseOnOtherMenu("run:" + run.root.name, () => setAt(null));
  useCloseOnAnchorScroll(btnRef, !!at, () => setAt(null));
  useMenuRoving(menuRef, !!at);
  useLayoutEffect(() => {
    if (at && menuRef.current) placeFixed(menuRef.current, at.x, at.y);
  });
  const open = () => {
    announceMenu("run:" + run.root.name);
    const r = btnRef.current?.getBoundingClientRect();
    setAt(r ? { x: r.left, y: r.bottom } : { x: 0, y: 0 });
  };
  return (
    <>
      <button
        type="button"
        ref={btnRef}
        className="autorun-run-menu"
        aria-label={tr("autorun.menu")}
        aria-haspopup="menu"
        aria-expanded={!!at}
        title={tr("autorun.menu")}
        onClick={() => (at ? setAt(null) : open())}
      >
        <Icon name="ellipsis" />
      </button>
      {at &&
        createPortal(
          <ul className="ui-menu" ref={menuRef} style={{ left: at.x, top: at.y }} role="menu" onMouseDown={(e) => e.stopPropagation()}>
            <li>
              <button type="button" className="ui-menu-item" disabled={!stop} onClick={() => { setAt(null); if (stop) onDialog({ kind: "stop", ...stop }); }}>
                <Icon name="debug-stop" /> {tr("autorun.stop_run")}
              </button>
            </li>
            {wt && (
              <li>
                <button type="button" className="ui-menu-item" onClick={() => { setAt(null); if (wt) onDialog({ kind: "delete", node: wt }); }}>
                  <Icon name="trash" /> {tr("autorun.delete_worktree")}
                </button>
              </li>
            )}
          </ul>,
          document.body,
        )}
    </>
  );
}

function RunItem({ run, now, onDialog, openMenu, activeName }: { run: RunRow; now: number; onDialog: (d: RunDialog) => void; openMenu: OpenSessionMenu; activeName: string | null }) {
  const tr = useT();
  const { root, item, pr, children } = run;
  const end = run.state === "ended" ? run.endedAt : now;
  const elapsed = Number.isFinite(run.startedAt) && Number.isFinite(end) ? fmtElapsed(end - run.startedAt) : "";
  const title = item ? `${item.label} ${item.title || displayName(root)}`.trim() : displayName(root);
  // The delivery's hold is a tree-wide snapshot. A newer session row can clear it
  // before the next queue poll, and a different child can still be holding the run.
  const limits = run.state === "ended" ? [] : [root, ...children].flatMap((s) => {
    if (s.movedTo) return [];
    const kind = usageLimitState(s, s.state, now);
    if (!kind) return [];
    const at = kind === "limited" && Date.parse(s.rateLimitResumeAt ?? "") > now
      ? resumeClock(s.rateLimitResumeAt, new Date(now))
      : "";
    return [{ kind, at }];
  });
  const limit = limits.find((s) => s.at) ?? limits[0];
  const limitLabel = limit?.kind === "spend_limit" ? tr("state.spend_limit")
    : limit?.at ? tr("state.rate_limited_at", { at: limit.at })
    : limit ? tr("state.rate_limited") : "";
  return (
    <li className={"autorun-run is-" + run.state} data-autorun-run={root.name} data-autorun-state={run.state}>
      <button
        type="button"
        className={"autorun-run-main" + (root.name === activeName ? " autorun-run-main--active" : "")}
        aria-current={root.name === activeName ? "true" : undefined}
        data-rail-row=""
        data-autorun-session={root.name}
        onClick={() => openSessionChat(root.name)}
        {...menuHandlers(root, openMenu)}
        title={tr("autorun.open", { name: root.name })}
      >
        <span className={"autorun-dot is-" + (limitLabel ? "waiting" : run.state)} role="img" aria-label={tr(STATE_KEY[run.state])} title={tr(STATE_KEY[run.state])} />
        <span className="autorun-title">{title}</span>
        {limitLabel && <span className="ui-badge ui-badge-warn autorun-limit">{limitLabel}</span>}
        {run.resumed && (
          <span className="autorun-resumed" title={tr("autorun.resumed_hint")}>
            {tr("autorun.resumed")}
          </span>
        )}
        {pr && (
          <span className="autorun-pr" title={tr("autorun.pr_title", { n: pr.number })}>
            <span className="autorun-pr-n">#{pr.number}</span>
            <span className={"ui-badge " + prTone(pr)} data-pr-state={prKind(pr)}>
              {prKind(pr) === "draft" ? tr("autorun.pr_draft") : tr(PR_KEY[pr.state])}
            </span>
          </span>
        )}
        {elapsed && <span className="autorun-elapsed">{elapsed}</span>}
      </button>
      <RunMenu run={run} onDialog={onDialog} />
      {children.length > 0 && (
        <ul className="autorun-kids">
          {children.map((c) => (
            <li key={c.name}>
              <button type="button" className={"autorun-kid" + (c.name === activeName ? " autorun-kid--active" : "")} aria-current={c.name === activeName ? "true" : undefined} data-rail-row="" data-autorun-session={c.name} onClick={() => openSessionChat(c.name)} {...menuHandlers(c, openMenu)} title={tr("autorun.open", { name: c.name })}>
                <span className={"autorun-dot is-" + (waitsForMember(c) ? "waiting" : c.alive ? "running" : "ended")} aria-hidden="true" />
                <span className="autorun-title">{displayName(c)}</span>
              </button>
            </li>
          ))}
        </ul>
      )}
    </li>
  );
}

/** The "..." menu of a category head: "Run now", the run history and the category's place in the
 *  Memo queue view, the last two of which that view already owns. */
function CategoryMenu({ categoryId, queue }: { categoryId: string; queue: MemoQueue | undefined }) {
  const tr = useT();
  const run = useRunNow(categoryId, queue);
  const [at, setAt] = useState<{ x: number; y: number } | null>(null);
  const btnRef = useRef<HTMLButtonElement>(null);
  const menuRef = useRef<HTMLUListElement>(null);
  useDismiss([btnRef, menuRef], !!at, () => setAt(null));
  useMenuRoving(menuRef, !!at);
  useCloseOnAnchorScroll(btnRef, !!at, () => setAt(null));
  useLayoutEffect(() => {
    if (at && menuRef.current) placeFixed(menuRef.current, at.x, at.y);
  });
  const reveal = (history: boolean, slotsFull = false) => {
    setAt(null);
    useLeftRail.getState().showView("memo");
    useMemoStore.getState().revealCategory(categoryId, history, slotsFull);
  };
  return (
    <>
      <button
        type="button"
        ref={btnRef}
        className="autorun-cat-act"
        aria-label={tr("autorun.cat_menu")}
        aria-haspopup="menu"
        aria-expanded={!!at}
        title={tr("autorun.cat_menu")}
        onClick={() => {
          const r = btnRef.current?.getBoundingClientRect();
          setAt(at ? null : r ? { x: r.left, y: r.bottom } : { x: 0, y: 0 });
        }}
      >
        <Icon name="ellipsis" />
      </button>
      {at &&
        createPortal(
          <ul className="ui-menu" ref={menuRef} style={{ left: at.x, top: at.y }} role="menu" onMouseDown={(e) => e.stopPropagation()}>
            <li>
              <button
                type="button"
                className="ui-menu-item"
                title={run.title}
                aria-label={run.title}
                // aria-disabled, not disabled: the roving focus skips a native disabled item, which
                // would leave the reason unreachable by keyboard.
                aria-disabled={run.reason !== "" || run.busy ? true : undefined}
                onClick={() => {
                  if (run.reason !== "" || run.busy) return;
                  setAt(null);
                  void run.press().then((r) => {
                    // The list behind the rows follows the start without waiting for its own poll.
                    if (r === "started") reloadAutoRuns();
                    // A slot was taken since the list was read: the history names who holds them.
                    if (r === "no_slot") reveal(true, true);
                  });
                }}
              >
                <Icon name="play" /> {tr("memo.d_fire")}
              </button>
            </li>
            <li>
              <button type="button" className="ui-menu-item" onClick={() => reveal(true)}>
                <Icon name="history" /> {tr("memo.autorun_deliveries")}
              </button>
            </li>
            <li>
              <button type="button" className="ui-menu-item" onClick={() => reveal(false)}>
                <Icon name="inbox" /> {tr("autorun.show_in_memo")}
              </button>
            </li>
          </ul>,
          document.body,
        )}
    </>
  );
}

/** A sub-header of a category ("Running / waiting N", "Ended N"). It pins under the category
 *  header inside its own group, so the next group's header takes its place as the list scrolls. */
function SubHead({ label, open, onToggle, kind }: { label: string; open: boolean; onToggle: () => void; kind: "live" | "ended" }) {
  return (
    <button type="button" className={"autorun-sub-head is-" + kind} data-rail-row="" aria-expanded={open} onClick={onToggle}>
      <Icon name={open ? "chevron-down" : "chevron-right"} />
      {label}
    </button>
  );
}

type CatFold = { live: boolean; ended: boolean };
const DEFAULT_FOLD: CatFold = { live: true, ended: false };

function Category({
  label,
  categoryId,
  queue,
  runs,
  now,
  onDialog,
  openMenu,
  onSettings,
  activeName,
  filtering,
  fold,
  onFold,
}: {
  label: string;
  fold: CatFold;
  onFold: (f: CatFold) => void;
  /** A filter is set: both groups are open, or a match inside "Ended" would be hidden. */
  filtering: boolean;
  /** The category's live queue settings (undefined: none are known). */
  queue: MemoQueue | undefined;
  /** "" for runs no queue category names: no settings, no history. */
  categoryId: string;
  runs: RunRow[];
  now: number;
  onDialog: (d: RunDialog) => void;
  openMenu: OpenSessionMenu;
  onSettings: (id: string) => void;
  activeName: string | null;
}) {
  const tr = useT();
  // Held by the view, not here: a category the filter hides unmounts, and its folds must survive.
  const { live: showLive, ended: showEnded } = fold;
  // Published on the section so the sub-headers pin directly under this header, wrapped or not.
  const headRef = usePublishedHeight<HTMLDivElement>("--autorun-cat-head-h");
  const live = runs.filter((r) => r.state !== "ended");
  const ended = runs.filter((r) => r.state === "ended");
  return (
    <section className="autorun-cat" data-autorun-category={label}>
      <div className="lp-group-head autorun-cat-head" ref={headRef}>
        <Icon name="repo" className="lp-group-head-ic" />
        <h3 className="autorun-cat-name">{label}</h3>
        {categoryId && (
          <>
            <button type="button" className="autorun-cat-act" aria-label={tr("memo.autorun_settings")} title={tr("memo.autorun_settings")} onClick={() => onSettings(categoryId)}>
              <Icon name="settings-gear" />
            </button>
            <CategoryMenu categoryId={categoryId} queue={queue} />
          </>
        )}
      </div>
      {live.length > 0 && (
        <div className="autorun-group" data-autorun-group="live">
          <SubHead kind="live" label={tr("autorun.running_head", { n: live.length })} open={showLive || filtering} onToggle={() => onFold({ ...fold, live: !fold.live })} />
          {(showLive || filtering) && (
            <ul className="autorun-list">
              {live.map((r) => (
                <RunItem key={r.root.name} run={r} now={now} onDialog={onDialog} openMenu={openMenu} activeName={activeName} />
              ))}
            </ul>
          )}
        </div>
      )}
      {ended.length > 0 && (
        <div className="autorun-group" data-autorun-group="ended">
          <SubHead kind="ended" label={tr("autorun.ended", { n: ended.length })} open={showEnded || filtering} onToggle={() => onFold({ ...fold, ended: !fold.ended })} />
          {(showEnded || filtering) && (
            <ul className="autorun-list">
              {ended.map((r) => (
                <RunItem key={r.root.name} run={r} now={now} onDialog={onDialog} openMenu={openMenu} activeName={activeName} />
              ))}
            </ul>
          )}
        </div>
      )}
    </section>
  );
}

/** "Clear finished runs": after one confirmation, offers the worktrees the ended runs created to the
 *  delete dialog at once (its own confirmation) and archives, in the background, the stopped
 *  sessions of ended runs that live outside those copies. */
/** Runs archived at the same time by "Clear finished runs" (sessions of one run stay sequential). */
const CLEAR_PARALLEL = 3;
/** Whether `g` is a session this batch archived below `s` in its run's group. */
function archivedBelow(g: Session, s: Session, group: Session[], archived: ReadonlySet<string>): boolean {
  if (g.name === s.name || !archived.has(g.name)) return false;
  const byName = new Map(group.map((x) => [x.name, x]));
  for (let c: Session | undefined = g, n = 0; c?.originSession && n <= group.length; c = byName.get(c.originSession), n++) {
    if (c.originSession === s.name) return true;
  }
  return false;
}

/** True only when the Agent's shelf (GET api/sessions/archived, relayed verbatim, so never the
 *  control plane's mirror that GET api/sessions falls back to) names every one of `sessions`. A
 *  session that goes to the trash instead of the shelf cannot be checked there, and counts as
 *  not on it. */
async function onShelf(sessions: Session[]): Promise<boolean> {
  if (sessions.some((x) => agentOf(x.kind).caps.ephemeral)) return false;
  const res = await bounded(raw("api/sessions/archived").catch(() => null));
  if (!res?.ok) return false;
  const j = await bounded(res.json().catch(() => null));
  if (!Array.isArray(j?.sessions)) return false;
  const shelved = new Set((j.sessions as { name?: string }[]).map((x) => x.name));
  return sessions.every((x) => shelved.has(x.name));
}

/** Longest wait for one archive request, its error body, or the list refresh after them. */
const CLEAR_WAIT_MS = 30000;

/** `p`, or null once CLEAR_WAIT_MS has passed: a request that never answers must not hold the
 *  dialog's Run back for good. The caller treats null as "not done". */
function bounded<T>(p: Promise<T>): Promise<T | null> {
  return new Promise((resolve) => {
    const t = setTimeout(() => resolve(null), CLEAR_WAIT_MS);
    p.then(
      (v) => { clearTimeout(t); resolve(v); },
      () => { clearTimeout(t); resolve(null); },
    );
  });
}

function ClearFinished({ runs }: { runs: RunRow[] }) {
  const tr = useT();
  const sessions = useSessionsStore((s) => s.sessions);
  const repos = useReposStore((s) => s.repos);
  const reposLoaded = useReposStore((s) => s.loaded);
  const closeSessionPanes = useLayoutStore((s) => s.closeSessionPanes);
  // `pending` while the background archive runs (the dialog is open but cannot start yet), `kept`
  // the offered copies what stayed listed took back (see planClearFinished's `settled`). `gen`
  // names the clear a dialog belongs to, so a slow earlier clear cannot touch a later dialog.
  const gen = useRef(0);
  const [del, setDel] = useState<{
    nodes: RepoTreeNode[];
    holds: Map<string, string[]>;
    pending: boolean;
    kept: ReadonlySet<string>;
  } | null>(null);
  const [busy, setBusy] = useState(false);
  const runsRef = useRef(runs);
  runsRef.current = runs;
  // Read at the moment of use: a member can start a session in a candidate copy while the
  // confirmation is open or the archive runs, and that session must not be swept along.
  const latest = (settled = false) => {
    const r = useReposStore.getState();
    return planClearFinished(runsRef.current, useSessionsStore.getState().sessions, r.repos, r.loaded, settled);
  };
  /** What the offered copies may still do, from the live list: the ones that may no longer go
   *  (something their sessions started stays listed outside them), and the dependencies between
   *  copies as they are now, including edges that appeared after the dialog opened. Only copies
   *  already on offer are named in `kept`; nothing is added to the dialog. */
  const recheckOf = (offered: RepoTreeNode[]): { kept: ReadonlySet<string>; holds: ReadonlyMap<string, readonly string[]> } => {
    const now = latest(true);
    const still = new Set(now.nodes.map((n) => n.repo.name));
    return { kept: new Set(offered.map((n) => n.repo.name).filter((n) => !still.has(n))), holds: now.holds };
  };
  const nothing = useMemo(() => {
    const p = planClearFinished(runs, sessions, repos, reposLoaded);
    return p.archive.length === 0 && p.nodes.length === 0;
  }, [runs, sessions, repos, reposLoaded]);
  const click = async () => {
    if (busy) return;
    if (latest().archive.length > 0) {
      const ok = await askConfirm({
        title: tr("autorun.clear"),
        body: tr("autorun.clear_confirm", { count: latest().archive.flat().length }),
        confirmLabel: tr("autorun.clear_do"),
      });
      if (!ok) return;
      // The dialog opens at once on the nodes the plan takes; the sessions inside those copies are
      // archived by the dialog per row, the rest here in the background.
      const plan = latest();
      const mine = ++gen.current;
      if (plan.nodes.length > 0) setDel({ nodes: plan.nodes, holds: plan.holds, pending: true, kept: new Set() });
      setBusy(true);
      let archived = 0;
      let failed = 0;
      const archivedNames = new Set<string>();
      const runGroup = async (group: Session[]) => {
        // Deepest first: a session whose archive failed keeps its ancestors, so the run stays
        // listed with everything below it and the next clear retries.
        const keep = new Set<string>();
        for (const s of group) {
          if (keep.has(s.name)) continue;
          const fail = (err: string) => {
            failed++;
            toast(tr("autorun.clear_failed", { name: s.name, err }));
            for (const n of ancestorNames(s.name, useSessionsStore.getState().sessions)) keep.add(n);
          };
          // The list is polled and a successful archive does not edit it, so a child archived here
          // and restored in another tab may never show as gone. Before a parent goes, the Agent's
          // own shelf has to list every child this batch archived under it; anything else
          // (restored, unreachable, no answer, a child that has no shelf) keeps the parent.
          const below = group.filter((g) => archivedBelow(g, s, group, archivedNames));
          if (below.length > 0 && !(await onShelf(below))) {
            fail("");
            continue;
          }
          // The plan is older than the queue ahead of this request: the session may have been
          // resumed, locked or moved meanwhile, and /archive stops a running one. Gone already
          // is as good as archived. A child this batch archived and the shelf confirmed is passed
          // over even while the list still shows it.
          const list = useSessionsStore.getState().sessions;
          const cur = list.find((x) => x.name === s.name);
          if (!cur) continue;
          if (
            cur.alive ||
            cur.locked ||
            sessionFolder(cur) !== sessionFolder(s) ||
            survivingDescendants(s.name, list, archivedNames).length > 0
          ) {
            fail("");
            continue;
          }
          // An answer that never comes is not a success: the session may or may not have gone,
          // and the list read afterwards decides what stays held. The check above reads a list
          // that can be behind a restore in another tab, so the Agent asks again under its meta
          // lock and refuses (409 run_child_listed) while anything the run started below is
          // listed; the refusal keeps the session and its ancestors like any failure. An Agent
          // without the condition ignores it and archives as before.
          const res = await bounded(
            (agentOf(s.kind).caps.ephemeral
              ? sessionDelete(s.name, { stop: true })
              : raw(`api/sessions/${encodeURIComponent(s.name)}/archive?unless_run_child=1`, { method: "POST" })
            ).catch(() => null),
          );
          if (res?.ok) {
            archived++;
            archivedNames.add(s.name);
            closeSessionPanes(s.name);
            continue;
          }
          const j = await bounded(res?.json().catch(() => null) ?? Promise.resolve(null));
          fail(j?.error ? errText(j.error) : "");
        }
      };
      try {
        const queue = [...plan.archive];
        await Promise.all(
          Array.from({ length: Math.min(CLEAR_PARALLEL, queue.length) }, async () => {
            for (let g = queue.shift(); g; g = queue.shift()) await runGroup(g);
          }),
        );
      } finally {
        await bounded(useSessionsStore.getState().refresh());
        // The dialog counted this archive as done when it opened. A session that stayed would be
        // unreachable from its run once the copy and the root go, so the copies it takes back are
        // held in the dialog, and the next clear finds them again. Read from the list itself, not
        // from what failed: it also holds what appeared meanwhile, and a request that timed out.
        if (gen.current === mine) setDel((d) => (d ? { ...d, pending: false, kept: recheckOf(plan.nodes).kept } : d));
        setBusy(false);
      }
      if (archived > 0 && failed === 0) toast(tr("autorun.cleared", { count: archived }), { kind: "success" });
      return;
    }
    const { nodes, holds } = latest();
    if (nodes.length > 0) {
      gen.current++;
      setDel({ nodes, holds, pending: false, kept: new Set() });
    }
  };
  return (
    <>
      <IconButton icon={busy ? "loading" : "clear-all"} spin={busy} className="autorun-clear" label={tr("autorun.clear")} disabled={nothing || busy} onClick={() => void click()} />
      {del && (
        <DeleteCopyModal nodes={del.nodes} holds={del.holds} pending={del.pending} keptBack={del.kept} recheck={() => recheckOf(del.nodes)} onClose={() => setDel(null)} onDeleted={(count) => toast(tr("rp.del.done", { count }), { kind: "success" })} />
      )}
    </>
  );
}

export const AutoRunSection = memo(function AutoRunSection() {
  const tr = useT();
  const sessions = useSessionsStore((s) => s.sessions);
  const shown = useViewShown();
  useAutoRunFeed(shown);
  // The bar's own read may be minutes old when the view comes back.
  useEffect(() => {
    if (shown) refreshAutoRuns();
  }, [shown]);
  const { queues, tenantEnabled, deliveries, runCapacity } = useScopedAutoRuns();
  const reload = reloadAutoRuns;
  const wset = useActiveWorkingSet();
  const [dialog, setDialog] = useState<RunDialog | null>(null);
  // The session menu is the view's, not a row's: its confirmation and share/handoff dialogs then
  // survive the row moving between "Running" and "Ended" or leaving the list after an archive.
  // `s` is kept after the menu closes for the same reason (the menu hosts those dialogs).
  const actions = useSessionActions();
  const workspaceRunning = useWorkspaceStore((st) => st.state) === "running";
  const [menu, setMenu] = useState<{ s: Session; at: { x: number; y: number }; open: boolean } | null>(null);
  const openMenu = useCallback<OpenSessionMenu>((s, at) => {
    announceMenu("session");
    setMenu({ s, at, open: true });
  }, []);
  useCloseOnOtherMenu("session", () => setMenu((m) => (m ? { ...m, open: false } : m)));
  const menuSession = menu ? (sessions.find((x) => x.name === menu.s.name) ?? menu.s) : null;
  // The category is kept as it was when the dialog opened: its settings can be removed in another
  // tab meanwhile, and the dialog then holds text its refused save asks the member to copy.
  const [settingsFor, setSettingsFor] = useState<{ categoryId: string; category: string; repo: string; scope: string } | null>(null);
  const openSettings = (id: string) => {
    const q = queues.find((x) => x.categoryId === id);
    if (q) setSettingsFor({ categoryId: id, category: q.category, repo: q.repo, scope: queueScope() });
  };
  const [reloading, setReloading] = useState(false);
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const id = setInterval(() => setNow(Date.now()), 30000);
    return () => clearInterval(id);
  }, []);
  const allRuns = useMemo(() => buildRuns(sessions, deliveries), [sessions, deliveries]);
  const runs = useMemo(() => scopeRuns(allRuns, queues, wset), [allRuns, queues, wset]);
  // The session open in the focused pane marks its run row or child row, as the Sessions view
  // marks its own active row.
  const activeName = useLayoutStore((st) => activePane(st.layout)?.session ?? null);
  // Scrolls only, never focuses: keyboard focus stays where the member put it. A row inside a
  // closed "Ended N" fold is not rendered, so it is not found and the fold stays closed.
  // A category the queue list no longer names (its settings were deleted) is "Other runs" too.
  const keyOf = (id: string) => (queues.some((q) => q.categoryId === id) ? id : "");
  // Where the row sits: it can appear late (sessions read) or move between categories (a run no
  // delivery names yet is under "Other runs"), so a change of place scrolls again; a plain
  // re-poll leaves it unchanged and does not.
  const place = (() => {
    const r = activeName ? runs.find((x) => x.root.name === activeName || x.children.some((c) => c.name === activeName)) : undefined;
    return r ? [r.root.name, keyOf(r.categoryId), r.state === "ended" ? "ended" : "live"].join("\u0000") : "";
  })();
  useEffect(() => {
    if (!shown || !activeName || !place) return;
    const id = requestAnimationFrame(() => {
      document.querySelector<HTMLElement>(".autorun-view [aria-current='true']")?.scrollIntoView({ block: "nearest" });
    });
    return () => cancelAnimationFrame(id);
  }, [shown, activeName, place]);
  const labelOf = (id: string): string => {
    const q = queues.find((x) => x.categoryId === id);
    return q ? queueLabel(q) || tr("memo.autorun") : tr("autorun.other");
  };
  const [folds, setFolds] = useState<Record<string, CatFold>>({});
  const [q, setQ] = useState("");
  const terms = parseSearchQuery(q);
  const refs = useRefIndex();
  useLedgerWhile(terms.some((term) => !!refQuery(term.text)));
  const filterBarRef = usePublishedHeight<HTMLDivElement>("--autorun-filter-h");
  const viewRef = useRef<HTMLDivElement>(null);
  const menuRowRef = useRowAnchor(viewRef, "data-autorun-session", menu?.open ? menu.s.name : undefined);
  useCloseOnAnchorScroll(menuRowRef, !!menu?.open, () => setMenu((m) => (m ? { ...m, open: false } : m)));
  const shownRuns = terms.length ? runs.filter((r) => runMatches(r, labelOf(keyOf(r.categoryId)), terms, refs)) : runs;
  const ids = [...new Set(shownRuns.map((r) => keyOf(r.categoryId)))];
  const active = runCapacity ? `${runCapacity.open} / ${runCapacity.limit}` : allRuns.filter((r) => r.state !== "ended").length;
  const doReload = async () => {
    setReloading(true);
    reload();
    await useSessionsStore.getState().refresh();
    setReloading(false);
  };
  // Not in another tenant or account: the category is not theirs.
  const settingsTarget = settingsFor?.scope === queueScope() ? settingsFor : null;
  const settingsQueue = settingsTarget ? queues.find((q) => q.categoryId === settingsTarget.categoryId) : undefined;
  // Rendered whether or not a run is left: deleting a run's last sessions empties the list while
  // the dialog is still showing its outcome.
  const dialogs = (
    <>
      {dialog?.kind === "stop" && (
        <StopSessionsModal
          node={dialog.node}
          only={dialog.only}
          onClose={() => setDialog(null)}
          onDone={(now, after) => {
            const parts = [
              ...(now > 0 ? [tr("rp.stop.done_now", { count: now })] : []),
              ...(after > 0 ? [tr("rp.stop.done_after", { count: after })] : []),
            ];
            toast(parts.join(tr("common.list_sep")), { kind: "success" });
          }}
        />
      )}
      {dialog?.kind === "delete" && (
        <DeleteCopyModal node={dialog.node} onClose={() => setDialog(null)} onDeleted={(count) => toast(tr("rp.del.done", { count }), { kind: "success" })} />
      )}
      {settingsTarget && (
        <MemoQueueSettingsModal
          key={settingsTarget.categoryId}
          categoryId={settingsTarget.categoryId}
          categoryName={settingsQueue?.category ?? settingsTarget.category}
          repo={settingsQueue?.repo ?? settingsTarget.repo}
          queue={settingsQueue}
          tenantEnabled={tenantEnabled}
          destinations={queues
            .filter((q) => q.categoryId !== settingsTarget.categoryId)
            .map((q) => ({ id: q.categoryId, label: q.repo ? q.repo + " / " + q.category : q.category }))}
          onClose={() => setSettingsFor(null)}
          // The save already wrote the shared cache; the refetches only reconcile with the server.
          onChanged={() => {
            reload();
            useMemoStore.getState().bump();
          }}
        />
      )}
    </>
  );
  return (
    <Section
      id="autorun"
      title={tr("memo.autorun")}
      icon="play"
      count={active}
      actions={
        <>
          <ClearFinished runs={runs} />
          <IconButton icon={reloading ? "loading" : "refresh"} spin={reloading} label={tr("autorun.reload")} disabled={reloading} onClick={() => void doReload()} />
        </>
      }
    >
      {/* Quick filter, as the Repositories view's: Escape clears, Enter moves to the first row. */}
      <div ref={filterBarRef} className="proj-filter-bar autorun-filter-bar">
        <div className="proj-filter">
          <Icon name="search" />
          <input {...NO_AUTOFILL}
            value={q}
            onChange={(e) => setQ(e.target.value)}
            onKeyDown={(e) => {
              if (e.nativeEvent.isComposing || e.keyCode === 229) return;
              if (e.key === "Escape") setQ("");
              else if (e.key === "Enter") {
                e.preventDefault();
                viewRef.current?.querySelector<HTMLElement>("[data-rail-row]")?.focus();
              }
            }}
            placeholder={tr("autorun.filter_ph")}
            aria-label={tr("autorun.filter_aria")}
            title={tr("common.search_terms")}
          />
          {q && (
            <button type="button" className="proj-filter-clear" title={tr("pj.clear")} onClick={() => setQ("")}>
              <Icon name="close" />
            </button>
          )}
        </div>
      </div>
      <div className="autorun-view" ref={viewRef}>
        {runs.length === 0 && <div className="pane-empty">{tr("autorun.none")}</div>}
        {runs.length > 0 && shownRuns.length === 0 && <div className="pane-empty" data-autorun-nomatch="">{tr("autorun.no_match")}</div>}
        {ids.map((id) => (
          <Category
            key={id}
            label={labelOf(id)}
            categoryId={id}
            queue={queues.find((q) => q.categoryId === id)}
            runs={shownRuns.filter((r) => keyOf(r.categoryId) === id)}
            filtering={terms.length > 0}
            fold={folds[id] ?? DEFAULT_FOLD}
            onFold={(f) => setFolds((m) => ({ ...m, [id]: f }))}
            now={now}
            onDialog={setDialog}
            openMenu={openMenu}
            onSettings={openSettings}
            activeName={activeName}
          />
        ))}
      </div>
      {dialogs}
      {menu && menuSession && (
        <SessionMenu
          s={menuSession}
          actions={actions}
          running={workspaceRunning}
          open={menu.open}
          place={(el) => placeFixed(el, menu.at.x, menu.at.y)}
          onClose={() => setMenu((m) => (m ? { ...m, open: false } : m))}
        />
      )}
    </Section>
  );
});
