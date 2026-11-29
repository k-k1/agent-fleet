import { useEffect, useId, useRef, useState } from "react";
import { t as tr, tCount } from "../../../lib/i18n/index.ts";
import { useConfirm } from "../../../ui/ConfirmProvider.tsx";
import type { BackgroundShell } from "../../../core/api/client.ts";
import { PanelToggle, usePanelOpen } from "./PanelDisclosure.tsx";

/** parseBackgroundShells keeps the well-formed entries of a messages payload's `backgroundShells`. */
export function parseBackgroundShells(v: unknown): BackgroundShell[] {
  if (!Array.isArray(v)) return [];
  return v.filter(
    (s): s is BackgroundShell =>
      !!s &&
      typeof s === "object" &&
      typeof (s as BackgroundShell).pid === "number" &&
      typeof (s as BackgroundShell).start === "number" &&
      typeof (s as BackgroundShell).command === "string",
  );
}

// A shell that has waited this long while using almost no CPU is probably waiting for
// something that will never come (measured in #3279: a bare `cat` blocked on stdin for 2 h).
// "Probably": a `sleep 3600` looks the same, so the panel only flags it and never acts on it.
const STUCK_AFTER_MS = 30 * 60 * 1000;
// The panel's own clock. A hung shell answers every poll with identical bytes, and the poll
// does not re-apply an unchanged payload, so without it the age and the stuck flag would stop
// where they were first drawn.
const CLOCK_MS = 30 * 1000;
const STUCK_CPU_SEC = 1;

/** ageMs is how long the shell has run, or null without a usable start time. */
export function ageMs(s: BackgroundShell, now: number): number | null {
  const at = Date.parse(s.startedAt ?? "");
  return Number.isFinite(at) ? Math.max(0, now - at) : null;
}

/** mayBeStuck: waiting (nothing on a CPU) for 30 min or more with under 1 s of CPU in total. */
export function mayBeStuck(s: BackgroundShell, now: number): boolean {
  const age = ageMs(s, now);
  return !s.running && age !== null && age >= STUCK_AFTER_MS && s.cpuSec < STUCK_CPU_SEC;
}

/** elapsedShort folds a duration into "45s" / "12m" / "1h20m". */
export function elapsedShort(ms: number): string {
  const sec = Math.floor(ms / 1000);
  if (sec < 60) return `${sec}s`;
  const min = Math.floor(sec / 60);
  if (min < 60) return `${min}m`;
  const h = Math.floor(min / 60);
  const m = min % 60;
  return m ? `${h}h${m}m` : `${h}h`;
}

/** BackgroundShellsPanel lists the shells a claude session left running after its turn, just
 *  above the composer, and stops one on request (#3279). The typing row's stop button is an
 *  Esc into the pane, which ends a turn but never a background shell, so this is the only way
 *  to end one from the Console. */
export function BackgroundShellsPanel({
  shells,
  stopping,
  onStop,
  now: fixedNow,
  session,
}: {
  shells: BackgroundShell[];
  stopping: ReadonlySet<number>;
  onStop: (s: BackgroundShell) => void;
  /** Pins the clock (tests). */
  now?: number;
  /** Keys the remembered open/closed choice (af.mirror-bg-open.<session>). */
  session?: string;
}) {
  const askConfirm = useConfirm();
  // The dialog outlives this panel's rows: the shell may exit (or the panel unmount) while it is
  // open, and stopping by pid afterwards could hit nothing or a reused pid.
  const liveShells = useRef({ shells, mounted: true });
  liveShells.current.shells = shells;
  useEffect(() => {
    liveShells.current.mounted = true;
    return () => {
      liveShells.current.mounted = false;
    };
  }, []);
  const [tick, setTick] = useState(() => Date.now());
  const has = shells.length > 0;
  const { open, toggle, listRef, toggleRef } = usePanelOpen("af.mirror-bg-open", session, shells.length);
  const listId = useId();
  useEffect(() => {
    if (!has || fixedNow !== undefined) return;
    setTick(Date.now());
    const id = setInterval(() => setTick(Date.now()), CLOCK_MS);
    return () => clearInterval(id);
  }, [has, fixedNow]);
  if (!has) return null;
  const now = fixedNow ?? tick;
  const stuckCount = shells.filter((s) => mayBeStuck(s, now)).length;
  return (
    <div className={"mirror-bg-shells" + (open ? "" : " collapsed")} role="status">
      <div className="mbs-head">
        <PanelToggle
          open={open}
          onToggle={toggle}
          controls={listId}
          buttonRef={toggleRef}
          icon="terminal"
          msgClass="mbs-msg"
          attention={stuckCount > 0 ? tCount("mirror.bg_shells_attention", stuckCount) : undefined}
        >
          {tCount("mirror.bg_shells", shells.length)}
        </PanelToggle>
      </div>
      <ul className="mbs-items" ref={listRef as React.RefObject<HTMLUListElement>} id={listId} hidden={!open}>
        {shells.map((s) => {
          const age = ageMs(s, now);
          const stuck = mayBeStuck(s, now);
          const busy = stopping.has(s.pid);
          return (
            <li className={"mbs-item" + (stuck ? " stuck" : "")} key={`${s.pid}-${s.start}`}>
              <code className="mbs-cmd" title={s.command}>
                {s.command || `pid ${s.pid}`}
              </code>
              <span className="mbs-meta">
                {age !== null && <span className="mbs-age">{elapsedShort(age)}</span>}
                <span className="mbs-state">
                  {stuck ? tr("mirror.bg_shell_stuck") : s.running ? tr("mirror.bg_shell_running") : tr("mirror.bg_shell_waiting")}
                </span>
              </span>
              <button
                type="button"
                className="ghost mbs-stop"
                disabled={busy}
                title={tr("mirror.bg_shell_stop_title")}
                onClick={() =>
                  void (async () => {
                    // The command goes in a scrollable, wrapping block: it can be arbitrarily long.
                    const ok = await askConfirm({
                      title: tr("mirror.bg_shell_stop_confirm_title"),
                      body: (
                        <>
                          <pre className="ui-confirm-code">{s.command || `pid ${s.pid}`}</pre>
                          <p>{tr("mirror.bg_shell_stop_confirm_body")}</p>
                        </>
                      ),
                      confirmLabel: tr("mirror.bg_shell_stop"),
                      danger: true,
                    });
                    const now = liveShells.current;
                    if (ok && now.mounted && now.shells.some((x) => x.pid === s.pid && x.start === s.start)) onStop(s);
                  })()
                }
              >
                {busy ? tr("mirror.bg_shell_stopping") : tr("mirror.bg_shell_stop")}
              </button>
            </li>
          );
        })}
      </ul>
    </div>
  );
}
