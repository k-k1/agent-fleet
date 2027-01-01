// LimitHistoryChart — one panel of the subscription limit history (ADR 0148 decision 4): a
// multi-series step chart, one colour per provider account, y = REMAINING percent, x = time.
//
// A run is a level from its first to its last real observation, two runs of one window are joined
// by a dotted riser (nothing was observed between), the line breaks at a window reset and is marked
// there, nothing is ever drawn back up to 100, and a stretch the board was off is a hatched gap.
// The forecast is dashed inside a shaded region from the newest reading. The axis is fixed: the
// span back, a window length ahead of "now", so a forecast appearing never moves the time a place
// on the axis stands for. The tick labels are HTML beside the SVG, so they keep their shape when
// the plot stretches. Each account's colour is its ordinal's.
import type { CSSProperties } from "react";
import { fmtDateTime, TIME_HM } from "../../lib/intl.ts";
import { useT } from "../../lib/i18n/index.ts";
import { accountColorClass, type HistoryAccount, type UnitModel } from "./limitHistory.ts";

const VW = 600;
const VH = 120;
const PAD = 2;
const Y_TICKS = [0, 25, 50, 75, 100];

interface Props {
  model: UnitModel;
  accounts: HistoryAccount[];
  title: string;
}

export function LimitHistoryChart({ model, accounts, title }: Props) {
  const tr = useT();
  const span = model.t1 - model.t0;
  const px = (t: number) => (Math.max(model.t0, Math.min(model.t1, t)) - model.t0) / span;
  const x = (t: number) => +(px(t) * VW).toFixed(2);
  const y = (rem: number) => +(VH - PAD - (Math.max(0, Math.min(100, rem)) / 100) * (VH - 2 * PAD)).toFixed(2);
  const ordinal = new Map(accounts.map((a) => [a.key, a.ordinal]));
  const f = model.forecast;
  const when = (t: number) => fmtDateTime(t);
  const at = (t: number) => fmtDateTime(t, TIME_HM);

  return (
    <div className="lh-plot">
      <div className="lh-yaxis" aria-hidden="true">
        {Y_TICKS.map((g) => (
          <span key={g} style={{ top: `${(y(g) / VH) * 100}%` }}>
            {g}%
          </span>
        ))}
      </div>
      <svg className="lh-chart" viewBox={`0 0 ${VW} ${VH}`} height={VH} preserveAspectRatio="none" role="img" aria-label={title}>
        {Y_TICKS.map((g) => (
          <line key={g} className="lh-grid" x1="0" x2={VW} y1={y(g)} y2={y(g)} />
        ))}
        {model.ticks.map((t) => (
          <line key={t} className="lh-grid lh-grid--v" x1={x(t)} x2={x(t)} y1="0" y2={VH} />
        ))}
        <line className="lh-now" x1={x(model.now)} x2={x(model.now)} y1="0" y2={VH}>
          <title>{tr("limits.history.now")}</title>
        </line>
        {model.gaps.map((g, i) => (
          <rect key={i} className="lh-gap" x={x(g.t0)} y="0" width={Math.max(1, x(g.t1) - x(g.t0))} height={VH}>
            <title>{tr("limits.history.gap")}</title>
          </rect>
        ))}
        {model.series.map((s) => {
          const cls = accountColorClass(ordinal.get(s.key) ?? 1);
          return (
            <g key={s.key} className={"lh-series " + cls}>
              {s.resets.map((r, i) => (
                <line key={"r" + i} className={"lh-reset" + (r.approx ? " lh-reset--approx" : "")} x1={x(r.t)} x2={x(r.t)} y1="0" y2={VH}>
                  <title>{tr(r.approx ? "limits.history.reset_approx" : "limits.history.reset_mark", { time: when(r.t) })}</title>
                </line>
              ))}
              {s.risers.map((r, i) => (
                <line key={"s" + i} className="lh-riser" x1={x(r.t0)} y1={y(r.rem0)} x2={x(r.t1)} y2={y(r.rem1)} />
              ))}
              {s.levels.map((l, i) =>
                l.point ? (
                  <circle key={"p" + i} className="lh-point" cx={x(l.t0)} cy={y(l.rem)} r="2.2">
                    <title>{tr("limits.history.reading", { pct: Math.round(l.rem), from: at(l.t0), to: at(l.t1) })}</title>
                  </circle>
                ) : (
                  <line key={"l" + i} className="lh-level" x1={x(l.t0)} x2={x(l.t1)} y1={y(l.rem)} y2={y(l.rem)}>
                    <title>{tr("limits.history.reading", { pct: Math.round(l.rem), from: at(l.t0), to: at(l.t1) })}</title>
                  </line>
                ),
              )}
            </g>
          );
        })}
        {f.state === "forecast" && f.start && f.band && (
          <g className="lh-forecast">
            <polygon className="lh-band" points={f.band.points.map((p) => `${x(p.t)},${y(p.rem)}`).join(" ")} />
            {f.lines.map((l) => (
              <line key={l.name} className="lh-fline" x1={x(f.start!.t)} y1={y(f.start!.rem)} x2={x(l.end.t)} y2={y(l.end.rem)} />
            ))}
          </g>
        )}
        {f.state === "exhausted" && f.start && f.observedAt && (
          <g className="lh-forecast">
            <circle className="lh-exhausted" cx={x(f.start.t)} cy={y(0)} r="3.5">
              <title>{tr("limits.history.exhausted", { time: at(f.observedAt) })}</title>
            </circle>
          </g>
        )}
      </svg>
      <div className="lh-xaxis" aria-hidden="true">
        {model.ticks.map((t) => (
          <span key={t} style={{ "--at": px(t) } as CSSProperties}>
            {when(t)}
          </span>
        ))}
      </div>
    </div>
  );
}
