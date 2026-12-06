import type { ReactNode } from "react";
import { useT } from "../../lib/i18n/index.ts";
import { targetReason, type RetargetOffer, type ScheduleTarget, type TargetState } from "./target.ts";

/** The warning a schedule's target earns when it can no longer run as the member set it up: archived,
 * handed over to another agent (with a link to the successor) or missing. Nothing for a healthy or
 * an unreadable target — an unreadable one is not claimed to be either. `link` draws the successor's
 * session link; the row and the modal each open sessions their own way. */
export function TargetStateBadge({
  state,
  target,
  policy,
  link,
  retarget,
}: {
  state: TargetState;
  target: ScheduleTarget | null;
  policy: "fail" | "recreate";
  link: (name: string) => ReactNode;
  /** The fix for a handed-over target: the successor to point the schedule at, and the click that does
   * it. `busy` covers the write in flight and any other reason the caller cannot take it now;
   * `note` is why when it is a reason the member should read (a disabled button carries it). */
  retarget?: { offer: RetargetOffer; onClick: () => void; busy?: boolean; note?: string | null };
}) {
  const tr = useT();
  const title = targetReason(state, target, policy) ?? undefined;
  const cls = "ui-badge ui-badge-warn sched-badge sched-target-badge";
  switch (state.kind) {
    case "archived":
      return (
        <span className={cls} title={title}>
          {tr("sched.target_archived")}
        </span>
      );
    case "retired":
      return (
        <span className={cls} title={title}>
          {tr("sched.target_retired")}
        </span>
      );
    case "gone":
      return (
        <span className={cls} title={title}>
          {tr("sched.target_gone")}
        </span>
      );
    case "handed":
      return (
        <>
          <span className={cls} title={title}>
            {tr("sched.target_handed")}
          </span>{" "}
          {link(state.to)}
          {retarget && (
            <>
              {" "}
              <button
                type="button"
                className="sched-retarget-btn"
                disabled={!!retarget.offer.blocked || !!retarget.busy || !!retarget.note}
                title={retarget.offer.blocked ?? retarget.note ?? undefined}
                onClick={(e) => {
                  e.stopPropagation();
                  retarget.onClick();
                }}
                onKeyDown={(e) => e.stopPropagation()}
              >
                {tr("sched.retarget", { name: retarget.offer.to })}
              </button>
            </>
          )}
        </>
      );
    default:
      return null;
  }
}
