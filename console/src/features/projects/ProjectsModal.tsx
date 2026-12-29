// ProjectsModal — the member's projects (ADR 0158): the list, and the form that makes or edits one.
//
// Nothing opens it yet. A project does nothing until a session can be started from it, so the
// entry comes with the launch (#7059).
import { useCallback, useEffect, useRef, useState } from "react";
import { Modal } from "../../ui/Modal.tsx";
import { Button, IconButton } from "../../ui/Button.tsx";
import { useConfirm } from "../../ui/ConfirmProvider.tsx";
import { useToast } from "../../ui/ToastProvider.tsx";
import { useT } from "../../lib/i18n/index.ts";
import { errText, getTenant, getUser } from "../../core/api/client.ts";
import { useReposStore } from "../repos/store.ts";
import { useMySharesStore } from "../sharing/store.ts";
import { ProjectForm } from "./ProjectForm.tsx";
import { sharedFolders } from "./shared.ts";
import { deleteProject, listProjects } from "./api.ts";
import type { Project } from "./api.ts";
import "./projects.css";

/** The workspace the dialog talks to: a project of one must not be written into another. */
const workspace = () => getTenant() + "\n" + getUser();

export function ProjectsModal({ onClose }: { onClose: () => void }) {
  const tr = useT();
  const toast = useToast();
  const askConfirm = useConfirm();
  const [projects, setProjects] = useState<Project[] | null>(null);
  const [loadErr, setLoadErr] = useState("");
  const [editing, setEditing] = useState<Project | "new" | null>(null);
  const [busy, setBusy] = useState(false);
  const repos = useReposStore((s) => s.repos);
  const shares = useMySharesStore((s) => s.shares);
  const shared = sharedFolders(repos, shares);
  const owner = useRef(workspace());
  const live = useRef(true);

  const load = useCallback(async () => {
    const res = await listProjects().catch(() => ({ error: { message: tr("pjx.load_failed") } }));
    if (!live.current) return;
    if (res.error) {
      setLoadErr(errText(res.error));
      return;
    }
    setLoadErr("");
    setProjects(res.projects);
  }, [tr]);

  useEffect(() => {
    live.current = true;
    void load();
    // The warnings below are only as good as these two lists.
    void useReposStore.getState().refresh();
    void useMySharesStore.getState().refresh();
    return () => {
      live.current = false;
    };
  }, [load]);

  /** True when the workspace on screen is no longer the one this dialog was opened in. */
  const moved = () => {
    if (workspace() === owner.current) return false;
    onClose();
    return true;
  };

  const remove = async (p: Project) => {
    if (busy) return;
    const ok = await askConfirm({
      title: tr("pjx.delete_title", { name: p.name }),
      body: tr("pjx.delete_body"),
      confirmLabel: tr("common.delete"),
      danger: true,
    });
    if (!ok || !live.current || moved()) return;
    setBusy(true);
    const res = await deleteProject(p).catch(() => ({ error: { message: tr("pjx.unknown_result") } }));
    if (!live.current) return;
    setBusy(false);
    if (res.error) toast(errText(res.error), { kind: "error" });
    await load();
  };

  if (editing) {
    return (
      <ProjectForm
        project={editing === "new" ? null : editing}
        repos={repos}
        shared={shared}
        moved={moved}
        onDone={() => {
          setEditing(null);
          void load();
        }}
      />
    );
  }

  return (
    <Modal title={tr("pjx.title")} onClose={onClose} lockClose={busy} className="pjx-modal">
      <div className="ui-modal-body">
        <p className="ui-field-hint">{tr("pjx.intro")}</p>
        {loadErr && (
          <p className="pjx-error" role="alert">
            {loadErr} <Button small onClick={() => void load()}>{tr("pjx.retry")}</Button>
          </p>
        )}
        {projects === null ? (
          !loadErr && <p className="muted">{tr("common.loading")}</p>
        ) : projects.length === 0 ? (
          <p className="muted">{tr("pjx.empty")}</p>
        ) : (
          <ul className="pjx-list">
            {projects.map((p) => {
              const broken = p.repos.filter((r) => r.state !== "ok").map((r) => r.folder);
              const open = p.repos.filter((r) => shared.has(r.folder)).map((r) => r.folder);
              return (
                <li key={p.id} className="pjx-row">
                  <div className="pjx-main">
                    <strong>{p.name}</strong>
                    <span className="muted">{p.repos.length ? p.repos.map((r) => r.folder).join(", ") : tr("pjx.no_repos")}</span>
                    {broken.length > 0 && <span className="pjx-warn">{tr("pjx.row_broken", { folders: broken.join(", ") })}</span>}
                    {open.length > 0 && <span className="pjx-warn">{tr("pjx.row_shared", { folders: open.join(", ") })}</span>}
                  </div>
                  <IconButton icon="edit" label={tr("pjx.edit", { name: p.name })} disabled={busy} onClick={() => setEditing(p)} />
                  <IconButton icon="trash" label={tr("pjx.delete", { name: p.name })} disabled={busy} onClick={() => void remove(p)} />
                </li>
              );
            })}
          </ul>
        )}
      </div>
      <footer className="ui-modal-foot">
        <Button icon="add" disabled={busy || projects === null} onClick={() => setEditing("new")}>
          {tr("pjx.new")}
        </Button>
      </footer>
    </Modal>
  );
}
