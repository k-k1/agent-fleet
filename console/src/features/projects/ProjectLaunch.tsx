// ProjectLaunch — the launch dialog for a session of a project: the usual form in a listed
// repository, with the project named to the Agent instead of a directory.
import { agentOf } from "../../agents/registry.ts";
import { useT } from "../../lib/i18n/index.ts";
import { LaunchModal } from "../repos/LaunchModal.tsx";
import { useRepoRailContext } from "../repos/useRepoRail.ts";
import { useStartWork } from "../repos/useStartWork.ts";
import type { Repo } from "../repos/store.ts";
import type { Project } from "./api.ts";
import type { SharingCheck } from "./shared.ts";

export function ProjectLaunch({ project, repo, shared, sharing, moved, onBack, onLaunched }: {
  project: Project;
  repo: Repo;
  shared: boolean;
  sharing: SharingCheck;
  /** True once another workspace, or another member, is on screen. */
  moved: () => boolean;
  onBack: () => void;
  onLaunched: () => void;
}) {
  const tr = useT();
  const ctx = useRepoRailContext();
  const agentKinds = ctx.launchKinds.filter((k) => agentOf(k).caps.runsInDir);
  const startWork = useStartWork({ policyInline: true });
  return (
    <LaunchModal
      repo={repo.name}
      branch={repo.branch}
      path={repo.path}
      kinds={agentKinds}
      access={ctx.access}
      claudeExpired={ctx.claudeExpired}
      settling={ctx.connsSettling}
      allowWorktree={repo.vcs !== "svn" && !repo.unborn}
      isSvn={repo.vcs === "svn"}
      isUnborn={!!repo.unborn}
      holdKeys
      notice={
        <>
          <p className="ui-field-hint">{tr("pjx.launch_notice", { name: project.name })}</p>
          {shared && <p className="pjx-warn" role="status">{tr("pjx.shared_warning", { folders: repo.name })}</p>}
          {!shared && sharing !== "known" && <p className="pjx-warn" role="status">{tr(sharing === "failed" ? "pjx.sharing_failed" : "pjx.sharing_checking")}</p>}
        </>
      }
      onClose={onBack}
      onLaunch={async (o) => {
        if (moved()) {
          onBack();
          return { ok: false };
        }
        // seedless: a memo or a handoff proposal waiting for another launch is not part of this one.
        const r = await startWork({ dir: repo.path || "", repo: repo.name, seedless: true, project: { id: project.id, folder: repo.name } }, o);
        if (r.ok) onLaunched();
        return r;
      }}
    />
  );
}
