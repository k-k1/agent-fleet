// ProjectChoice — in the launch dialog of a handoff proposal, the project to start the session in.
// A proposal never picks one by itself (ADR 0158 decision 9): it is text another session wrote.
import { useEffect, useState } from "react";
import { useT } from "../../lib/i18n/index.ts";
import { useReposStore, type Repo } from "../repos/store.ts";
import { listProjects, type Project } from "./api.ts";
import { useSharing } from "./useSharing.ts";
import "./projects.css";

export function ProjectChoice({ repo, value, onChange }: { repo: Pick<Repo, "name" | "path">; value: string; onChange: (id: string) => void }) {
  const tr = useT();
  const [projects, setProjects] = useState<Project[]>([]);
  const { shared, sharing } = useSharing();
  // A project lists base working copies by folder name and starts there. The dialog can be for a
  // checkout elsewhere, a worktree or a folder inside, under the same name.
  const listed = useReposStore((s) => s.repos.some((r) => !r.worktree && r.name === repo.name && r.path === repo.path));

  useEffect(() => {
    let live = true;
    // Without the list there is nothing to choose, and the launch is the usual one.
    void listProjects().then((res) => live && !res.error && setProjects(res.projects));
    return () => {
      live = false;
    };
  }, []);

  const here = listed ? projects.filter((p) => p.repos.some((r) => r.folder === repo.name && r.state === "ok")) : [];
  const chosen = here.find((p) => p.id === value);
  const lost = !!value && !chosen;
  useEffect(() => {
    if (lost) onChange(""); // what is not on screen is not launched with
  }, [lost, onChange]);
  if (!here.length) return null;
  return (
    <div className="pjx-choice">
      <label>
        {tr("pjx.choice")}{" "}
        <select value={chosen ? value : ""} onChange={(e) => onChange(e.target.value)}>
          <option value="">{tr("pjx.choice_none")}</option>
          {here.map((p) => (
            <option key={p.id} value={p.id}>{p.name}</option>
          ))}
        </select>
      </label>
      {chosen && <p className="ui-field-hint">{tr("pjx.launch_notice", { name: chosen.name })}</p>}
      {chosen && shared.has(repo.name) && <p className="pjx-warn" role="status">{tr("pjx.shared_warning", { folders: repo.name })}</p>}
      {chosen && !shared.has(repo.name) && sharing !== "known" && <p className="pjx-warn" role="status">{tr(sharing === "failed" ? "pjx.sharing_failed" : "pjx.sharing_checking")}</p>}
    </div>
  );
}
