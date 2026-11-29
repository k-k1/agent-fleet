import type { ReactNode } from "react";
import { useT } from "../../lib/i18n/index.ts";
import { targetReason, type ScheduleTarget, type TargetState } from "./target.ts";

/** The warning a schedule's target earns when it can no longer run as the member set it up: archived,
 * handed over to another agent (with a link to the successor) or missing. Nothing for a healthy or
 * an unreadable target — an unreadable one is not claimed to be either. `link` draws the successor's
 * session link; the row and the modal each open sessions their own way. */
export function TargetStateBadge({
  state,
  target,
  policy,
  link,
}: {
  state: TargetState;
  target: ScheduleTarget | null;
  policy: "fail" | "recreate";
  link: (name: string) => ReactNode;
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
        </>
      );
    default:
      return null;
  }
}
