import { useEffect, useSyncExternalStore, useState } from "react";
import { Modal } from "../../ui/Modal.tsx";
import {
  cancelDirtyGuardRequest,
  currentDirtyGuardRequest,
  discardDirtyGuardRequest,
  hasDirtyEditors,
  saveDirtyGuardRequest,
  subscribeDirtyRegistry,
} from "./dirtyRegistry.ts";
import { useT, type MsgKey } from "../../lib/i18n/index.ts";

const REASON: Record<string, MsgKey> = {
  layout: "editor.guard.layout",
  history: "editor.guard.history",
  tenant: "editor.guard.tenant",
  popout: "editor.guard.popout",
  reload: "editor.guard.reload",
  logout: "editor.guard.logout",
  version_update: "editor.guard.version_update",
  workspace_lifecycle: "editor.guard.workspace_lifecycle",
};

export function DirtyGuardHost() {
  const tr = useT();
  const current = useSyncExternalStore(
    subscribeDirtyRegistry,
    currentDirtyGuardRequest,
    () => null,
  );
  const [saving, setSaving] = useState(false);
  const [failed, setFailed] = useState<"save" | "discard" | null>(null);

  useEffect(() => {
    const onBeforeUnload = (event: BeforeUnloadEvent) => {
      if (!hasDirtyEditors()) return;
      event.preventDefault();
      event.returnValue = "";
    };
    window.addEventListener("beforeunload", onBeforeUnload);
    return () => window.removeEventListener("beforeunload", onBeforeUnload);
  }, []);

  useEffect(() => {
    if (!current) return;
    // This dialog deliberately has no useBackClose history sentinel: consuming
    // such a sentinel after a layout decision would emit popstate and restore
    // the just-discarded file layout. Back instead cancels the pending decision;
    // layout history's own listener restores the current entry. Cancelling is
    // safe even while a save/discard is processing: the request's AbortSignal
    // stops a pending discard before it cleans the buffer.
    const onPop = () => cancelDirtyGuardRequest(current.id);
    window.addEventListener("popstate", onPop);
    return () => window.removeEventListener("popstate", onPop);
  }, [current]);

  useEffect(() => {
    setSaving(false);
    setFailed(null);
  }, [current?.id]);

  if (!current) return null;
  // A save/discard can stall on the network for its full I/O timeout; cancel
  // and close stay enabled the whole time as the abort-propagating escape
  // hatch. Only the save/discard buttons lock against double submission.
  const settle = (what: "save" | "discard") => (ok: boolean) => {
    if (ok || currentDirtyGuardRequest()?.id !== current.id) return;
    setSaving(false);
    setFailed(what);
  };
  // A buffer that is another user's says so when it was to be saved: retrying, which the general line
  // suggests, cannot help it.
  const refusals = failed === "save" ? current.entries.filter((entry) => entry.isDirty()).map((entry) => entry.refusal?.()) : [];
  const why = new Set(refusals.map((text) => text || tr("editor.guard.save_failed")));
  if (failed && why.size === 0) why.add(tr("editor.guard.save_failed"));
  return (
    <Modal
      title={tr("editor.guard.title")}
      onClose={() => cancelDirtyGuardRequest(current.id)}
      backClose={false}
      className="dirty-guard-modal"
    >
      <div className="ui-modal-body">
        <p>{tr(REASON[current.reason] || REASON.layout)}</p>
        <ul>
          {current.entries.map((entry) => <li key={entry.key ?? entry.paneId}>{entry.label}</li>)}
        </ul>
        {[...why].map((text) => <p role="alert" key={text}>{text}</p>)}
      </div>
      {/* ui-modal-foot carries the padding, the divider and the right alignment.
          ui-modal-actions exists in no stylesheet, so this footer rendered unstyled. */}
      <footer className="ui-modal-foot">
        <button
          type="button"
          className="primary"
          disabled={saving}
          autoFocus
          onClick={() => {
            setSaving(true);
            setFailed(null);
            void saveDirtyGuardRequest(current.id).then(settle("save"));
          }}
        >
          {tr("editor.guard.save")}
        </button>
        <button
          type="button"
          disabled={saving}
          onClick={() => {
            setSaving(true);
            setFailed(null);
            void discardDirtyGuardRequest(current.id).then(settle("discard"));
          }}
        >
          {tr("editor.guard.discard")}
        </button>
        <button type="button" onClick={() => cancelDirtyGuardRequest(current.id)}>
          {tr("editor.cancel")}
        </button>
      </footer>
    </Modal>
  );
}
