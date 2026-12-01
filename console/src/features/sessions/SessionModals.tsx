// SessionModals — a single app-level host for every session dialog, so the modals
// don't belong to any one rail section (rows live in many containers now: the
// project tree's nodes and the orphan catch-all). Driven by the useSessionUI
// store (per-row rename / branch-rename / SSM resume / archive browser). Session
// CREATION lives in the start hub (repos/StartHost) since Ph3 retired the
// NewSessionModal.
import { useSessionsStore } from "./store.ts";
import { useSessionUI } from "./ui.ts";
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

export function SessionModals() {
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

  return (
    <>
      {/* The bulk-archive dialog (#5354): opened from the Active heading menu and from a session's menu,
          which also appears in a pop-out, so it lives with the other app-level session dialogs. */}
      <ArchiveStoppedHost />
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
