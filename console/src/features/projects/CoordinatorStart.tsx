// CoordinatorStart — starts a project's coordinator, or a new one in place of the current one
// (ADR 0158 decisions 2 and 9). Offered only for the kinds the Agent says can be one.
import { useState } from "react";
import { catalogKinds, coordinatorDriver, coordinatorOpens, useKindCatalogVersion } from "../../agents/kindCatalog.ts";
import { getFoldScopeRev } from "../../lib/foldStore.ts";
import { useT } from "../../lib/i18n/index.ts";
import { clampSessionTitle } from "../../lib/sessionTitle.ts";
import { displayName } from "../../lib/sessionview.ts";
import { getSettings, retryPrefsSync, setSetting, useSettings, waitPrefsSaved } from "../../lib/settings.ts";
import type { Session } from "../../types/session.ts";
import { Button } from "../../ui/Button.tsx";
import { LaunchModal } from "../repos/LaunchModal.tsx";
import { useRepoRailContext } from "../repos/useRepoRail.ts";
import { useStartWork } from "../repos/useStartWork.ts";
import type { Project } from "./api.ts";
import { useSharing } from "./useSharing.ts";

interface Props {
  project: Project;
  /** The coordinator the project has now. */
  current?: Session;
}

export function CoordinatorStart({ project, current }: Props) {
  const tr = useT();
  useKindCatalogVersion();
  const [open, setOpen] = useState(false);
  if (!open && !catalogKinds().some((k) => coordinatorDriver(k) !== null)) return null;
  return (
    <>
      <Button small variant={current ? "ghost" : undefined} onClick={() => setOpen(true)}>
        {tr(current ? "pjx.coord_replace" : "pjx.coord_start")}
      </Button>
      {open && <CoordinatorLaunch project={project} current={current} onClose={() => setOpen(false)} />}
    </>
  );
}

function CoordinatorLaunch({ project, current, onClose }: Props & { onClose: () => void }) {
  const tr = useT();
  const ctx = useRepoRailContext();
  const steering = useSettings().sessionFleetSpawn;
  const [unsaved, setUnsaved] = useState(false);
  const startWork = useStartWork({ policyInline: true });
  // The children it starts in a shared repository carry the project's text (ADR 0158 decision 11).
  const { shared, sharing, checkSharing } = useSharing();
  const visible = project.repos.map((r) => r.folder).filter((f) => shared.has(f));
  return (
    <LaunchModal
      home
      repo=""
      coordinator={{
        title: tr(current ? "pjx.coord_replace_title" : "pjx.coord_start_title", { name: project.name }),
        place: tr("pjx.coord_place"),
        driverOf: (k) => coordinatorDriver(k) ?? "",
        opens: coordinatorOpens,
        // The warning has to be there before the first child can start.
        blocked: !steering || (project.repos.length > 0 && sharing === "checking"),
      }}
      allowWorktree={false}
      kinds={ctx.launchKinds.filter((k) => coordinatorDriver(k) !== null)}
      access={ctx.access}
      claudeExpired={ctx.claudeExpired}
      settling={ctx.connsSettling}
      initialTitle={clampSessionTitle(tr("pjx.coord_name", { name: project.name }))}
      notice={
        <>
          <p className="ui-field-hint">{tr(ctx.launchKinds.some(coordinatorOpens) ? "pjx.coord_notice_role" : "pjx.coord_notice")}</p>
          {current && <p className="pjx-warn">{tr("pjx.coord_replaces", { name: displayName(current) })}</p>}
          {!steering && (
            <p className="pjx-warn" role="alert">
              {tr("pjx.coord_steering")}{" "}
              <Button small onClick={() => setSetting("sessionFleetSpawn", true)}>{tr("pjx.coord_steering_on")}</Button>
            </p>
          )}
          {steering && unsaved && <p className="pjx-error" role="alert">{tr("pjx.coord_unsaved")}</p>}
          {visible.length > 0 && <p className="pjx-warn" role="status">{tr("pjx.shared_warning", { folders: visible.join(", ") })}</p>}
          {project.repos.length > 0 && sharing === "checking" && <p className="ui-field-hint" role="status">{tr("pjx.sharing_checking")}</p>}
          {project.repos.length > 0 && sharing === "failed" && (
            <p className="pjx-warn" role="status">
              {tr("pjx.sharing_failed")} <Button small onClick={checkSharing}>{tr("pjx.retry")}</Button>
            </p>
          )}
        </>
      }
      onClose={onClose}
      onLaunch={async (o) => {
        // The Agent reads the switch when it starts the session, so it has to have the member's
        // choice, on or off. The revision and not the scope: a member can leave and come back.
        const rev = getFoldScopeRev();
        setUnsaved(false);
        const saved = await waitPrefsSaved();
        if (rev !== getFoldScopeRev() || !getSettings().sessionFleetSpawn) return { ok: false };
        if (!saved) {
          setUnsaved(true);
          retryPrefsSync();
          return { ok: false };
        }
        // seedless: a memo or a handoff proposal waiting for another launch is not part of this one.
        return startWork({ dir: "", repo: "", seedless: true, project: { id: project.id, folder: "", coordinator: { replaces: current?.name ?? "" } } }, o);
      }}
    />
  );
}
