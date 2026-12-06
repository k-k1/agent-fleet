import type { ComponentProps } from "react";
import { relTime } from "../../lib/intl.ts";
import type { Session } from "../../types/session.ts";
import { useT } from "../../lib/i18n/index.ts";
import { displayName } from "../../lib/sessionview.ts";
import { SessionRow } from "../sessions/SessionRow.tsx";

export function recentOutputExpiry(s: Session, now: number): number | undefined {
  const output = Date.parse(s.lastOutputAt || "");
  const age = now - output;
  // Allow for a small clock difference between the browser and the workspace.
  if (s.alive && age >= -5000 && age < 10_000) return output + 10_000;
  return undefined;
}

export function TerminalCard({
  meta, now, ...props
}: Omit<ComponentProps<typeof SessionRow>, "presentation"> & {
  meta: { shown: string; full: string };
  now: number;
}) {
  const { s } = props;
  const tr = useT();
  const original = displayName(s);
  const name = s.alive && s.titleSetBy !== "user" ? s.termTitle || original : original;
  const timestamp = Date.parse((s.alive ? s.lastUsedAt : s.stoppedAt) || "");
  const ageAt = Math.max(now, timestamp);
  const relative = relTime(timestamp, ageAt, "narrow");
  const timeLabel = relative && tr(s.alive ? "terms.last_used" : "terms.stopped_at", { time: relTime(timestamp, ageAt) });
  const time = relative && <span className="term-card-time" title={timeLabel}>{relative}</span>;
  const recentOutput = recentOutputExpiry(s, now) !== undefined;
  const tooltip = [name, name !== original ? original : "", meta.full, timeLabel, recentOutput ? tr("terms.recent_output") : ""]
    .filter(Boolean).join("\n");

  return (
    <SessionRow {...props} presentation={{
      tooltip,
      content: (
        <span className="term-card-body">
          <span className="term-card-head">
            <span className="sess-l1">{name}</span>
            {recentOutput && <span className="term-card-activity" role="img" aria-label={tr("terms.recent_output")} />}
            {!meta.shown && time}
          </span>
          {meta.shown && (
            <span className="term-card-secondary">
              <span className="term-card-meta">{meta.shown}</span>
              {time}
            </span>
          )}
        </span>
      ),
    }} />
  );
}
