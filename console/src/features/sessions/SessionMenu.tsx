// SessionMenu — the session context menu itself, lifted out of SessionRow so the
// SAME items appear wherever a session is shown: the left-pane row's ⋯ /
// right-click, and a right-click on that session's tab in the tabbed grid. The
// caller owns the open state and the placement (a row anchors under its ⋯
// button and clamps inside the rail; a tab opens at the cursor), because those
// are the only two things that actually differ.
//
// It stays mounted while closed on purpose: the handoff / share dialogs it owns
// outlive the menu, and unmounting on close would take them down with it.
import { createPortal } from "react-dom";
import { Fragment, useEffect, useLayoutEffect, useRef, useState } from "react";
import type { MouseEvent as RMouseEvent, ReactElement, ReactNode, RefObject } from "react";
import { Icon } from "../../ui/Icon.tsx";
import { useToast } from "../../ui/ToastProvider.tsx";
import { useDismiss } from "../../lib/useDismiss.ts";
import { useMenuRoving } from "../../lib/useMenuRoving.ts";
import { copyText } from "../../lib/clipboard.ts";
import { useShownSchedules } from "..//schedules/store.ts";
import { findRepoNode, isUnattendedOnlyFolder, sessionFolder, worktreeMatchesSession } from "../../lib/project.ts";
import { parseSearchQuery } from "../../lib/searchQuery.ts";
import { getSettings, useSettings } from "../../lib/settings.ts";
import { activeWorkingSet, autoAddToActiveWorkingSet, useActiveWorkingSet, repoInSet, workingSetList, toggleWorkingSetMember } from "../../lib/workingSetsStore.ts";
import { useReposStore } from "../repos/store.ts";
import { useArchiveStoppedTarget } from "../active/archiveStoppedStore.ts";
import { matchesWorktreePathAndId, runsInWorktree, sessionArchiveScope } from "../active/archiveStopped.ts";
import { projectRepoTrees, useProjectFilter } from "../project/filter.ts";
import { useT } from "../../lib/i18n/index.ts";
import { displayName, remainingShort, KEEP_AWAKE_HOURS } from "../../lib/sessionview.ts";
import { agentOf } from "../../agents/registry.ts";
import { useKindCatalogVersion } from "../../agents/kindCatalog.ts";
import { openSessionTerminal, openSessionChat, openSessionByName, openSessionOwnPane } from "./open.ts";
import { coordinatedProject } from "../projects/open.ts";
import { openGallery } from "../gallery/open.ts";
import { openRepoMenuInRail } from "../repos/reveal.ts";
import { openSessionFolder, sessionWorkDirRel } from "./openFolders.ts";
import { useIsMobile } from "../../lib/device.ts";
import { usePopoutMode } from "../../lib/popoutMode.ts";
import { useSessionUI } from "./ui.ts";
import { useSessionListIsCurrent, useSessionsStore } from "./store.ts";
import { useRefIndex } from "./useRefIndex.ts";
import { exportSessionMarkdown } from "./exportMarkdown.ts";
import { recreatableGroup } from "./ArchivedModal.tsx";
import type { SessionActions } from "./useSessionActions.tsx";
import type { Session } from "../../types/session.ts";
import { api, apiJSON, errDetail } from "../../core/api/client.ts";
import { hostColorBase } from "../../lib/termcolor.ts";
import { duplicateSsmHost } from "../terminals/ssmLabel.ts";
import { shellDuplicatePlace } from "../terminals/terminalPlace.ts";
import { spacesFor, spacesOwner, useSpacesStore } from "../spaces/store.ts";

interface SessionMenuProps {
  s: Session;
  actions: SessionActions;
  /** The workspace agent is reachable — resume/handoff/recreate need it. */
  running: boolean;
  open: boolean;
  /** Position the (position:fixed) menu element; runs on every render while open. */
  place: (el: HTMLElement) => void;
  /** Containers whose mousedown must NOT dismiss (e.g. the ⋯ toggle's wrapper). */
  keepOpenRefs?: Array<RefObject<HTMLElement | null>>;
  onClose: () => void;
}

interface ItemExtra {
  danger?: boolean;
  disabled?: boolean;
  title?: string;
}

interface MenuSection {
  id: string;
  /** Accessible name of the group; sections draw no visible heading of their own. */
  label: string;
  /** The items visible now. Falsy entries are dropped, and a section left empty draws nothing. */
  items: Array<ReactElement | false | null | undefined>;
}

export function SessionMenu({ s, actions, running, open, place, keepOpenRefs, onClose }: SessionMenuProps) {
  useKindCatalogVersion(); // the driver-switch item reads the catalog's driver facts
  const openRename = useSessionUI((u) => u.openRename);
  const openBranchRename = useSessionUI((u) => u.openBranchRename);
  const openSsmResume = useSessionUI((u) => u.openSsmResume);
  const openBudget = useSessionUI((u) => u.openBudget);
  const openMove = useSessionUI((u) => u.openMove);
  const openShare = useSessionUI((u) => u.openShare);
  const openMemberHandoff = useSessionUI((u) => u.openMemberHandoff);
  const openRecreateWorktree = useSessionUI((u) => u.openRecreateWorktree);
  const openDeleteCopy = useSessionUI((u) => u.openDeleteCopy);
  const openSsmLogin = useSessionUI((u) => u.openSsmLogin);
  const startSession = useSessionsStore((st) => st.start);
  const toast = useToast();
  const tr = useT();
  const menuElRef = useRef<HTMLDivElement>(null);
  useDismiss([menuElRef, ...(keepOpenRefs ?? [])], open, onClose);
  useMenuRoving(menuElRef, open);
  // The dropdown is position:fixed and re-placed every render — a row near the
  // rail's foot must not push its menu below the viewport (the old absolute
  // top:26px did), and the width the caller aligns against is only known once
  // the items are laid out.
  useLayoutEffect(() => {
    const el = menuElRef.current;
    if (!open || !el) return;
    place(el);
  });
  // useMenuRoving pulls focus into the menu on open, so closing it destroys the
  // focused element and focus falls to <body> — after a keyboard open (the menu key
  // then Esc, or activating an item) the user is left nowhere to arrow from. Hand focus
  // back to whatever opened the menu, but only when the menu really still had it: a
  // click that landed on some other control must keep the focus the user chose.
  //
  // A LAYOUT effect on purpose. useMenuRoving focuses the first item from a passive
  // effect, so a passive capture here would read the menu item as "the opener" —
  // layout effects run first, before anything has moved focus.
  useLayoutEffect(() => {
    if (!open) return;
    const opener = document.activeElement as HTMLElement | null;
    if (!opener || opener === document.body) return; // opened by mouse — nothing to give back
    return () => {
      const now = document.activeElement;
      // preventScroll: a close by scroll must not pull the rail back to the row.
      if ((!now || now === document.body) && opener.isConnected) opener.focus({ preventScroll: true });
    };
  }, [open]);
  // The session's immutable id (e.g. "sk7f3q9") — the thing shown as ID in the
  // row tooltip. The menu label shows the concrete value, not jargon ("slug").
  const copyId = () => {
    void copyText(s.name).then((ok) =>
      ok ? toast(tr("srow.id_copied", { name: s.name }), { kind: "success" }) : toast(tr("common.copy_failed")),
    );
  };

  // Generated images (ADR 0080 decision 8). The folder is named after the session's UUID,
  // so the file tree is no way in — this item is. Count and path both ride the session wire
  // and an older Agent sends neither, which is exactly when there is nothing to show: no
  // capability probe, no version compare, the item simply is not rendered.
  const generated =
    s.generatedImages && s.generatedImagesPath ? { n: s.generatedImages, path: s.generatedImagesPath } : null;
  const openGeneratedImages = (e: RMouseEvent) => {
    onClose();
    // The slug, not displayName(s): paneTitle takes the Session it resolves from this name
    // and titles the pane itself (Pane.tsx), and migrate.ts only keeps a stored value that
    // still looks like a session name — a title would be dropped on the next reload.
    openGallery(generated!.path, {
      session: s.name,
      newPane: e.ctrlKey || e.metaKey || e.button === 1,
    });
  };

  const dead = !s.alive && s.resumable === false; // dir gone → can't resume
  // A dead session whose folder was a worktree can have the folder put back at the same path,
  // after which the ordinary resume finds its conversation again (issue #1040). The Agent
  // decides the rest — the parent still being there, the path still free.
  const worktreeGone = dead && running && recreatableGroup(s.dir || "", [s]);
  // Working sets (docs/log/52): direct assignment is for repo-less sessions only —
  // a session living in a working copy inherits that repo's membership instead.
  const wsets = workingSetList(useSettings());
  const repos = useReposStore((st) => st.repos);
  const folder = sessionFolder(s);
  const copy = repos.find((r) => r.name === folder);
  // "Archive stopped sessions in this worktree…": the bulk dialog scoped to this session's linked
  // worktree. Offered only where the dialog itself lists the session (verified checkout, working
  // set) and a current list backs it; the dialog re-derives everything from the live stores.
  const allSessions = useSessionsStore((st) => st.sessions);
  const listCurrent = useSessionListIsCurrent();
  const wsetNow = useActiveWorkingSet();
  const openArchiveStopped = useArchiveStoppedTarget((u) => u.open);
  // Only an open menu computes it: rows mount a closed SessionMenu each, and the scan is per worktree.
  const archiveScope = open && running && listCurrent ? sessionArchiveScope(s, allSessions, repos, wsetNow) : null;
  const shownSchedules = useShownSchedules();
  const query = useProjectFilter((f) => open ? f.q : "");
  const refs = useRefIndex(!!query);
  // Legacy rows from the same second cannot establish lineage. They can still
  // open a plan for the current checkout if the member selects it by hand.
  const legacyCheckout = open && copy?.worktree === true && !copy.createdBy && !copy.createdByState &&
    Date.parse(copy.createdAt || "") === Date.parse(s.createdAt || "") && matchesWorktreePathAndId(s, copy);
  // Use the same filtered node as the working copy's own menu, including the
  // descendants and detached copies its deletion plan can reach.
  const deleteNode = open && running && listCurrent && !dead && copy?.worktree && (legacyCheckout || worktreeMatchesSession(copy, s)) &&
    ((s.workingCopyId && copy.workingCopyId) || (s.dir && copy.path)) && runsInWorktree(s, copy)
    ? findRepoNode(projectRepoTrees(repos, allSessions, {
        set: wsetNow, shown: shownSchedules, terms: parseSearchQuery(query), refs,
      }).roots, folder)
    : undefined;
  const repoLess = !folder || !copy;
  const wsetShown = repoLess && wsets.length > 0;
  // The Agent reads the transcript, so it has to be reachable; the session itself may be stopped.
  const exportShown = agentOf(s.kind).caps.transcript && running;
  // The repository menu is the row's own, opened where the row sits in the rail (#1557). No
  // rail to open it in: a pop-out has none, and on a phone the rail is a drawer only the App
  // shell can open.
  const popout = usePopoutMode() === "popout";
  const mobile = useIsMobile();
  // The folders themselves, in the Files tree: needs the same rail as the repository menu, and a
  // running Workspace to read them from. The work directory does not depend on a working copy.
  const showFolders = open && running && !popout && !mobile &&
    !isUnattendedOnlyFolder(allSessions, copy, repos, shownSchedules);
  const showRepoMenu = showFolders && !repoLess;
  const workDirRel = sessionWorkDirRel(s.name);
  const openFolder = (path: string, label: string) => {
    onClose();
    // The repos tree only lists the active working set's folders, so a working copy outside it
    // would be "revealed" into a row that is not there; the repository menu says the same.
    const wset = activeWorkingSet(getSettings());
    if (path.startsWith("repos/") && wset && copy && !repoInSet(wset, copy)) {
      toast(tr("srow.repo_menu_outside_wset", { name: folder! }), { kind: "error" });
      return;
    }
    void openSessionFolder(path).then((ok) => {
      if (!ok) toast(tr("srow.folder_gone", { path: label }), { kind: "error" });
    });
  };
  const openRepoMenu = () => {
    onClose();
    const name = folder!;
    void openRepoMenuInRail(name).then((ok) => {
      if (ok) return;
      // Say why when the working set is the reason; otherwise the rail search (or a copy
      // deleted meanwhile) kept the row out of the tree.
      const wset = activeWorkingSet(getSettings());
      const r = useReposStore.getState().repos.find((x) => x.name === name);
      toast(
        wset && r && !repoInSet(wset, r)
          ? tr("srow.repo_menu_outside_wset", { name })
          : tr("srow.repo_menu_hidden", { name }),
        { kind: "error" },
      );
    });
  };

  const item = (key: string, onClick: () => void, icon: ReactNode, label: ReactNode, extra: ItemExtra = {}) => (
    <button
      key={key}
      type="button"
      className={extra.danger ? "ui-menu-item danger" : "ui-menu-item"}
      disabled={extra.disabled}
      title={extra.title}
      onClick={onClick}
    >
      {icon} {label}
    </button>
  );
  const terminal = s.kind === "shell" || s.kind === "ssm";
  const owner = spacesOwner();
  const target = s.ssm?.target || "";
  const region = s.ssm?.region || "";
  const account = s.ssm?.accountId || "";
  const profile = s.ssm?.profile;
  const runAsDocument = s.ssm?.document;
  const [ssmHost, setSsmHost] = useState<{ id: string } | { failed: boolean }>();
  const duplicating = useRef(false);
  useEffect(() => {
    if (!open || !running || s.kind !== "ssm" || !target) return;
    let current = true;
    setSsmHost(undefined);
    Promise.all([api("api/ssm/hosts"), api("api/ssm/profiles")])
      .then(([hosts, profiles]) => {
        if (!current || owner !== spacesOwner()) return;
        const loaded = Array.isArray(hosts) && Array.isArray(profiles);
        const match = loaded && duplicateSsmHost({ target, region, accountId: account, profile, document: runAsDocument }, hosts, profiles);
        setSsmHost(match ? { id: match.id } : { failed: !loaded });
      })
      .catch(() => {
        if (current && owner === spacesOwner()) setSsmHost({ failed: true });
      });
    return () => {
      current = false;
      setSsmHost(undefined);
    };
  }, [open, running, s.kind, target, region, account, profile, runAsDocument, owner]);

  const host = ssmHost && "id" in ssmHost ? ssmHost.id : "";
  const duplicateDisabledReason = !running ? tr("terms.duplicate_workspace_stopped")
    : s.kind !== "ssm" || host ? undefined
    : !target ? tr("terms.duplicate_host_missing")
    : !ssmHost ? tr("terms.duplicate_host_loading")
    : "failed" in ssmHost && ssmHost.failed ? tr("terms.duplicate_host_failed")
    : tr("terms.duplicate_host_missing");

  const duplicate = async () => {
    if (duplicating.current || duplicateDisabledReason || owner !== spacesOwner()) return;
    duplicating.current = true;
    onClose();
    try {
      const shell = s.kind === "shell" ? shellDuplicatePlace(s, repos, spacesFor(useSpacesStore.getState(), owner)) : null;
      const body = shell ? {
        kind: "shell",
        dir: shell.dir,
        ...(shell.subdir && { subdir: shell.subdir }),
      } : {
        kind: "ssm",
        ssm_host_id: host,
        color: hostColorBase(getSettings().ssmHostColors?.[host], host),
      };
      let res = await apiJSON("api/sessions", "POST", body);
      if (owner !== spacesOwner()) return;
      // A rejected subdir is validated before the Agent starts anything. The CWD may have
      // disappeared between the pane update and Duplicate, so retry once at the place root.
      if (!res?.name && shell?.subdir && res?.error?.code === "bad_subdir") {
        res = await apiJSON("api/sessions", "POST", { kind: "shell", dir: shell.dir });
        if (owner !== spacesOwner()) return;
      }
      if (!res?.name) {
        toast(tr("start.create_failed", { msg: res?.error ? errDetail(res.error) : tr("err.network") }));
        return;
      }
      if (shell?.place.kind !== "repo") autoAddToActiveWorkingSet("sessions", res.name);
      void useSessionsStore.getState().refresh();
      if (shell) openSessionTerminal(res.name);
      else openSsmLogin(res.name, owner);
    } catch {
      if (owner === spacesOwner()) toast(tr("start.create_failed", { msg: tr("err.network") }));
    } finally {
      duplicating.current = false;
    }
  };

  // A moving or moved source refuses every start (ADR 0115 decision 11.2): its way back is the
  // move dialog's "resume here anyway", never the ordinary resume.
  const moveClosed = !!(s.moving || s.movedTo);
  const resumable = !s.alive && !dead && running && !moveClosed;
  const caps = agentOf(s.kind).caps;
  const moveShown = caps.transcript && !dead && running;

  // The menu is a list of sections, each a list of the items visible right now; the rules between
  // sections are drawn from that list below, never placed by hand, so a section with nothing to
  // show cannot leave a doubled or dangling rule. The order is fixed (issue #2189): it is the same
  // on every surface that mounts this component.
  const sections: MenuSection[] = [
    {
      id: "run",
      label: tr("srow.section_run"),
      items: [
        // Resume — kinds with no in-chat resume. SSM resumes through the login modal (SSO
        // handshake before attach).
        resumable &&
          !caps.chat &&
          item("resume", () => {
            onClose();
            if (s.kind === "ssm") openSsmResume(s.name, false);
            else openSessionTerminal(s.name);
          }, <Icon name="play" />, tr("srow.resume")),
        // Chat-capable kinds (claude/codex/opencode) have no in-menu resume today — opening the
        // row shows the mirror read-only, and its own "resume and continue" button is the only
        // resume path. This mirrors that same POST /start then opens the chat pane directly.
        resumable &&
          caps.chat &&
          item("resume-chat", () => {
            onClose();
            void startSession(s.name).then(() => openSessionChat(s.name));
          }, <Icon name="play" />, tr("srow.resume")),
        resumable &&
          s.kind === "ssm" &&
          item("relogin", () => {
            onClose();
            openSsmResume(s.name, true);
          }, <Icon name="key" />, tr("srow.relogin_resume")),
        terminal && item("duplicate", () => void duplicate(), <Icon name="copy" />, tr("terms.duplicate"), {
          disabled: !!duplicateDisabledReason,
          title: duplicateDisabledReason,
        }),
        s.alive &&
          item("stop", () => {
            onClose();
            void actions.halt(s.name, displayName(s));
          }, <Icon name="debug-stop" />, tr("srow.stop")),
        // terminalDriver === false (lcpp, ADR 0093 decision 2): no Terminal (CLI) route exists to
        // switch to, ever — never offer the toggle (the server would 400 it anyway).
        !dead &&
          running &&
          agentOf(s.kind).managedDriver &&
          agentOf(s.kind).terminalDriver !== false &&
          item("driver", () => {
            onClose();
            void actions.switchDriver(s);
          }, <Icon name={s.driver === "managed" ? "terminal" : "server-process"} />,
          s.driver === "managed" ? tr("sess.switch_to_tui") : tr("sess.switch_to_managed")),
        !!s.remoteUrl &&
          item("remote", () => {
            onClose();
            window.open(s.remoteUrl, "_blank", "noopener");
          }, <Icon name="link-external" />, tr("srow.open_remote")),
      ],
    },
    {
      id: "view",
      label: tr("srow.section_view"),
      items: [
        // A click on a coordinator opens its project's pane; this is the way to its own.
        !!coordinatedProject(s.name) &&
          item("open-session", () => {
            onClose();
            openSessionOwnPane(s.name);
          }, <Icon name="comment-discussion" />, tr("srow.open_as_session")),
        generated && (
          <button
            key="generated"
            type="button"
            className="ui-menu-item"
            onMouseDown={(e) => e.button === 1 && e.preventDefault()}
            onAuxClick={(e) => e.button === 1 && openGeneratedImages(e)}
            onClick={openGeneratedImages}
          >
            <Icon name="file-media" /> {tr("srow.generated_images", { n: generated.n })}
          </button>
        ),
        showRepoMenu && item("repo-menu", openRepoMenu, <Icon name="repo" />, tr("srow.repo_menu", { name: folder! })),
        showFolders && !repoLess &&
          item("open-workcopy", () => openFolder("repos/" + folder!, "~/repos/" + folder!), <Icon name="folder-opened" />, tr("srow.open_workcopy")),
        showFolders && !!workDirRel &&
          item("open-workdir", () => openFolder(workDirRel, "~/" + workDirRel), <Icon name="folder-opened" />, tr("srow.open_workdir")),
        item("copy-id", () => {
          onClose();
          copyId();
        }, <Icon name="copy" />, tr("srow.copy_id", { name: s.name })),
        item("rename", () => {
          onClose();
          openRename(s);
        }, <Icon name="edit" />, tr("srow.rename")),
        // Worktree sessions only: rename the worktree's branch (deferred naming); AI suggestion
        // uses THIS session.
        !!s.worktree &&
          item("rename-branch", () => {
            onClose();
            openBranchRename(s);
          }, <Icon name="repo-forked" />, tr("srow.rename_branch")),
      ],
    },
    {
      id: "keep",
      label: tr("srow.section_keep"),
      items: [
        // Move to another agent (ADR 0115). The same dialog finishes or cancels a pending move
        // and takes a moved source back.
        moveShown &&
          !!s.movedTo &&
          item("move-open-target", () => {
            onClose();
            openSessionByName(s.movedTo!);
          }, <Icon name="arrow-right" />, tr("srow.move_open_target")),
        moveShown &&
          item("move", () => {
            onClose();
            openMove(s);
          }, <Icon name="arrow-swap" />, tr(s.movedTo ? "srow.move_reopen" : s.moving ? "srow.move_pending" : "srow.move")),
        // Handoff to a member (ADR 0057): the same offer the proposal card's "Hand off to a member"
        // opens, minus the proposal. The CP refuses it while the owner's Workspace is stopped and
        // reads the working copy's state from the Agent, so the gate is the one above: a transcript
        // kind, a session whose folder still exists, a reachable Agent. Who it can go to (and
        // "not shared yet") is the modal's to say.
        caps.transcript &&
          !dead &&
          running &&
          item("handoff-member", () => {
            onClose();
            openMemberHandoff(s.name, displayName(s));
          }, <Icon name="broadcast" />, tr("srow.handoff_member")),
        // Session sharing: share the conversation with another user in the same tenant.
        // shell/SSM have no transcript, so they are out of scope (docs/log/59).
        caps.transcript &&
          item("share", () => {
            onClose();
            openShare(s.name);
          }, <Icon name="broadcast" />, tr("srow.share")),
        // The three export variants stay captioned rows: a few choices do not earn a submenu, which
        // would add a click and a second roving level to a menu that is one flat list.
        exportShown && <div key="export-caption" className="ui-menu-caption">{tr("srow.export_caption")}</div>,
        ...(exportShown
          ? (["none", "names", "full"] as const).map((tools) =>
              item(`export-${tools}`, () => {
                onClose();
                void exportSessionMarkdown(s.name, tools, toast);
              }, <Icon name="download" />, tr(`srow.export_${tools}` as const)),
            )
          : []),
      ],
    },
    {
      // Working sets (docs/log/52): membership toggles — repo-less rows only.
      id: "wsets",
      label: tr("wset.menu_caption"),
      items: wsetShown
        ? [
            <div key="wset-caption" className="ui-menu-caption">{tr("wset.menu_caption")}</div>,
            ...wsets.map((w) =>
              item(`wset-${w.id}`, () => {
                onClose();
                toggleWorkingSetMember(w.id, "sessions", s.name);
              }, <Icon name="check" className={w.sessions.includes(s.name) ? "wset-check" : "wset-check wset-check--off"} />, w.name),
            ),
          ]
        : [],
    },
    {
      id: "behaviour",
      label: tr("srow.section_behaviour"),
      items: [
        // Deletion lock (docs/log/45): pin or unpin this row against deletion. The protection
        // itself lives in the Agent (403); this only toggles it and suppresses the affordance.
        item("lock", () => {
          onClose();
          void actions.setLocked(s, !s.locked);
        }, <Icon name={s.locked ? "unlock" : "lock"} />, s.locked ? tr("srow.unlock") : tr("srow.lock")),
        // Keep-awake pin (docs/log/75): protects this session and the Workspace from the idle
        // auto-stop for a bounded time. For shell / ssm, af cannot tell whether a job is running
        // — an abandoned less and a running build look the same by foreground command name, and
        // ssm always shows aws — so this is a declaration by the user instead of a guess.
        item(
          "keep-awake",
          () => {
            onClose();
            void actions.setKeepAwake(s, remainingShort(s.keepAwakeUntil) ? 0 : KEEP_AWAKE_HOURS);
          },
          <Icon name="watch" />,
          remainingShort(s.keepAwakeUntil)
            ? tr("srow.keep_awake_off")
            : tr("srow.keep_awake_on", { hours: KEEP_AWAKE_HOURS }),
          { title: tr("srow.keep_awake_hint") },
        ),
        // Stop-after-turn arm (docs/log/85), the pin's mirror image: fold this session away once
        // the turn it is running ends. Live rows only — a stopped session has no turn to end, and
        // every fold consumes the arm anyway. The same arm is set from inside the conversation by
        // the af_stop_after_turn MCP tool, so this item doubles as the way to take back a stop the
        // session armed on the user's word.
        s.alive &&
          item(
            "stop-after-turn",
            () => {
              onClose();
              void actions.setStopAfterTurn(s, !s.stopAfterTurnAt);
            },
            <Icon name="debug-stop" />,
            s.stopAfterTurnAt ? tr("srow.stop_after_turn_off") : tr("srow.stop_after_turn_on"),
            { title: tr("srow.stop_after_turn_hint") },
          ),
        // Spend budget (#1054): only kinds with a transcript can be priced. On a session the
        // budget stopped, the same item is the "raise and resume" action.
        running &&
          caps.transcript &&
          item("budget", () => {
            onClose();
            openBudget(s);
          }, <Icon name="pulse" />, s.spendCapHitAt && !s.alive ? tr("srow.budget_raise_resume") : tr("srow.budget")),
      ],
    },
    {
      id: "cleanup",
      label: tr("srow.section_cleanup"),
      items: [
        caps.ephemeral
          ? item(
              "delete",
              () => {
                onClose();
                void actions.deleteSession(s);
              },
              <Icon name="trash" />,
              tr("common.delete_do"),
              { danger: true, disabled: s.locked, title: s.locked ? tr("srow.locked_hint") : undefined },
            )
          : item("archive", () => {
              onClose();
              void actions.archive(s);
            }, <Icon name="archive" />, tr("srow.archive")),
        worktreeGone &&
          item(
            "recreate-worktree",
            () => {
              onClose();
              openRecreateWorktree(s.dir || "");
            },
            <Icon name="repo" />,
            tr("srow.recreate_worktree"),
            { title: tr("arch.recreate_title") },
          ),
        archiveScope &&
          item("archive-worktree", () => {
            onClose();
            openArchiveStopped(archiveScope);
          }, <Icon name="archive" />, tr("srow.archive_worktree")),
        !dead &&
          item("recreate", () => {
            onClose();
            void actions.recreate(s.name, displayName(s));
          }, <Icon name="refresh" />, tr("srow.recreate")),
        deleteNode &&
          item("delete-copy", () => {
            if (deleteNode.repo.locked || owner !== spacesOwner()) return;
            onClose();
            openDeleteCopy(deleteNode, legacyCheckout);
          }, <Icon name="trash" />, tr("repo.delete_wc"), {
            danger: true,
            disabled: deleteNode.repo.locked,
            title: deleteNode.repo.locked ? tr("repo.locked_hint") : undefined,
          }),
      ],
    },
  ];
  const visible = sections
    .map((sec) => ({ ...sec, items: sec.items.filter((x): x is ReactElement => !!x) }))
    .filter((sec) => sec.items.length > 0);

  // The dialogs the items open are SessionModals', not this menu's: see useSessionUI.
  return open
    ? createPortal(
        <div className="ui-menu sess-menu" ref={menuElRef} onMouseDown={(e) => e.stopPropagation()}>
          {visible.map((sec, i) => (
            <Fragment key={sec.id}>
              {i > 0 && <div className="ui-menu-sep" aria-hidden="true" />}
              <div role="group" aria-label={sec.label} data-menu-section={sec.id}>
                {sec.items}
              </div>
            </Fragment>
          ))}
        </div>,
        document.body,
      )
    : null;
}
