// Pane — one slot of the main-area layout. The terminal stays mounted (just
// hidden) while the pane shows another view, so the PTY socket and scrollback
// survive switching kinds. Ported from the old console onto the content union.
import { useEffect, useMemo, useRef, useState } from "react";
import type { CSSProperties, DragEvent as RDragEvent, WheelEvent as RWheelEvent } from "react";
import type { Cell, Pane as PaneT } from "../../layout/types.ts";
import { ordClass } from "../../layout/badges.ts";
import { usePaneHover, hoverMatches } from "../../lib/panehover.tsx";
import { useLayoutStore } from "../../layout/store.ts";
import { useSessionListIsCurrent, useSessionsStore } from "../sessions/store.ts";
import { useSessionUI } from "../sessions/ui.ts";
import { SessionMenu } from "../sessions/SessionMenu.tsx";
import { useSessionActions } from "../sessions/useSessionActions.tsx";
import { useUnreadSessions } from "../notifications/unread.ts";
import { isWaiting } from "../sessions/waiting.ts";
import { ScmPane } from "../scm/ScmPane.tsx";
import { shownSession } from "../sessions/shown.ts";
import { isContextMenuKey, synthContextMenu } from "../project/contextMenuKey.ts";
import { useWorkspaceStore } from "../../core/store/workspace.ts";
import { placeFixed } from "../../lib/placeFixed.ts";
import { TerminalView } from "../terminal/TerminalView.tsx";
import { MirrorView } from "../mirror/MirrorView.tsx";
import { agentOf } from "../../agents/registry.ts";
import { FileView } from "../viewer/FileView.tsx";
import { ReaderView } from "../viewer/ReaderView.tsx";
import { DocView } from "../viewer/DocView.tsx";
import { DiffView } from "../viewer/DiffView.tsx";
import type { DiffEdit } from "../viewer/DiffView.tsx";
import { ChatView } from "../chat/ChatView.tsx";
import { ensureConvs, useChatStore, useChatTitles } from "../chat/store.ts";
import { ConversationMenu } from "../chat/ConversationMenu.tsx";
import { UntilLeft } from "../chat/useLeft.ts";
import { useSettings } from "../../lib/settings.ts";
import { coarsePointer } from "../../lib/device.ts";
import { findScroller, VIEWER_KINDS } from "../../lib/keyScroll.ts";
import { useT } from "../../lib/i18n/index.ts";
import { hintSuffix } from "../keys/keyHint.ts";
import { Button, IconButton } from "../../ui/Button.tsx";
import { Icon } from "../../ui/Icon.tsx";
import { StateIcon } from "../../ui/WorkSpinner.tsx";
import { cx } from "../../ui/cx.ts";
import { isManagedSession } from "../../types/session.ts";
import type { Session } from "../../types/session.ts";
import type { ConversationMeta } from "../../types/chat.ts";
import { PaneFind } from "./PaneFind.tsx";
import { BrowserPane } from "../browser/BrowserPane.tsx";
import { BrowserAttachPane } from "../browser/BrowserAttachPane.tsx";
import { BrowserUnavailable } from "../browser/BrowserUnavailable.tsx";
import { useBrowserUnavailable } from "../browser/availability.ts";
import { EngineAddView } from "../settings/admin/adminEngineAdd.tsx";
import { SessionsOverview } from "../overview/SessionsOverview.tsx";
import { GalleryView } from "../gallery/GalleryView.tsx";
import { ImagegenView } from "../imagegen/ImagegenView.tsx";
import { cachedStudioSummary, ensureStudioList, useStudioCache } from "../imagegen/studioCache.ts";
import { studioName as studioNameOf } from "../imagegen/studios.ts";
import { StudioRedirect } from "../imagegen/parts/StudioRedirect.tsx";
import { ProjectView } from "../projects/ProjectView.tsx";
import { useProjects, useProjectsStore } from "../projects/store.ts";
import { AssistantMain } from "../assistant/AssistantMain.tsx";
import { FleetGraphView } from "../fleetgraph/FleetGraphView.tsx";
import { MemoryView } from "../memory/MemoryView.tsx";
import { MemoryEntryView } from "../memory/MemoryEntryView.tsx";
import { SharedSessionView } from "../sharing/SharedSessionView.tsx";
import { useSharedSessionsStore } from "../sharing/store.ts";
import { canPopout, openPanePopout } from "./popout.ts";
import { usePopoutMode } from "../../lib/popoutMode.ts";
import type { PaneView } from "../../layout/types.ts";
import { paneTitle } from "./paneTitle.ts";
import { acceptsPaneDrag, setTabDragShield, tabOwnsDrop } from "./paneDnd.ts";
import { stateClass, stateInfo } from "../../lib/sessionview.ts";
import { kindClass, kindColorClasses, kindIcon, kindLabel } from "../../lib/sessionkind.ts";
import { HomeView } from "../home/HomeView.tsx";
import { openHome } from "../home/open.ts";

// The family fold is optional on PaneContent (a layout written before it existed has no
// such field), and one shared empty array keeps "nothing folded" from being a new prop
// identity on every render of every pane.
const EMPTY_COLLAPSED: string[] = [];

// Drag payload MIME — identifies a pane-to-pane drag (vs any other drag).
const DND = "application/x-af-pane";
const TAB_DND = "application/x-af-pane-tab";


interface PaneProps {
  cell: Cell;
  pane?: PaneT;
  style?: CSSProperties;
  active?: boolean;
  single?: boolean;
  /** The tabbed-grid profile shows a tab strip even for its sole view. */
  tabbed?: boolean;
  canSplitRight?: boolean;
  canSplitDown?: boolean;
  canClose?: boolean;
  canDrag?: boolean;
  onActivate: (id: string) => void;
  onClose: (id: string, remove?: boolean) => void;
  onSwap: (aId: string, bId: string) => void;
  onDropSplit: (srcId: string, refId: string, dir: "right" | "down") => void;
  sessionMeta?: Session | null;
  ordinal?: number | null;
}

export function Pane(props: PaneProps) {
  return props.pane ? <PopulatedPane {...props} pane={props.pane} /> : <EmptyPane {...props} />;
}

function EmptyPane({ cell, style, active, tabbed, canSplitRight, canSplitDown, canClose, canDrag, onActivate, onClose, onSwap, onDropSplit, ordinal }: PaneProps) {
  const tr = useT();
  return (
    <div
      className={cx("pane", active && "pane--active", tabbed && "tabbed", ordinal ? ordClass(ordinal) : "")}
      style={style}
      data-cell-id={cell.id}
      onMouseDownCapture={() => onActivate(cell.id)}
      onDragOver={(e) => { if (e.dataTransfer.types.includes(TAB_DND) || e.dataTransfer.types.includes(DND)) e.preventDefault(); }}
      onDrop={(e) => {
        const tabId = e.dataTransfer.getData(TAB_DND);
        const sourceCellId = e.dataTransfer.getData(DND);
        if (!tabId && !sourceCellId) return;
        e.preventDefault();
        if (tabId) setTabDragShield(false);
        const rect = e.currentTarget.getBoundingClientRect();
        const right = canSplitRight && (e.clientX - rect.left) / rect.width >= 0.7;
        const down = canSplitDown && (e.clientY - rect.top) / rect.height >= 0.7;
        const dir = down ? "down" : right ? "right" : null;
        const store = useLayoutStore.getState();
        if (tabId) dir ? store.dropSplitTab(tabId, cell.id, dir) : store.moveTab(tabId, cell.id);
        else if (sourceCellId) dir ? onDropSplit(sourceCellId, cell.id, dir) : onSwap(sourceCellId, cell.id);
      }}
    >
      {tabbed && <div className="pane-tabs" data-no-swipe="" role="tablist" aria-label={tr("display.pane_layout_tabs")} />}
      {canDrag && <button type="button" className={cx("pane-grip", ordinal ? "pane-ord " + ordClass(ordinal) : "")} data-no-swipe="" draggable onDragStart={(e) => { e.dataTransfer.setData(DND, cell.id); e.dataTransfer.effectAllowed = "move"; }}>{ordinal}</button>}
      {/* The sole empty cell is both a brand-new member's first screen (the initial layout is
          an emptyCell, views: [], so no pane exists) and what "close all" leaves. Home there
          gives both a next step. canClose is false exactly for that cell (PaneHost). Other
          empty cells of a split stay placeholders, so Home never appears twice. */}
      {!canClose ? (
        <HomeView embedded />
      ) : (
        <div className="pane-blank">
          <span>{tr("pane.no_session")}</span>
          {active && (
            <Button variant="ghost" icon="home" onClick={() => openHome()}>
              {tr("pane.open_home")}
            </Button>
          )}
        </div>
      )}
      {canClose && <div className="pane-controls"><IconButton icon="close" label={tr("ui.close_pane_hint")} onClick={() => onClose(cell.id, true)} /></div>}
    </div>
  );
}

function PopulatedPane({
  cell,
  pane,
  style,
  active,
  single,
  tabbed,
  canSplitRight,
  canSplitDown,
  canClose,
  canDrag,
  onActivate,
  onClose,
  onSwap,
  onDropSplit,
  sessionMeta,
  ordinal,
}: PaneProps & { pane: PaneT }) {
  // `pane` is required here, not narrowed by an early return: Pane() already routes a cell
  // without one to EmptyPane, and a `return null` above the hooks would make every hook
  // below it conditional (rules-of-hooks).
  const tr = useT();
  const paneRef = useRef<HTMLDivElement>(null);
  const isTerm = pane.content.kind === "terminal";
  const browserUnavailable = useBrowserUnavailable();
  // Minimal pop-out tab: hide the pop-out button (the pane already IS its own
  // tab); reappears after expanding (「展開」) to full-console mode.
  const popoutTabMode = usePopoutMode();
  // Cross-highlight: glow this pane while its rail row / mini-map cell is
  // hovered (and vice-versa). Keyed by pane id or a shared session name.
  const { hover, setHover } = usePaneHover();
  const hovered = hoverMatches(hover, cell.id, pane.session);
  const ordCls = ordinal ? ordClass(ordinal) : "";
  // null when not a drop target; else the pointer's zone: 'center' → swap;
  // 'right'/'down' → tear the dragged pane off into a new split.
  const [zone, setZone] = useState<string | null>(null);

  // Read-only viewer panes (file / diff / scm / …) have no input to autofocus, so opening one
  // left the keyboard with no scroll target — ↑/↓ did nothing until you clicked the content.
  // When such a pane is active or its content changes, move focus onto its scroller so the
  // arrows/PageUp-Down/Space scroll it right away. Content loads async and each view uses a
  // different scroller class, so we locate it by geometry (findScroller) and watch for it to
  // appear via a MutationObserver rather than a single post-render attempt. Never steals focus
  // already inside the pane (a clicked link/button); no-op on touch (would summon the keyboard).
  const contentKey = JSON.stringify(pane.content); // re-focus when the opened target changes
  useEffect(() => {
    if (!active || coarsePointer() || !VIEWER_KINDS.has(pane.content.kind)) return;
    const root = paneRef.current;
    if (!root) return;
    let done = false;
    const tryFocus = () => {
      if (done) return;
      if (root.contains(document.activeElement)) {
        done = true; // focus already inside (e.g. a clicked link) — leave it alone
        return;
      }
      const el = findScroller(root);
      if (!el) return; // scroller not present / not overflowing yet — keep watching
      if (!el.hasAttribute("tabindex")) el.tabIndex = -1; // focusable, but out of Tab order
      el.focus({ preventScroll: true });
      done = true;
    };
    tryFocus(); // synchronous content (e.g. DiffView) lands immediately
    if (done) return;
    const obs = new MutationObserver(tryFocus); // async content (fetch → render) lands here
    obs.observe(root, { childList: true, subtree: true });
    const timer = window.setTimeout(() => obs.disconnect(), 3000);
    return () => {
      obs.disconnect();
      window.clearTimeout(timer);
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [active, contentKey]);

  // Markdown mirror (case-A): a claude session pane can swap its raw terminal for
  // a read-mostly chat view. A stopped session opened as chat starts DETACHED
  // (read-only history, no resume) — the "resume and continue" (「再開して続ける」) or
  // terminal (「ターミナル」) toggle attaches.
  const chat = pane.content.kind === "terminal" && pane.content.chat;
  const [mirror, setMirror] = useState(chat === true);
  const [attached, setAttached] = useState(!chat || sessionMeta?.alive === true);
  // Re-sync when the pane's session/chat descriptor changes (a new session opened
  // here — and in the tabbed profile, merely selecting another tab of this cell:
  // one Pane instance is reused, only the props swap). Local toggles persist
  // within the same session.
  //
  // Adjusted DURING RENDER, never from an effect. An effect commits the STALE
  // `mirror` first and the browser paints that frame before the effect corrects
  // it — switching from a file tab to a chat-mirror session tab flashed one frame
  // of raw TUI before the mirror appeared. A render-phase update to this same
  // component is discarded before the commit, so nothing is ever painted.
  const descKey = `${pane.session ?? ""} ${chat ? "1" : "0"}`;
  const [syncedKey, setSyncedKey] = useState(descKey);
  if (syncedKey !== descKey) {
    setSyncedKey(descKey);
    setMirror(chat === true);
    setAttached(!chat || sessionMeta?.alive === true);
  }
  // Track liveness: alive → attach (connecting doesn't resume); stopped → detach
  // to read-only so nothing silently resumes. Runs only on an alive CHANGE, so a
  // user resume (attached=true while alive still false) isn't undone.
  useEffect(() => {
    if (sessionMeta?.alive === true) setAttached(true);
    else if (sessionMeta?.alive === false) setAttached(false);
  }, [sessionMeta?.alive]);
  // A managed (paneless) session (docs/log/27 §10) has no tmux pane, so the terminal is never
  // mounted and the mirror (chat) is permanently the primary UI.
  const managed = isManagedSession(sessionMeta);
  // The mirror is offered only for agents with the `chat` capability (claude —
  // /messages is claude-only). Guard on loaded sessionMeta.
  const canMirror = isTerm && !!pane.session && !!sessionMeta && agentOf(sessionMeta.kind).caps.chat;
  const showMirror = canMirror && (mirror || managed);
  // The terminal (「ターミナル」) toggle also resumes a stopped session (attach is explicit).
  const setPaneTarget = useLayoutStore((s) => s.setPaneTarget);
  const onToggleMirror = (toChat: boolean) => {
    // A project's pane gives way to its coordinator's mirror and not to a raw terminal, which it
    // tells by the layout: for a coordinator the toggle is written there.
    if (sessionMeta?.coordinator) setPaneTarget(pane.id, { content: { kind: "terminal", chat: toChat } });
    if (toChat) setMirror(true);
    else {
      setMirror(false);
      onResume();
    }
  };

  // Per-pane line-wrap override for text views (null = follow the global setting).
  const setPaneWrap = useLayoutStore((s) => s.setPaneWrap);
  const selectTab = useLayoutStore((s) => s.selectTab);
  const closeTab = useLayoutStore((s) => s.closePane);
  const moveTab = useLayoutStore((s) => s.moveTab);
  const dropSplitTab = useLayoutStore((s) => s.dropSplitTab);
  const sessions = useSessionsStore((s) => s.sessions);
  const sessionByName = useMemo(() => new Map(sessions.map((s) => [s.name, s] as const)), [sessions]);
  const studioCache = useStudioCache();
  // A shared-session tab isn't backed by a local Session — it needs its own
  // name/kind, kept in the recipient-side store (docs/log/59) instead.
  const sharedSessions = useSharedSessionsStore((s) => s.sessions);
  const sharedById = useMemo(() => new Map(sharedSessions.map((s) => [s.id, s] as const)), [sharedSessions]);
  // Same for a chat tab: its title lives in the conversation, not the pane. Only the
  // SELECTED tab has a mounted ChatView, so the background ones would read "chat" (チャット)
  // forever — pull the list in once for them (the rail may not be mounted at all).
  const chatTitles = useChatTitles();
  const hasChatTab = cell.views.some((v) => v.content.kind === "chat" && v.content.conversationId);
  useEffect(() => {
    if (hasChatTab) void ensureConvs();
  }, [hasChatTab]);
  // Right-click on a tab: the same menu as a session row in the left rail, at the cursor.
  // Clearing `open` keeps the element mounted — SessionMenu owns the handoff/share dialogs,
  // which outlive the menu itself, so unmounting it would take them down with it.
  const wsRunning = useWorkspaceStore((s) => s.state) === "running";
  const hasStudioTab = cell.views.some((v) => v.content.kind === "imagegen");
  useEffect(() => {
    if (hasStudioTab && wsRunning) ensureStudioList();
  }, [hasStudioTab, wsRunning]);
  const { projects, scope: projectsScope } = useProjects();
  const loadProjects = useProjectsStore((s) => s.load);
  const hasProjectTab = cell.views.some((v) => v.content.kind === "project");
  const projectsKnown = projects !== null;
  useEffect(() => {
    if (hasProjectTab && wsRunning && !projectsKnown) void loadProjects();
  }, [hasProjectTab, wsRunning, projectsKnown, projectsScope, loadProjects]);
  const sessionActions = useSessionActions();
  const [tabMenu, setTabMenu] = useState<{ session: string; x: number; y: number; open: boolean } | null>(null);
  const tabMenuSession = tabMenu ? sessionByName.get(tabMenu.session) ?? null : null;
  // Right-click on an assistant chat tab: the left rail's conversation menu. Kept apart from
  // tabMenu because it is keyed by conversation, not session. A tab whose conversation is not
  // in the list (a draft, or one deleted elsewhere) has no menu and keeps the browser's.
  // The opened meta is kept as a snapshot: the menu owns the rename dialog, and a list that
  // empties while it is open (workspace stopped) must not unmount it and drop the typed title.
  const convList = useChatStore((s) => s.convs);
  const [convTabMenu, setConvTabMenu] = useState<{ c: ConversationMeta; x: number; y: number; open: boolean } | null>(null);
  const settings = useSettings();
  const wrapOn = pane.wrap ?? settings.wrap;
  const canWrap =
    pane.content.kind === "file" || pane.content.kind === "diff" || pane.content.kind === "wtdiff";

  // Resume a stopped session EXPLICITLY (the terminal WS is connect-only): POST
  // /start, then attach. An already-alive session just attaches.
  //
  // `resuming` exists so the in-flight state is its OWN fact rather than something
  // inferred from `attached`. Reading the spinner off `attached` latched: a failed
  // resume left attached=true, and the recovery effect above only fires on a CHANGE
  // of sessionMeta.alive — which a failed resume never produces — so the pane sat on
  // "resuming" (再開中…) forever with the button gone and no error. Now the spinner ends with the
  // request, and `attached` is only latched when the backend actually accepted.
  //
  // A stopped SSM session goes through the login modal instead (#1025), the same route as
  // the rail menu's resume: it POSTs /start itself and shows the SSO device code when the
  // token has expired. Its onReady focuses this pane, and the attach follows from the alive
  // effect above once the session list reports the session running. That can be before ready
  // (the login runs inside the session's pane); the agent reads the device URL with
  // `capture-pane -J`, so the resize an attach brings does not break it.
  const startSession = useSessionsStore((s) => s.start);
  const openSsmResume = useSessionUI((u) => u.openSsmResume);
  const [resuming, setResuming] = useState(false);
  const onResume = () => {
    if (sessionMeta?.alive !== true && pane.session && sessionMeta?.kind === "ssm") {
      openSsmResume(pane.session, false);
      return;
    }
    void (async () => {
      if (sessionMeta?.alive !== true && pane.session) {
        setResuming(true);
        const ok = await startSession(pane.session); // toasts on failure
        setResuming(false);
        if (!ok) return; // leave the resume (再開) button armed for a retry
      }
      setAttached(true);
    })();
  };

  // The control cluster overlays the pane's top-right; every view header
  // reserves right padding for it. Button count varies per pane (popout/wrap/
  // close), so publish it as --pane-ctl-n and let CSS derive the reserved
  // width (--pane-ctl-w, panes.css) instead of per-view magic numbers.
  const showPopout = popoutTabMode !== "popout" && canPopout(pane);
  const ctlCount = (showPopout ? 1 : 0) + (canWrap ? 1 : 0) + (canClose ? 1 : 0);
  const views: PaneView[] = cell.views;
  // The session on screen is waiting on the user's answer (#1057). Being on screen already
  // clears its unread dot, but not this: only answering does. A studio pane shows its bound
  // session's mirror, so it counts too.
  const listCurrent = useSessionListIsCurrent();
  const shown = useLayoutStore((s) => shownSession(pane, sessions, s.layout));
  const shownMeta = listCurrent ? sessionByName.get(shown) : undefined;
  const needsYou = !!shownMeta && isWaiting(shownMeta);
  // Sessions with an unseen notification, for the tab dots below. One set for the whole
  // strip: the per-tab hook form would be a hook count that changes with the tab count.
  const unreadSessions = useUnreadSessions();
  // Never expose the runtime session slug in the tab strip: sessions have a
  // user-facing title, and unloaded metadata should read as a neutral state
  // until it arrives instead of briefly leaking an opaque identifier.
  // An image-studio tab is named after its studio and follows the session bound to it (state
  // icon, right-click menu). The tab strip never mounts the studio pane, so both come from the
  // window's studio cache and the session list: the studio's own `session`, else a session that
  // names the studio (its meta is written before the studio read catches up).
  const studioOf = (view: PaneView) =>
    view.content.kind === "imagegen" && view.content.studioId ? cachedStudioSummary(studioCache, view.content.studioId) : null;
  const studioSession = (view: PaneView): Session | null => {
    if (view.content.kind !== "imagegen" || !view.content.studioId) return null;
    const bound = studioOf(view)?.session;
    if (bound) return sessionByName.get(bound) ?? null;
    const id = view.content.studioId;
    return sessions.find((x) => x.studio === id) ?? null;
  };
  const tabLabel = (view: PaneView) => {
    const session = view.session ? sessionByName.get(view.session) ?? null : null;
    if (view.content.kind === "terminal" && view.session && !session) return tr("pane.no_session");
    const shared = view.content.kind === "sharedSession" ? sharedById.get(view.content.sharedSessionId) : undefined;
    const chatTitle =
      view.content.kind === "chat" && view.content.conversationId
        ? chatTitles.get(view.content.conversationId)
        : undefined;
    const gallerySession =
      view.content.kind === "gallery" && view.content.gallerySession
        ? sessionByName.get(view.content.gallerySession)
        : undefined;
    const studio = studioOf(view);
    const studioName = studio ? studioNameOf(studio, (stamp) => tr("imggen.studio_dated", { when: stamp })) : undefined;
    const projectId = view.content.kind === "project" ? view.content.projectId : "";
    const projectName = projects?.find((p) => p.id === projectId)?.name;
    return paneTitle(view, session, { shared, chatTitle, gallerySession, studioName, projectName });
  };
  const tabState = (view: PaneView) => {
    if (view.content.kind === "imagegen") {
      const bound = studioSession(view);
      return bound ? stateInfo(bound) : null;
    }
    if (view.content.kind !== "terminal" || !view.session) return null;
    const session = sessionByName.get(view.session);
    return session ? stateInfo(session) : null;
  };
  // Kind-colored badge for a shared-session tab — the same visual language as
  // the shared-sessions rail row (SharedProjectNode), so which agent it is
  // reads at a glance across several open shared tabs.
  const tabKindIcon = (view: PaneView) => {
    if (view.content.kind !== "sharedSession") return null;
    const shared = sharedById.get(view.content.sharedSessionId);
    if (!shared) return null;
    return { icon: kindIcon(shared.kind), cls: kindClass(shared.kind), label: kindLabel(shared.kind) };
  };
  // The selected session can be shown either as terminal or chat, so these cell
  // actions live in BOTH headers — they never disappear merely because the user
  // chose chat (チャット). Each header renders them LAST, i.e. flush right, where the
  // floating cluster sits in a non-tabbed pane (panes.css .tab-pane-actions).
  const tabHeaderActions = tabbed ? (
    <span className="tab-pane-actions">
      {showPopout && (
        <IconButton
          icon="link-external"
          label={tr("ui.popout_pane_hint")}
          onClick={() => openPanePopout(pane, "popout")}
        />
      )}
      {canWrap && (
        <IconButton
          icon="word-wrap"
          label={wrapOn ? tr("ui.unwrap_lines") : tr("ui.wrap_lines")}
          className={wrapOn ? "ui-btn--on" : ""}
          onClick={() => setPaneWrap(pane.id, !wrapOn)}
        />
      )}
      {canClose && (
        <IconButton
          icon="close"
          label={tr("ui.close_pane_hint")}
          className="pane-close"
          onMouseDown={(e) => e.button === 1 && e.preventDefault()}
          onAuxClick={(e) => {
            if (e.button === 1) { e.preventDefault(); onClose(cell.id, true); }
          }}
          onClick={(e) => onClose(cell.id, e.ctrlKey || e.metaKey)}
        />
      )}
    </span>
  ) : undefined;

  // Tab count scales with how long a cell has accumulated sessions, and this
  // recomputes a session lookup + state chip per tab — skip it on renders that
  // don't actually change the tabs or the session data behind them (an
  // unrelated ancestor re-render, e.g. the left-rail drawer toggling, was
  // otherwise redoing this on every tab for every unrelated repaint).
  const tabInfo = useMemo(
    () => views.map((view) => ({
      view, label: tabLabel(view), state: tabState(view), kic: tabKindIcon(view),
      // Never on the selected tab: it is on screen, so the acknowledgement is already on its
      // way (wireNotificationReadOnVisibleSessions) and the flag would otherwise linger for a
      // round-trip — or for as long as the Control Plane is unreachable.
      unread: !!view.session && view.id !== cell.selectedViewId && unreadSessions.has(view.session),
    })),
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [views, cell.selectedViewId, sessionByName, sharedById, chatTitles, tr, unreadSessions, studioCache, projects],
  );
  const onDragStart = (e: RDragEvent) => {
    e.dataTransfer.setData(DND, cell.id);
    e.dataTransfer.effectAllowed = "move";
  };
  // A wheel over a tab strip should browse tabs, not scroll the view behind it.
  // Keep the event untouched at either end so a user can still continue into the
  // page/terminal naturally once there are no more tabs in that direction.
  const onTabsWheel = (e: RWheelEvent<HTMLDivElement>) => {
    const strip = e.currentTarget;
    if (strip.scrollWidth <= strip.clientWidth) return;
    const delta = Math.abs(e.deltaX) > Math.abs(e.deltaY) ? e.deltaX : e.deltaY;
    if (!delta) return;
    const before = strip.scrollLeft;
    strip.scrollLeft += delta;
    if (strip.scrollLeft !== before) e.preventDefault();
  };
  // Outer 30% of the splittable edges is a split zone; the center swaps.
  const zoneFor = (e: RDragEvent): "center" | "down" | "right" => {
    const r = paneRef.current?.getBoundingClientRect() ?? e.currentTarget.getBoundingClientRect();
    const rd = canSplitRight ? (e.clientX - r.left) / r.width - 0.7 : -1;
    const dd = canSplitDown ? (e.clientY - r.top) / r.height - 0.7 : -1;
    if (rd < 0 && dd < 0) return "center";
    return dd > rd ? "down" : "right";
  };
  const onDragOver = (e: RDragEvent) => {
    const tabDrag = e.dataTransfer.types.includes(TAB_DND);
    // `canDrag` governs CELL dragging (the ordinal grip is absent for a lone
    // cell), not tab dragging. A tab in the only cell must still be tearable
    // into a right/down split.
    if (!acceptsPaneDrag(!!canDrag, e.dataTransfer.types.includes(DND), tabDrag)) return;
    e.preventDefault();
    e.dataTransfer.dropEffect = "move";
    const z = zoneFor(e);
    setZone((prev) => (prev === z ? prev : z));
  };
  const onDragLeave = (e: RDragEvent) => {
    if (e.currentTarget.contains(e.relatedTarget as Node)) return;
    setZone(null);
  };
  const onDrop = (e: RDragEvent) => {
    const tabDrag = e.dataTransfer.types.includes(TAB_DND);
    if (!e.dataTransfer.types.includes(DND) && !tabDrag) return;
    e.preventDefault();
    if (tabDrag) setTabDragShield(false);
    // Recompute at drop time. dragover state is visual feedback and may lag a
    // frame, especially when the pointer just crossed from a tab into an edge.
    const z = zoneFor(e);
    setZone(null);
    const src = e.dataTransfer.getData(tabDrag ? TAB_DND : DND);
    if (!src) return;
    if (tabDrag) {
      if (z === "right" || z === "down") dropSplitTab(src, cell.id, z);
      else moveTab(src, cell.id);
    } else if (z === "right" || z === "down") onDropSplit(src, cell.id, z);
    else onSwap(src, cell.id);
  };

  return (
    <div
      ref={paneRef}
      className={cx("pane", active && "pane--active", tabbed && "tabbed", zone && "droptarget", hovered && "pane-hover", needsYou && "pane-needs-you", ordCls)}
      style={{ ...style, "--pane-ctl-n": ctlCount } as CSSProperties}
      data-pane-id={pane.id}
      data-cell-id={cell.id}
      onMouseDownCapture={() => onActivate(cell.id)}
      onMouseEnter={() => setHover({ session: pane.session || null, paneId: cell.id })}
      onMouseLeave={() => setHover(null)}
      onDragOver={onDragOver}
      onDragLeave={onDragLeave}
      onDrop={onDrop}
    >
      {tabbed && (
        <div
          className="pane-tabs"
          data-no-swipe=""
          role="tablist"
          aria-label={tr("display.pane_layout_tabs")}
          onWheel={onTabsWheel}
          // Only once the tabs overflow and the strip actually becomes scrollable does a
          // middle-button press start Chrome's autoscroll; the following mouseup then cancels
          // it and no auxclick is delivered, i.e. "middle-click close works except when the
          // horizontal scrollbar is showing". Preventing the default restores the normal
          // auxclick. It sits on the strip rather than the tab because pressing on tab padding
          // or on the close (x) hits the same trap. Middle button only, so it does not affect
          // the left-button tab drag.
          onMouseDown={(e) => { if (e.button === 1) e.preventDefault(); }}
        >
          {tabInfo.map(({ view, label, state, kic, unread }) => {
            // Only session tabs and assistant chat tabs (a listed conversation) get a menu;
            // SCM/file tabs, drafts and a stopped workspace keep the browser default. Resolved once here so right-click and the menu key look at the
            // same decision.
            const tabSession = view.content.kind === "imagegen" ? studioSession(view)?.name : view.session;
            const menuSession = wsRunning && tabSession && sessionByName.has(tabSession) ? tabSession : null;
            const chatId = view.content.kind === "chat" ? view.content.conversationId : null;
            const menuConv = (wsRunning && chatId && convList?.find((c) => c.id === chatId)) || null;
            return (
              <div
                className={cx("pane-tab", view.id === cell.selectedViewId && "pane-tab--selected")}
                role="presentation"
                key={view.id}
                // Same shape as a left-rail row: open on the contextmenu event that follows,
                // because opening on mousedown would be closed at once by the outside-click
                // check. Same on the close (x).
                onContextMenu={(e) => {
                  if (menuSession) {
                    e.preventDefault();
                    setConvTabMenu((m) => (m ? { ...m, open: false } : m));
                    setTabMenu({ session: menuSession, x: e.clientX, y: e.clientY, open: true });
                  } else if (menuConv) {
                    e.preventDefault();
                    setTabMenu((m) => (m ? { ...m, open: false } : m));
                    setConvTabMenu({ c: menuConv, x: e.clientX, y: e.clientY, open: true });
                  }
                }}
              >
                <button
                  type="button"
                  role="tab"
                  aria-selected={view.id === cell.selectedViewId}
                  title={label}
                  draggable
                  onDragStart={(e) => {
                    e.dataTransfer.setData(TAB_DND, view.id);
                    e.dataTransfer.effectAllowed = "move";
                    setTabDragShield(true);
                  }}
                  onDragEnd={() => {
                    setTabDragShield(false);
                    // onDragEnd always fires on the source element once a drag ends,
                    // even when the tab's own onDrop stopped propagation before the
                    // Cell's onDrop could clear `zone` (leaving the droptarget/blue
                    // overlay stuck after a tab reorder).
                    setZone(null);
                  }}
                  onDragOver={(e) => {
                    if (!e.dataTransfer.types.includes(TAB_DND)) return;
                    // The tab owns center drops for reordering. Edge drops belong
                    // to the Cell, even when a wide tab visually covers the edge.
                    if (!tabOwnsDrop(zoneFor(e))) return;
                    e.preventDefault();
                    e.stopPropagation();
                  }}
                  onDrop={(e) => {
                    const source = e.dataTransfer.getData(TAB_DND);
                    if (!source || !tabOwnsDrop(zoneFor(e))) return;
                    e.preventDefault();
                    e.stopPropagation();
                    setTabDragShield(false);
                    moveTab(source, cell.id, view.id);
                  }}
                  onAuxClick={(e) => {
                    if (e.button === 1) { e.preventDefault(); closeTab(view.id); }
                  }}
                  // Menu key / Shift+F10 — a tab is a plain button, so Tab focuses it. As with
                  // the rail rows, synthesise a native contextmenu and let the onContextMenu
                  // above handle it, so there is only one way to open the menu. A tab without a
                  // menu does not prevent the default, leaving the browser's own menu intact.
                  onKeyDown={(e) => {
                    if (!(menuSession || menuConv) || !isContextMenuKey(e)) return;
                    e.preventDefault();
                    synthContextMenu(e.currentTarget);
                  }}
                  onClick={() => selectTab(view.id)}
                >
                  {/* Unread dot — a notification for this tab's session that nobody has
                      looked at. In the flow rather than pinned to an icon's corner the way
                      the rail row does it: a session tab showing the mirror has neither a
                      state chip nor a kind badge to hang it on, and a tab is a fixed-width
                      box, so the 12px it takes shortens only its own title. The selected
                      tab never shows one — being on screen is what clears the flag. */}
                  {unread && (
                    <span className="unread-dot" role="img"
                      aria-label={tr("noti.unread_session")} title={tr("noti.unread_session")} />
                  )}
                  {state && (
                    <span className={stateClass("pane-tab-state", state.cls)} title={state.text}>
                      <StateIcon state={state} seed={view.session ?? view.id} />
                    </span>
                  )}
                  {kic && (
                    <span className={cx("pane-tab-kic sess-kic", kindColorClasses(kic.cls, "sess-kic"))} title={kic.label}>
                      <Icon name={kic.icon} />
                    </span>
                  )}
                  <span className="pane-tab-title">{label}</span>
                </button>
                <button
                  type="button"
                  className="pane-tab-close"
                  // Different wording from the pane's close: Ctrl+click has no meaning on a
                  // tab's close. The shortcut shown alongside is the same pane.close = Alt+W.
                  aria-label={tr("ui.close_tab_hint")}
                  title={tr("ui.close_tab_hint") + hintSuffix("pane.close")}
                  // The close (x) is a sibling of the tab button, not a child, so events do not
                  // bubble to the tab's onAuxClick — without this, middle-click would do nothing
                  // when it lands on the x.
                  onAuxClick={(e) => { if (e.button === 1) { e.preventDefault(); closeTab(view.id); } }}
                  onClick={(e) => { e.stopPropagation(); closeTab(view.id); }}
                >
                  ×
                </button>
              </div>
            );
          })}
        </div>
      )}
      {tabMenuSession && (
        <SessionMenu
          s={tabMenuSession}
          actions={sessionActions}
          running={wsRunning}
          open={tabMenu?.open === true}
          // Anchored at the cursor; no bounds, since it is clamped to the viewport rather than
          // to the pane.
          place={(el) => tabMenu && placeFixed(el, tabMenu.x, tabMenu.y)}
          onClose={() => setTabMenu((m) => (m ? { ...m, open: false } : m))}
        />
      )}
      {convTabMenu && (
        <UntilLeft onLeft={() => setConvTabMenu(null)}>
          <ConversationMenu
            c={convList?.find((c) => c.id === convTabMenu.c.id) ?? convTabMenu.c}
            open={convTabMenu.open}
            place={(el) => placeFixed(el, convTabMenu.x, convTabMenu.y)}
            onClose={() => setConvTabMenu((m) => (m ? { ...m, open: false } : m))}
          />
        </UntilLeft>
      )}
      {canDrag && (
        // The drag grip doubles as the pane's ordinal chip: a colored number that
        // matches the rail and mini-map, still draggable to swap.
        <button
          type="button"
          className={cx("pane-grip", ordinal ? "pane-ord " + ordCls : "")}
          data-no-swipe=""
          title={ordinal ? tr("ui.pane_swap_hint", { ordinal }) : tr("ui.drag_to_swap")}
          draggable
          onDragStart={onDragStart}
        >
          {ordinal ?? <span className="codicon codicon-gripper" aria-hidden="true" />}
        </button>
      )}
      {!tabbed && <div className="pane-controls">
        {showPopout && (
          <IconButton
            icon="link-external"
            label={tr("ui.popout_pane_hint")}
            onClick={() => openPanePopout(pane, "popout")}
          />
        )}
        {canWrap && (
          <IconButton
            icon="word-wrap"
            label={wrapOn ? tr("ui.unwrap_lines") : tr("ui.wrap_lines")}
            className={wrapOn ? "ui-btn--on" : ""}
            onClick={() => setPaneWrap(pane.id, !wrapOn)}
          />
        )}
        {canClose && (
          <IconButton
            icon="close"
            label={tr("ui.close_pane_hint")}
            // The shortcut goes on title only; aria-label stays plain because it is spoken.
            title={tr("ui.close_pane_hint") + hintSuffix("pane.close")}
            className="pane-close"
            onMouseDown={(e) => e.button === 1 && e.preventDefault()}
            onAuxClick={(e) => {
              if (e.button === 1) {
                e.preventDefault();
                onClose(cell.id, true);
              }
            }}
            onClick={(e) => onClose(cell.id, e.ctrlKey || e.metaKey)}
          />
        )}
      </div>}

      {/* Drop hint while dragging a pane over this one. */}
      {zone && <div className={"drop-indicator zone-" + zone} />}

      {/* Browser find searches the whole page. Keep Ctrl-F scoped to the active
          read-oriented pane instead; raw terminals continue to receive Ctrl-F. */}
      <PaneFind rootRef={paneRef} active={!!(single || active)} enabled={pane.content.kind !== "browser" && (!isTerm || showMirror)} />

      {/* The terminal stays mounted for any terminal-kind pane; other kinds keep
          the pane's xterm warm in the service (not mounted) until their view
          port lands. */}
      {/* The terminal stays MOUNTED (hidden) while the mirror shows, so the PTY
          socket + scrollback survive the toggle. Managed sessions have no PTY at
          all — mounting the terminal would just open a dead WS, so skip it. While
          the meta is still loading we can't know the driver yet: a pane opened AS
          CHAT waits for the meta (a window in which, even today, the terminal is merely shown
          bare for an instant) instead of flashing a terminal that a managed session doesn't
          have. */}
      {isTerm && !managed && !(chat && !sessionMeta) && (
        <div className="view" hidden={showMirror}>
          <TerminalView
            paneId={pane.id}
            session={pane.session}
            sessionMeta={sessionMeta}
            active={(single || active) && isTerm && !showMirror}
            attached={attached}
            canMirror={canMirror}
            mirror={mirror}
            onToggleMirror={onToggleMirror}
            onResume={onResume}
            resuming={resuming}
            headerActions={tabHeaderActions}
          />
        </div>
      )}
      {showMirror && sessionMeta?.studio && (
        // ADR 0100 decision 10: a studio's session is driven from the studio pane. Two mirrors
        // on one session overwrite each other's composer draft, attachments and send echo.
        <StudioRedirect studioId={sessionMeta.studio} headerActions={tabHeaderActions} />
      )}
      {showMirror && !sessionMeta?.studio && (
        <MirrorView
          paneId={pane.id}
          session={pane.session!}
          sessionMeta={sessionMeta}
          active={single || active}
          mirror={mirror}
          onToggleMirror={onToggleMirror}
          readOnly={!attached}
          onResume={onResume}
          headerActions={tabHeaderActions}
        />
      )}
      {(pane.content.kind === "scm" ||
        pane.content.kind === "changes" ||
        pane.content.kind === "commit" ||
        pane.content.kind === "wtdiff") && <ScmPane content={pane.content} wrap={wrapOn} headerActions={tabHeaderActions} />}
      {pane.content.kind === "file" && (
        <FileView
          key={pane.content.filePath}
          paneId={pane.id}
          filePath={pane.content.filePath}
          targetLine={pane.content.targetLine}
          targetColumn={pane.content.targetColumn}
          openMode={pane.content.mode}
          wrap={pane.wrap}
          headerActions={tabHeaderActions}
        />
      )}
      {pane.content.kind === "read" && <ReaderView filePath={pane.content.filePath} headerActions={tabHeaderActions} />}
      {pane.content.kind === "doc" && (
        <DocView
          title={pane.content.docTitle}
          content={pane.content.docContent}
          url={pane.content.docUrl}
          session={pane.content.docSession}
          headerActions={tabHeaderActions}
        />
      )}
      {pane.content.kind === "diff" && (
        <DiffView
          title={pane.content.docTitle}
          tool={pane.content.diffTool}
          edits={pane.content.diffEdits as DiffEdit[]}
          wrap={wrapOn}
          headerActions={tabHeaderActions}
        />
      )}
      {pane.content.kind === "chat" && (
        <ChatView
          conversationId={pane.content.conversationId}
          draftAssistantId={pane.content.draftAssistantId}
          paneId={pane.id}
          active={single || active}
          headerActions={tabHeaderActions}
        />
      )}
      {pane.content.kind === "browser" && (browserUnavailable ? (
        <BrowserUnavailable
          runtime={browserUnavailable}
          target={{ port: pane.content.port, path: pane.content.path }}
          headerActions={tabHeaderActions}
        />
      ) : (
        <BrowserPane paneId={pane.id} port={pane.content.port} path={pane.content.path} headerActions={tabHeaderActions} />
      ))}
      {pane.content.kind === "browserAttach" && (browserUnavailable ? (
        <BrowserUnavailable runtime={browserUnavailable} headerActions={tabHeaderActions} />
      ) : (
        <BrowserAttachPane paneId={pane.id} attachmentId={pane.content.attachmentId} headerActions={tabHeaderActions} />
      ))}
      {pane.content.kind === "sharedSession" && (
        <SharedSessionView sharedSessionId={pane.content.sharedSessionId} headerActions={tabHeaderActions} />
      )}
      {pane.content.kind === "sessions" && (
        <SessionsOverview
          paneId={pane.id}
          showStopped={pane.content.showStopped}
          collapsed={pane.content.collapsed ?? EMPTY_COLLAPSED}
          byLane={pane.content.byLane}
          foldedLanes={pane.content.foldedLanes ?? EMPTY_COLLAPSED}
          allTodo={pane.content.allTodo}
          laneProject={pane.content.laneProject}
          headerActions={tabHeaderActions}
        />
      )}
      {pane.content.kind === "engineAdd" && (
        <EngineAddView
          engineKey={pane.content.engineKey}
          lora={pane.content.lora}
          initialView={pane.content.view}
          paneId={pane.id}
          headerActions={tabHeaderActions}
        />
      )}
      {pane.content.kind === "gallery" && (
        <GalleryView
          paneId={pane.id}
          path={pane.content.galleryPath}
          sort={pane.content.sort}
          tile={pane.content.tile}
          flat={pane.content.flat}
          focus={pane.content.galleryFocus}
          sessionName={pane.content.gallerySession}
          headerActions={tabHeaderActions}
        />
      )}
      {pane.content.kind === "imagegen" && (
        <ImagegenView
          key={pane.content.studioId ?? ""}
          paneId={pane.id}
          studioId={pane.content.studioId}
          active={single || active}
          headerActions={tabHeaderActions}
        />
      )}
      {pane.content.kind === "home" && <HomeView headerActions={tabHeaderActions} />}
      {pane.content.kind === "assistant" && <AssistantMain headerActions={tabHeaderActions} />}
      {pane.content.kind === "project" && (
        <ProjectView
          key={pane.content.projectId}
          paneId={pane.id}
          projectId={pane.content.projectId}
          showList={pane.content.showList}
          active={!!(single || active)}
          headerActions={tabHeaderActions}
        />
      )}
      {pane.content.kind === "memoryEntry" && <MemoryEntryView paneId={pane.id} content={pane.content} headerActions={tabHeaderActions} />}
      {pane.content.kind === "memory" && (
        <MemoryView paneId={pane.id} view={pane.content.memoryView} proposalId={pane.content.proposalId} headerActions={tabHeaderActions} />
      )}
      {pane.content.kind === "fleetgraph" && (
        <FleetGraphView
          paneId={pane.id}
          showArchived={pane.content.showArchived}
          collapsed={pane.content.collapsed ?? EMPTY_COLLAPSED}
          headerActions={tabHeaderActions}
        />
      )}
    </div>
  );
}
