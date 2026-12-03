import type { ComponentProps } from "react";
import { relTime } from "../../lib/intl.ts";
import { useT } from "../../lib/i18n/index.ts";
import { displayName } from "../../lib/sessionview.ts";
import { SessionRow } from "../sessions/SessionRow.tsx";

export interface TerminalMeta {
  command: string;
  path: string;
  detail: string;
  time: string;
}

export function TerminalCard({
  meta, hide, now, ...props
}: Omit<ComponentProps<typeof SessionRow>, "presentation"> & {
  meta: TerminalMeta;
  hide: ReadonlySet<keyof TerminalMeta>;
  now: number;
}) {
  const { s } = props;
  const tr = useT();
  const original = displayName(s);
  const name = s.alive && s.titleSetBy !== "user" ? s.termTitle || original : original;
  const details = (keys: (keyof TerminalMeta)[]) => keys.map((key) => meta[key]).filter(Boolean).join(" · ");
  const secondary: (keyof TerminalMeta)[] = ["command", "path", "detail"];
  const shown = details(secondary.filter((key) => !hide.has(key)));
  const full = details(secondary);
  const timeLabel = meta.time && tr(s.alive ? "terms.last_used" : "terms.stopped_at", { time: relTime(s.alive ? s.lastUsedAt : s.stoppedAt, now) });
  const outputAge = now - Date.parse(s.lastOutputAt || "");
  const recentOutput = s.alive && outputAge >= 0 && outputAge < 10_000;
  const tooltip = [name, name !== original ? original : "", full, timeLabel, recentOutput ? tr("terms.recent_output") : ""]
    .filter(Boolean).join("\n");

  return (
    <SessionRow {...props} presentation={{
      tooltip,
      content: (
        <span className="term-card-body">
          <span className="term-card-head">
            <span className="sess-l1">{name}</span>
            {recentOutput && <span className="term-card-activity" role="img" aria-label={tr("terms.recent_output")} />}
            {meta.time && !hide.has("time") && <span className="term-card-time" title={timeLabel}>{meta.time}</span>}
          </span>
          {shown && <span className="term-card-meta">{shown}</span>}
        </span>
      ),
    }} />
  );
}
