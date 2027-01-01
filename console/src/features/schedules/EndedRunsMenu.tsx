// The menu of a "Finished N" fold (#7634): the two bulk archives of that list's finished runs.
import { useLayoutEffect, useMemo, useRef } from "react";
import { createPortal } from "react-dom";
import { Icon } from "../../ui/Icon.tsx";
import { useT } from "../../lib/i18n/index.ts";
import { placeFixed } from "../../lib/placeFixed.ts";
import { useDismiss } from "../../lib/useDismiss.ts";
import { useMenuRoving } from "../../lib/useMenuRoving.ts";
import { useCloseOnAnchorScroll } from "../../lib/useCloseOnAnchorScroll.ts";
import { KEEP_LATEST, finishedRoots } from "./archiveFinished.ts";
import { useArchiveFinishedTarget } from "./archiveFinishedStore.ts";
import { buildScheduledRuns, type ScheduledRun } from "./scheduledSessions.ts";
import { useSessionsStore } from "../sessions/store.ts";

export interface EndedMenuAt {
  x: number;
  y: number;
  anchor: HTMLElement;
}

export function EndedRunsMenu({ runs, at, onClose }: { runs: ScheduledRun[]; at: EndedMenuAt; onClose: () => void }) {
  const tr = useT();
  const ref = useRef<HTMLUListElement>(null);
  const anchorRef = useRef<HTMLElement | null>(at.anchor);
  anchorRef.current = at.anchor;
  const open = useArchiveFinishedTarget((s) => s.open);
  const close = () => {
    // Focus goes back to the fold unless the press that closed the menu put it somewhere else.
    const now = document.activeElement;
    const mine = now === document.body || !!ref.current?.contains(now);
    onClose();
    if (mine && at.anchor.isConnected) at.anchor.focus({ preventScroll: true });
  };
  useDismiss([ref], true, close);
  useCloseOnAnchorScroll(anchorRef, true, close);
  useMenuRoving(ref, true);
  useLayoutEffect(() => {
    if (ref.current) placeFixed(ref.current, at.x, at.y, document.querySelector<HTMLElement>(".app-rail"));
  });
  const sessions = useSessionsStore((s) => s.sessions);
  const all = useMemo(() => buildScheduledRuns(sessions), [sessions]);
  const few = finishedRoots(runs, all, KEEP_LATEST).length === 0;
  const choose = (keep: number) => {
    close();
    open({ roots: finishedRoots(runs, all, keep), group: runs.map((r) => r.root.name), keep });
  };
  return createPortal(
    <ul className="ui-menu" ref={ref} role="menu" style={{ left: at.x, top: at.y }}>
      <li>
        <button type="button" role="menuitem" className="ui-menu-item" onClick={() => choose(0)}>
          <Icon name="archive" /> {tr("sched.arch_all")}
        </button>
      </li>
      <li>
        <button type="button" role="menuitem" className="ui-menu-item" disabled={few} onClick={() => choose(KEEP_LATEST)}>
          <Icon name="archive" /> {tr("sched.arch_keep", { n: KEEP_LATEST })}
        </button>
        {few && <div className="ui-menu-caption">{tr("sched.arch_keep_few", { n: KEEP_LATEST })}</div>}
      </li>
    </ul>,
    document.body,
  );
}
