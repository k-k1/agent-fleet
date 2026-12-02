// LimitHistoryChart — one panel of the subscription limit history (ADR 0148 decision 4): a
// multi-series step chart, one colour per provider account, y = REMAINING percent, x = time.
//
// TrendChart draws one series by sampling; this draws runs. A run is a level from its first to its
// last real observation, two runs of one window are joined by a dotted riser (nothing was observed
// between), the line breaks at a window reset and is marked there, nothing is ever drawn back up
// to 100, and a stretch the board was off is a hatched gap. The forecast is dashed inside a shaded
// band from the newest reading. Each account's colour is its ordinal's, so a colour belongs to an
// account and not to the order the answer came in.
import { fmtDateTime, TIME_HM } from "../../lib/intl.ts";
import { useT } from "../../lib/i18n/index.ts";
import { accountColorClass, type HistoryAccount, type UnitModel } from "./limitHistory.ts";

const VW = 600;
const VH = 120;
const PAD = 2;

interface Props {
  model: UnitModel;
  accounts: HistoryAccount[];
  title: string;
}

export function LimitHistoryChart({ model, accounts, title }: Props) {
  const tr = useT();
  const span = model.t1 - model.t0;
  const x = (t: number) => +(((Math.max(model.t0, Math.min(model.t1, t)) - model.t0) / span) * VW).toFixed(2);
  const y = (rem: number) => +(VH - PAD - (Math.max(0, Math.min(100, rem)) / 100) * (VH - 2 * PAD)).toFixed(2);
  const ordinal = new Map(accounts.map((a) => [a.key, a.ordinal]));
  const f = model.forecast;
  // The forecast may run past "now" up to the reset; the chart's right edge is the reset then, so
  // the dashed lines are drawn inside the panel instead of being clipped.
  const t1 = f.state === "forecast" && f.band ? Math.max(model.t1, f.band.tEnd) : model.t1;
  const xr = (t: number) => +(((Math.max(model.t0, Math.min(t1, t)) - model.t0) / (t1 - model.t0)) * VW).toFixed(2);
  const X = t1 > model.t1 ? xr : x;

  return (
    <svg
      className="lh-chart"
      viewBox={`0 0 ${VW} ${VH}`}
      height={VH}
      preserveAspectRatio="none"
      role="img"
      aria-label={title}
    >
      {[25, 50, 75].map((g) => (
        <line key={g} className="lh-grid" x1="0" x2={VW} y1={y(g)} y2={y(g)} />
      ))}
      {model.gaps.map((g, i) => (
        <rect key={i} className="lh-gap" x={X(g.t0)} y="0" width={Math.max(1, X(g.t1) - X(g.t0))} height={VH}>
          <title>{tr("limits.history.gap")}</title>
        </rect>
      ))}
      {model.series.map((s) => {
        const cls = accountColorClass(ordinal.get(s.key) ?? 1);
        return (
          <g key={s.key} className={"lh-series " + cls}>
            {s.resets.map((r, i) => (
              <line key={"r" + i} className={"lh-reset" + (r.approx ? " lh-reset--approx" : "")} x1={X(r.t)} x2={X(r.t)} y1="0" y2={VH}>
                <title>{tr(r.approx ? "limits.history.reset_approx" : "limits.history.reset_mark")}</title>
              </line>
            ))}
            {s.risers.map((r, i) => (
              <line key={"s" + i} className="lh-riser" x1={X(r.t0)} y1={y(r.rem0)} x2={X(r.t1)} y2={y(r.rem1)} />
            ))}
            {s.levels.map((l, i) =>
              l.point ? (
                <circle key={"p" + i} className="lh-point" cx={X(l.t0)} cy={y(l.rem)} r="2.2" />
              ) : (
                <line key={"l" + i} className="lh-level" x1={X(l.t0)} x2={X(l.t1)} y1={y(l.rem)} y2={y(l.rem)} />
              ),
            )}
          </g>
        );
      })}
      {f.state === "forecast" && f.start && f.band && (
        <g className="lh-forecast">
          <polygon
            className="lh-band"
            points={`${X(f.start.t)},${y(f.start.rem)} ${X(f.band.tEnd)},${y(f.band.remHigh)} ${X(f.band.tEnd)},${y(f.band.remLow)}`}
          />
          {f.lines.map((l) => (
            <line key={l.name} className="lh-fline" x1={X(f.start!.t)} y1={y(f.start!.rem)} x2={X(l.end.t)} y2={y(l.end.rem)} />
          ))}
        </g>
      )}
      {f.state === "exhausted" && f.start && f.observedAt && (
        <g className="lh-forecast">
          <circle className="lh-exhausted" cx={X(f.start.t)} cy={y(0)} r="3.5">
            <title>{tr("limits.history.exhausted", { time: fmtDateTime(f.observedAt, TIME_HM) })}</title>
          </circle>
        </g>
      )}
    </svg>
  );
}
