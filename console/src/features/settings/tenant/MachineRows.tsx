// One radio row per machine, shared by the member's machine picker and the tenant's default
// machine (#7137), so both screens describe a machine the same way.
import type { ReactNode } from "react";

export interface MachineRow {
  key: string;
  main: ReactNode;
  sub?: ReactNode;
}

export function MachineRows({
  name,
  label,
  groups,
  value,
  disabled,
  onPick,
}: {
  name: string;
  label: string;
  groups: Array<{ label?: string; rows: MachineRow[] }>;
  value: string;
  disabled?: boolean;
  onPick: (key: string) => void;
}) {
  return (
    <fieldset className="mrow-set" disabled={disabled}>
      <legend>{label}</legend>
      <div className="mrow-groups">
        {groups.map((g, i) => (
          <div key={i} className={g.label ? "mrow-group" : "mrow-group mrow-group--wide"} role={g.label ? "group" : undefined} aria-label={g.label}>
            {g.label && <div className="mrow-class">{g.label}</div>}
            {g.rows.map((r) => (
              <label key={r.key} className={value === r.key ? "mrow mrow--on" : "mrow"}>
                <input type="radio" name={name} value={r.key} checked={value === r.key} onChange={() => onPick(r.key)} />
                <span className="mrow-text">
                  <span className="mrow-main">{r.main}</span>
                  {r.sub && <span className="mrow-sub">{r.sub}</span>}
                </span>
              </label>
            ))}
          </div>
        ))}
      </div>
    </fieldset>
  );
}
