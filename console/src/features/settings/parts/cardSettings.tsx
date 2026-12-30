import type { ReactNode } from "react";
import { useEffect, useState } from "react";
import { useSettingsUI } from "../store.ts";

// The two pieces every connection card's settings area is built from — the agent cards'
// behaviour settings and the chat cards' notification settings render exactly this markup, so
// it lives once here rather than as two copies that drift.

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

// SettingsDisclosure: the collapsed-by-default settings area under a card, so the card reads
// as "connect" first with the detail a deliberate second level. A link to an item it `holds`
// opens it.
export function SettingsDisclosure({ label, holds, children }: { label: ReactNode; holds: (item: string) => boolean; children?: ReactNode }) {
  const asked = useSettingsUI((s) => s.settingsItem);
  const wanted = !!asked && holds(asked.id);
  const [open, setOpen] = useState(wanted);
  useEffect(() => {
    if (wanted) setOpen(true);
  }, [asked, wanted]);
  return (
    <div className={"p-settings" + (open ? " open" : "")}>
      <button type="button" className="ps-disclosure" aria-expanded={open} onClick={() => setOpen((o) => !o)}>
        <span className="ps-caret" aria-hidden="true">
          {open ? "▾" : "▸"}
        </span>
        {label}
      </button>
      {open && <div className="ps-body">{children}</div>}
    </div>
  );
}
