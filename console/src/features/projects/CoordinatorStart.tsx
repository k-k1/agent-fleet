// CoordinatorStart — starts a project's coordinator, or a new one in place of the current one
// (ADR 0158 decisions 2 and 9). Offered only for the kinds the Agent says can be one.
import { useState } from "react";
import { catalogKinds, coordinatorDriver, useKindCatalogVersion } from "../../agents/kindCatalog.ts";
import { foldScopeKey } from "../../lib/foldStore.ts";
import { useT } from "../../lib/i18n/index.ts";
import { clampSessionTitle } from "../../lib/sessionTitle.ts";
import { displayName } from "../../lib/sessionview.ts";
import { setSetting, useSettings, waitPrefsSaved } from "../../lib/settings.ts";
import type { Session } from "../../types/session.ts";
import { Button } from "../../ui/Button.tsx";
import { LaunchModal } from "../repos/LaunchModal.tsx";
import { useRepoRailContext } from "../repos/useRepoRail.ts";
import { useStartWork } from "../repos/useStartWork.ts";
import type { Project } from "./api.ts";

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
  const startWork = useStartWork({ policyInline: true });
  return (
    <LaunchModal
      home
      repo=""
      coordinator={{
        title: tr(current ? "pjx.coord_replace_title" : "pjx.coord_start_title", { name: project.name }),
        place: tr("pjx.coord_place"),
        driverOf: (k) => coordinatorDriver(k) ?? "",
      }}
      allowWorktree={false}
      kinds={ctx.launchKinds.filter((k) => coordinatorDriver(k) !== null)}
      access={ctx.access}
      claudeExpired={ctx.claudeExpired}
      settling={ctx.connsSettling}
      initialTitle={clampSessionTitle(tr("pjx.coord_name", { name: project.name }))}
      notice={
        <>
          <p className="ui-field-hint">{tr("pjx.coord_notice")}</p>
          {current && <p className="pjx-warn">{tr("pjx.coord_replaces", { name: displayName(current) })}</p>}
          {!steering && (
            <p className="pjx-warn" role="alert">
              {tr("pjx.coord_steering")}{" "}
              <Button small onClick={() => setSetting("sessionFleetSpawn", true)}>{tr("pjx.coord_steering_on")}</Button>
            </p>
          )}
        </>
      }
      onClose={onClose}
      onLaunch={async (o) => {
        // The Agent reads the switch when it starts the session.
        const scope = foldScopeKey();
        if (steering) await waitPrefsSaved();
        if (scope !== foldScopeKey()) return { ok: false }; // the project is of the member before
        // seedless: a memo or a handoff proposal waiting for another launch is not part of this one.
        return startWork({ dir: "", repo: "", seedless: true, project: { id: project.id, folder: "", coordinator: { replaces: current?.name ?? "" } } }, o);
      }}
    />
  );
}
