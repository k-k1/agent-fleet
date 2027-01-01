// SessionModals — a single app-level host for every session dialog, so the modals
// don't belong to any one rail section (rows live in many containers now: the
// project tree's nodes and the orphan catch-all). Driven by the useSessionUI
// store (per-row rename / branch-rename / SSM resume / archive browser). Session
// CREATION lives in the start hub (repos/StartHost) since Ph3 retired the
// NewSessionModal.
import { useEffect } from "react";
import { useSessionsStore } from "./store.ts";
import { MENU_DIALOGS, useSessionUI, type Owned } from "./ui.ts";
import { useReposStore } from "../repos/store.ts";
import { useFilesStore } from "../files/store.ts";
import { displayName } from "../../lib/sessionview.ts";
import { openSessionTerminal } from "./open.ts";
import { ArchivedModal } from "./ArchivedModal.tsx";
import { CleanupModal } from "./CleanupModal.tsx";
import { ReclaimModal } from "./ReclaimModal.tsx";
import { SsmLoginModal } from "./SsmLoginModal.tsx";
import { SessionTitleModal } from "./SessionTitleModal.tsx";
import { BranchRenameModal } from "./BranchRenameModal.tsx";
import { SpendBudgetModal } from "./SpendBudgetModal.tsx";
import { MoveSessionModal } from "./MoveSessionModal.tsx";
import { ArchiveStoppedHost } from "../active/ArchiveStoppedDialog.tsx";
import { ArchiveFinishedHost } from "../schedules/ArchiveFinishedDialog.tsx";
import { RecreateWorktreeModal } from "./RecreateWorktreeModal.tsx";
import { DeleteCopyModal } from "../repos/DeleteCopyModal.tsx";
import { ShareCreateModal } from "../sharing/ShareCreateModal.tsx";
import { HandoffOfferModal } from "../sharing/HandoffOfferModal.tsx";
import { spacesOwner } from "../spaces/store.ts";
import { useTenantStore } from "../../core/store/tenant.ts";
import { useT } from "../../lib/i18n/index.ts";
import { useToast } from "../../ui/ToastProvider.tsx";

export function SessionModals() {
  const tr = useT();
  const toast = useToast();
  const refreshSessions = useSessionsStore((s) => s.refresh);
  const rename = useSessionUI((s) => s.rename);
  const branchRename = useSessionUI((s) => s.branchRename);
  const ssmResume = useSessionUI((s) => s.ssmResume);
  const archivedOpen = useSessionUI((s) => s.archivedOpen);
  const archivedDir = useSessionUI((s) => s.archivedDir);
  const archivedSession = useSessionUI((s) => s.archivedSession);
  const cleanupOpen = useSessionUI((s) => s.cleanupOpen);
  const reclaimOpen = useSessionUI((s) => s.reclaimOpen);
  const budget = useSessionUI((s) => s.budget);
  const move = useSessionUI((s) => s.move);
  const moveFromLimit = useSessionUI((s) => s.moveFromLimit);
  const close = useSessionUI((s) => s.close);
  const dismiss = useSessionUI((s) => s.dismiss);
  // The menu's dialogs act on a session of the workspace they were opened in: another tenant or
  // member has no such session, so they are not drawn there and go when the owner changes. The
  // subscription is what re-renders this host on that change.
  const identity = useTenantStore((s) => s.tenant + "\n" + s.identityRev);
  const owner = spacesOwner();
  const here = <T,>(d: Owned<T> | null): Owned<T> | null => (d && d.owner === owner ? d : null);
  const shareAny = useSessionUI((s) => s.share);
  const handoffAny = useSessionUI((s) => s.memberHandoff);
  const recreateAny = useSessionUI((s) => s.recreateWorktree);
  const deleteCopyAny = useSessionUI((s) => s.deleteCopy);
  const loginAny = useSessionUI((s) => s.ssmLogin);
  const share = here(shareAny);
  const memberHandoff = here(handoffAny);
  const recreateWorktree = here(recreateAny);
  const deleteCopy = here(deleteCopyAny);
  const ssmLogin = here(loginAny);
  useEffect(() => {
    const ui = useSessionUI.getState();
    for (const which of MENU_DIALOGS) if (ui[which] && ui[which].owner !== owner) dismiss(which);
  }, [identity, owner, dismiss, shareAny, handoffAny, recreateAny, deleteCopyAny, loginAny]);

  return (
    <>
      {/* The bulk-archive dialog (#5354): opened from the Active heading menu and from a session's menu,
          which also appears in a pop-out, so it lives with the other app-level session dialogs. */}
      <ArchiveStoppedHost />
      <ArchiveFinishedHost />
      {budget && <SpendBudgetModal s={budget} onClose={close} />}
      {move && <MoveSessionModal key={move.name} session={move} fromLimit={moveFromLimit} onClose={close} />}
      {ssmResume && (
        <SsmLoginModal
          name={ssmResume.name}
          start
          force={ssmResume.force}
          onReady={(n) => {
            close();
            openSessionTerminal(n);
            void refreshSessions();
            setTimeout(() => void refreshSessions(), 1200);
          }}
          onCancel={() => {
            close();
            void refreshSessions();
          }}
        />
      )}
      {ssmLogin && (
        // Keyed like the dialogs below: another session's login must not start from this one's
        // device code or error.
        <SsmLoginModal
          key={ssmLogin.name}
          name={ssmLogin.name}
          onReady={(name) => {
            dismiss("ssmLogin");
            void refreshSessions();
            openSessionTerminal(name);
          }}
          onCancel={() => {
            dismiss("ssmLogin");
            void refreshSessions();
          }}
        />
      )}
      {memberHandoff && (
        <HandoffOfferModal
          key={memberHandoff.name}
          session={memberHandoff.name}
          initialTitle={memberHandoff.title}
          initialPrompt=""
          onClose={() => dismiss("memberHandoff")}
        />
      )}
      {recreateWorktree && (
        // The session is still on the active list, so there is nothing to restore: the modal
        // closes once the folder exists, and the next list refresh makes the row resumable.
        <RecreateWorktreeModal
          key={recreateWorktree.dir}
          dir={recreateWorktree.dir}
          sessions={[]}
          onClose={() => dismiss("recreateWorktree")}
          onChanged={() => void refreshSessions()}
        />
      )}
      {deleteCopy && (
        <DeleteCopyModal
          key={`${deleteCopy.node.repo.name}:${deleteCopy.requireSelection}`}
          node={deleteCopy.node}
          requireSelection={deleteCopy.requireSelection}
          onClose={() => dismiss("deleteCopy")}
          onDeleted={(count) => toast(tr("rp.del.done", { count }), { kind: "success" })}
        />
      )}
      {share && <ShareCreateModal key={share.name} initialTarget={`session:${share.name}`} onClose={() => dismiss("share")} />}
      {archivedOpen && (
        <ArchivedModal
          dir={archivedDir}
          session={archivedSession}
          onClose={close}
          onRestored={() => {
            void refreshSessions();
            // Recreating a worktree adds a working copy, not just sessions.
            void useReposStore.getState().refresh();
          }}
        />
      )}
      {reclaimOpen && (
        // Removes worktree output and tool caches only, but a worktree's working copy changes
        // shape under the repo tree and the file tree, so refresh what CleanupModal refreshes.
        <ReclaimModal
          onClose={close}
          onChanged={() => {
            void useReposStore.getState().refresh();
            useFilesStore.getState().bump();
          }}
        />
      )}
      {cleanupOpen && (
        // Cleanup mutates working copies (delete_worktree), branches, and sessions on
        // disk, so — like clone — re-pull all three left-pane stores, not just sessions.
        // Otherwise the repo tree stays stale until the 60s poll and the file tree (which
        // has no poll) stays stale until a manual refresh.
        <CleanupModal
          onClose={close}
          onChanged={() => {
            void refreshSessions();
            void useReposStore.getState().refresh();
            useFilesStore.getState().bump();
          }}
        />
      )}
      {rename && (
        // Prefill with the name as displayed (manual title, or the derived label /
        // repo@time for auto-named sessions) so editing starts from the current title
        // instead of an empty field. Clearing it still reverts to auto naming.
        <SessionTitleModal
          name={rename.name}
          kind={rename.kind}
          title={displayName(rename)}
          onClose={close}
          onSaved={() => void refreshSessions()}
        />
      )}
      {branchRename && (
        // Keyed by the session, so switching sessions starts afresh: no chips, proposal or pending
        // answer of the previous one carries over.
        <BranchRenameModal
          key={branchRename.name}
          name={branchRename.name}
          branch={branchRename.branch || ""}
          repo={branchRename.repo || ""}
          onClose={close}
          onSaved={() => void refreshSessions()}
        />
      )}
    </>
  );
}
