// ProjectsModal — the member's projects (ADR 0158): the list, the form that makes or edits one,
// and the launch of a session from one.
import { useCallback, useEffect, useRef, useState } from "react";
import { foldScopeKey } from "../../lib/foldStore.ts";
import { Modal } from "../../ui/Modal.tsx";
import { Button, IconButton } from "../../ui/Button.tsx";
import { useConfirm } from "../../ui/ConfirmProvider.tsx";
import { useToast } from "../../ui/ToastProvider.tsx";
import { useT } from "../../lib/i18n/index.ts";
import { errText } from "../../core/api/client.ts";
import { useReposStore } from "../repos/store.ts";
import type { Repo } from "../repos/store.ts";
import { ProjectForm } from "./ProjectForm.tsx";
import { ProjectLaunch } from "./ProjectLaunch.tsx";
import { useSharing } from "./useSharing.ts";
import { deleteProject, isPaused } from "./api.ts";
import type { Project } from "./api.ts";
import { openProject } from "./open.ts";
import { useProjects, useProjectsStore } from "./store.ts";
import "./projects.css";


export function ProjectsModal({ onClose, onLaunched }: {
  onClose: () => void;
  /** A session was started, or a project's pane opened: the member goes on there. */
  onLaunched: () => void;
}) {
  const tr = useT();
  const toast = useToast();
  const askConfirm = useConfirm();
  const known = useProjects();
  const load = useProjectsStore((s) => s.load);
  const [editing, setEditing] = useState<Project | "new" | null>(null);
  const [launching, setLaunching] = useState<{ project: Project; repo: Repo } | null>(null);
  const [busy, setBusy] = useState(false);
  const repos = useReposStore((s) => s.repos);
  const { shared, sharing, checkSharing } = useSharing();
  const owner = useRef(foldScopeKey());
  const live = useRef(true);

  useEffect(() => {
    live.current = true;
    void load();
    return () => {
      live.current = false;
    };
  }, [load]);

  /** True when the workspace on screen is no longer the one this dialog was opened in. */
  const moved = useCallback(() => foldScopeKey() !== owner.current, []);
  // The list is of the workspace the dialog was opened in or not there. A form stays: it holds what
  // the member wrote, and refuses to save.
  const hasMoved = known.scope !== owner.current;
  const { projects, error: loadErr } = hasMoved ? { projects: null, error: "" } : known;
  const idle = !editing && !launching;
  useEffect(() => {
    if (hasMoved && idle) onClose();
  }, [hasMoved, idle, onClose]);

  const remove = async (p: Project) => {
    if (busy) return;
    const ok = await askConfirm({
      title: tr("pjx.delete_title", { name: p.name }),
      body: tr("pjx.delete_body"),
      confirmLabel: tr("common.delete"),
      danger: true,
    });
    if (!ok || !live.current) return;
    if (moved()) return onClose();
    setBusy(true);
    const res = await deleteProject(p);
    if (!live.current) return;
    setBusy(false);
    if (res.error) toast(res.error === "unclear" ? tr("pjx.unknown_delete") : errText(res.error), { kind: "error" });
    await load();
  };

  if (editing) {
    return (
      <ProjectForm
        project={editing === "new" ? null : editing}
        repos={repos}
        others={(projects ?? []).map((p) => p.id)}
        shared={shared}
        sharing={sharing}
        onCheckSharing={checkSharing}
        moved={moved}
        onDone={() => {
          if (moved()) return onClose();
          setEditing(null);
          void load();
        }}
      />
    );
  }

  return (
    <>
      <Modal title={tr("pjx.title")} onClose={onClose} lockClose={busy} holdKeys className="pjx-modal">
        <div className="ui-modal-body">
          <p className="ui-field-hint">{tr("pjx.intro")}</p>
          {loadErr && (
            <p className="pjx-error" role="alert">
              {loadErr} <Button small onClick={() => void load()}>{tr("pjx.retry")}</Button>
            </p>
          )}
          {sharing === "failed" && projects?.some((p) => p.repos.length > 0) && (
            <p className="pjx-warn" role="status">
              {tr("pjx.sharing_failed")} <Button small onClick={checkSharing}>{tr("pjx.retry")}</Button>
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
                const usable = p.repos.flatMap((r) => (r.state === "ok" && repos.find((x) => x.name === r.folder && !x.worktree)) || []);
                const open = p.repos.filter((r) => shared.has(r.folder)).map((r) => r.folder);
                return (
                  <li key={p.id} className="pjx-row">
                    <div className="pjx-main">
                      <strong>{p.name}</strong>
                      <span className="muted">{p.repos.length ? p.repos.map((r) => r.folder).join(", ") : tr("pjx.no_repos")}</span>
                      {broken.length > 0 && <span className="pjx-warn">{tr("pjx.row_broken", { folders: broken.join(", ") })}</span>}
                      {open.length > 0 && <span className="pjx-warn">{tr("pjx.row_shared", { folders: open.join(", ") })}</span>}
                      {isPaused(p) ? (
                        <span className="pjx-warn">{tr("pjx.row_paused")}</span>
                      ) : usable.length > 0 ? (
                        <div className="pjx-starts">
                          {usable.map((repo) => (
                            <Button key={repo.name} small icon="play" disabled={busy} aria-label={tr("pjx.start_in", { name: p.name, folder: repo.name })} onClick={() => setLaunching({ project: p, repo })}>
                              {repo.name}
                            </Button>
                          ))}
                        </div>
                      ) : (
                        <span className="muted">{tr("pjx.start_none")}</span>
                      )}
                    </div>
                    <Button
                      small
                      disabled={busy}
                      aria-label={tr("pjx.view_open_of", { name: p.name })}
                      onClick={() => {
                        if (moved()) return onClose();
                        openProject(p.id);
                        onLaunched();
                      }}
                    >
                      {tr("pjx.view_open")}
                    </Button>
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
      {/* Stacked, not swapped in: replacing one dialog by another costs the new one its back-button guard. */}
      {launching && (
        <ProjectLaunch
          project={launching.project}
          repo={launching.repo}
          shared={shared.has(launching.repo.name)}
          sharing={sharing}
          moved={moved}
          onBack={() => setLaunching(null)}
          onLaunched={onLaunched}
        />
      )}
    </>
  );
}
