// The pause of a project in its pane (ADR 0158 decision 15): the button that pauses it or lifts the
// pause, the sessions the pause stopped, and those for which something has waited since.
import { useEffect, useState } from "react";
import { api, errText, raw } from "../../core/api/client.ts";
import { foldScopeKey } from "../../lib/foldStore.ts";
import { useT } from "../../lib/i18n/index.ts";
import { fmtDateTime } from "../../lib/intl.ts";
import { displayName } from "../../lib/sessionview.ts";
import type { Session } from "../../types/session.ts";
import { Button } from "../../ui/Button.tsx";
import { askConfirm } from "../../ui/confirmBridge.ts";
import { toast } from "../../ui/toast.ts";
import { restoreFailText } from "../sessions/restoreError.ts";
import { useSessionsStore } from "../sessions/store.ts";
import { isPaused, liftProject, pauseProject } from "./api.ts";
import type { Project } from "./api.ts";
import { useProjectsStore } from "./store.ts";
import { takeUp } from "./takeUp.ts";

/** How often the project is read again while its sessions are being stopped. */
const STOPPING_POLL_MS = 3000;

export function PauseButton({ project }: { project: Project }) {
  const tr = useT();
  const [busy, setBusy] = useState(false);
  const paused = isPaused(project);
  const press = async () => {
    const scope = foldScopeKey();
    if (!paused) {
      const ok = await askConfirm({ title: tr("pjx.pause_title", { name: project.name }), body: tr("pjx.pause_body"), confirmLabel: tr("pjx.pause") });
      if (!ok || scope !== foldScopeKey()) return;
    }
    setBusy(true);
    const res = await (paused ? liftProject : pauseProject)(project.id);
    setBusy(false);
    if (scope !== foldScopeKey()) return;
    if (res.error) toast(res.error === "unclear" ? tr("pjx.pause_unclear") : errText(res.error), { kind: "error" });
    void useProjectsStore.getState().load();
    void useSessionsStore.getState().refresh();
  };
  return (
    <Button small variant={paused ? "primary" : "ghost"} icon={paused ? "play" : "debug-pause"} disabled={busy} onClick={() => void press()}>
      {tr(paused ? "pjx.lift" : "pjx.pause")}
    </Button>
  );
}

export function PausePanel({ project, sessions }: { project: Project; sessions: Session[] }) {
  const tr = useT();
  const load = useProjectsStore((s) => s.load);
  const pause = project.pause;
  const paused = isPaused(project);
  const stopping = paused && !!pause?.stopping;
  const [busy, setBusy] = useState("");
  const [archived, setArchived] = useState<Session[]>([]);
  const [reads, setReads] = useState(0);

  useEffect(() => {
    if (!stopping) return;
    const timer = setInterval(() => void load(), STOPPING_POLL_MS);
    return () => clearInterval(timer);
  }, [stopping, load]);

  // What is not in the list of sessions is on the shelf, or deleted.
  const stopped = pause?.stopped ?? [];
  const gone = stopped.filter((n) => !sessions.some((s) => s.name === n)).join("\n");
  useEffect(() => {
    if (!gone) return setArchived([]);
    let live = true;
    void api("api/sessions/archived")
      .then((d) => live && Array.isArray(d?.sessions) && setArchived(d.sessions))
      .catch(() => {});
    return () => {
      live = false;
    };
  }, [gone, reads]);

  const held = sessions.filter((s) => s.heldByPause && (s.projectId === project.id || stopped.includes(s.name)));
  const rows = stopped.flatMap((name) => {
    const s = sessions.find((x) => x.name === name);
    if (s) return s.alive ? [] : [{ s, shelf: false }];
    const a = archived.find((x) => x.name === name);
    return a ? [{ s: a, shelf: true }] : [];
  });
  if (!paused && !held.length && !rows.length) return null;

  const act = async (name: string, run: () => Promise<unknown>) => {
    setBusy(name);
    try {
      await run();
    } finally {
      setBusy("");
    }
  };
  const restore = async (name: string) => {
    const res = await raw(`api/sessions/${encodeURIComponent(name)}/restore`, { method: "POST" }).catch(() => null);
    if (!res?.ok) toast(await restoreFailText(res), { kind: "error" });
    await useSessionsStore.getState().refresh();
    setReads((n) => n + 1);
  };
  const list = rows.length > 0 && (
    <ul className="pjx-list">
      {rows.map(({ s, shelf }) => (
        <li key={s.name} className="pjx-row">
          <span className="pjx-main">
            {displayName(s)}
            {shelf && <span className="muted">{tr("pjx.stopped_shelf")}</span>}
          </span>
          {shelf ? (
            <Button small disabled={!!busy} aria-label={tr("pjx.restore_of", { name: displayName(s) })} onClick={() => void act(s.name, () => restore(s.name))}>{tr("pjx.restore")}</Button>
          ) : (
            s.resumable !== false && (
              <Button small disabled={!!busy} aria-label={tr("pjx.resume_of", { name: displayName(s) })} onClick={() => void act(s.name, () => useSessionsStore.getState().start(s.name))}>{tr("pjx.resume")}</Button>
            )
          )}
        </li>
      ))}
    </ul>
  );
  return (
    <div className="pjv-pause">
      {paused && (
        <p className="pjx-warn" role="status">
          {tr("pjx.paused", { at: fmtDateTime(pause!.at) })} {stopping && tr("pjx.stopping")}
        </p>
      )}
      {held.length > 0 && (
        <>
          <h3 className="ovw-gtitle">{tr("pjx.held_title")}</h3>
          <ul className="pjx-list">
            {held.map((s) => (
              <li key={s.name} className="pjx-row">
                <span className="pjx-main">{displayName(s)}</span>
                <Button small variant="primary" disabled={!!busy} aria-label={tr("pjx.held_take_of", { name: displayName(s) })} onClick={() => void act(s.name, () => takeUp(s.name))}>{tr("pjx.held_take")}</Button>
              </li>
            ))}
          </ul>
        </>
      )}
      {list && (
        // Open while the project is paused; afterwards the list stays at hand, folded.
        <details key={String(paused)} open={paused}>
          <summary>{tr("pjx.stopped_title", { n: rows.length })}</summary>
          {list}
        </details>
      )}
    </div>
  );
}
