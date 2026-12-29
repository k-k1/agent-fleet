// ProjectChoice — in the launch dialog of a handoff proposal, the project to start the session in.
// A proposal never picks one by itself (ADR 0158 decision 9): it is text another session wrote.
import { useEffect, useState } from "react";
import { useT } from "../../lib/i18n/index.ts";
import { useReposStore } from "../repos/store.ts";
import { useMySharesStore } from "../sharing/store.ts";
import { listProjects, type Project } from "./api.ts";
import { sharedFolders } from "./shared.ts";
import "./projects.css";

export function ProjectChoice({ folder, value, onChange }: { folder: string; value: string; onChange: (id: string) => void }) {
  const tr = useT();
  const [projects, setProjects] = useState<Project[]>([]);
  const [sharesRead, setSharesRead] = useState<boolean | null>(null);
  const repos = useReposStore((s) => s.repos);
  const shares = useMySharesStore((s) => s.shares);

  useEffect(() => {
    let live = true;
    // Without the list there is nothing to choose, and the launch is the usual one.
    void listProjects().then((res) => live && !res.error && setProjects(res.projects));
    void useMySharesStore.getState().refresh().then(
      (read) => live && setSharesRead(!!read),
      () => live && setSharesRead(false),
    );
    return () => {
      live = false;
    };
  }, []);

  const here = projects.filter((p) => p.repos.some((r) => r.folder === folder && r.state === "ok"));
  if (!here.length) return null;
  const chosen = here.find((p) => p.id === value);
  const shared = sharedFolders(repos, shares).has(folder);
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
      {chosen && shared && <p className="pjx-warn" role="status">{tr("pjx.shared_warning", { folders: folder })}</p>}
      {chosen && !shared && !sharesRead && <p className="pjx-warn" role="status">{tr(sharesRead === false ? "pjx.sharing_failed" : "pjx.sharing_checking")}</p>}
    </div>
  );
}
