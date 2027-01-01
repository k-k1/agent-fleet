import type { ReactNode } from "react";

// SettingRow: a labeled row inside a card's settings area (.ps-row). `data-settings-item` as on Row.
export function SettingRow({
  label,
  sub,
  children,
  "data-settings-item": item,
}: {
  label: ReactNode;
  sub?: ReactNode;
  children?: ReactNode;
  "data-settings-item"?: string;
}) {
  return (
    <div className="ps-row" data-settings-item={item}>
      <span className="ps-label">
        {label}
        {sub && <span className="sub">{sub}</span>}
      </span>
      {children}
    </div>
  );
}
