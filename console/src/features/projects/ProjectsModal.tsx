// ProjectsModal — the member's projects (ADR 0158): the list, the form that makes or edits one,
// and the launch of a session from one.
import { useCallback, useEffect, useRef, useState } from "react";
import { Modal } from "../../ui/Modal.tsx";
import { Button, IconButton } from "../../ui/Button.tsx";
import { useConfirm } from "../../ui/ConfirmProvider.tsx";
import { useToast } from "../../ui/ToastProvider.tsx";
import { useT } from "../../lib/i18n/index.ts";
import { errText, getTenant, getUser } from "../../core/api/client.ts";
import { useReposStore } from "../repos/store.ts";
import type { Repo } from "../repos/store.ts";
import { useMySharesStore } from "../sharing/store.ts";
import { ProjectForm } from "./ProjectForm.tsx";
import { ProjectLaunch } from "./ProjectLaunch.tsx";
import { sharedFolders } from "./shared.ts";
import type { SharingCheck } from "./shared.ts";
import { deleteProject, listProjects } from "./api.ts";
import type { Project } from "./api.ts";
import "./projects.css";

/** The workspace the dialog talks to: a project of one must not be written into another. */
const workspace = () => getTenant() + "\n" + getUser();

/** How long the sharing check may keep a save waiting. */
const SHARING_TIMEOUT_MS = 15_000;

export function ProjectsModal({ onClose, onLaunched }: { onClose: () => void; onLaunched: () => void }) {
  const tr = useT();
  const toast = useToast();
  const askConfirm = useConfirm();
  const [projects, setProjects] = useState<Project[] | null>(null);
  const [loadErr, setLoadErr] = useState("");
  const [editing, setEditing] = useState<Project | "new" | null>(null);
  const [launching, setLaunching] = useState<{ project: Project; repo: Repo } | null>(null);
  const [busy, setBusy] = useState(false);
  const repos = useReposStore((s) => s.repos);
  const shares = useMySharesStore((s) => s.shares);
  const shared = sharedFolders(repos, shares);
  const [sharing, setSharing] = useState<SharingCheck>("checking");
  const owner = useRef(workspace());
  const live = useRef(true);

  const load = useCallback(async () => {
    const res = await listProjects();
    if (!live.current) return;
    if (res.error) {
      setLoadErr(res.error === "unclear" ? tr("pjx.load_failed") : errText(res.error));
      return;
    }
    setLoadErr("");
    setProjects(res.projects);
  }, [tr]);

  const checkSharing = useCallback(async () => {
    setSharing("checking");
    let timer = 0;
    const late = new Promise<boolean>((done) => {
      timer = window.setTimeout(() => done(false), SHARING_TIMEOUT_MS);
    });
    const both = Promise.all([useReposStore.getState().refresh(), useMySharesStore.getState().refresh()]).then(
      // The repositories' refresh answers false when a later one replaced it, so its state is read.
      ([, read]) => read && useReposStore.getState().loadState === "ok",
      () => false,
    );
    const known = await Promise.race([both, late]);
    window.clearTimeout(timer);
    if (live.current) setSharing(known ? "known" : "failed");
  }, []);

  useEffect(() => {
    live.current = true;
    void load();
    void checkSharing();
    return () => {
      live.current = false;
    };
  }, [load, checkSharing]);

  /** True when the workspace on screen is no longer the one this dialog was opened in. */
  const moved = () => workspace() !== owner.current;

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
        onCheckSharing={() => void checkSharing()}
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
          {sharing === "failed" && (
            <p className="pjx-warn" role="status">
              {tr("pjx.sharing_failed")} <Button small onClick={() => void checkSharing()}>{tr("pjx.retry")}</Button>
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
                      {usable.length > 0 ? (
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
