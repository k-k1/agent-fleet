import { useEffect, useState } from "react";
import { getSettings, setSettings, useSettings } from "../../../lib/settings.ts";
import { useT, type MsgKey } from "../../../lib/i18n/index.ts";
import { cellKey, NOTIFY_ROWS, notifyCell, notifyCellPatch, PROJECT_ROWS, type CellGroup, type NotifyEffect } from "../../notifications/prefs.ts";
import { useSettingsUI } from "../store.ts";

const COLUMNS: [NotifyEffect, MsgKey][] = [
  ["unread", "noti.col_unread"],
  ["os", "noti.col_os"],
  ["voice", "noti.col_voice"],
];

// NotificationTable — the notification settings table: one row per group of notification kinds,
// one column per effect (features/notifications/prefs.ts), once for ordinary sessions and once for
// projects. A real table, so a screen reader
// announces the row and column of every switch; each switch is a native checkbox with role
// "switch", so Tab and Space work without any key handling here. A cell that cannot be turned
// off is shown disabled and on, rather than left blank, so the column still reads as "this
// happens".
export function NotificationTable() {
  const tr = useT();
  const s = useSettings();
  const [group, setGroup] = useState<CellGroup>(undefined);
  // A settings link to a cell shows the table that has it.
  const asked = useSettingsUI((st) => st.settingsItem);
  useEffect(() => {
    const m = /^notifications\.(project-)?[a-z-]+\.(unread|os|voice)$/.exec(asked?.id ?? "");
    if (m) setGroup(m[1] ? "project" : undefined);
  }, [asked]);
  return (
    <>
    <div className="ui-seg noti-groups" role="group" aria-label={tr("noti.table_groups")}>
      {([[undefined, "noti.group_sessions"], ["project", "noti.group_project"]] as [CellGroup, MsgKey][]).map(([g, label]) => (
        <button key={label} type="button" className={"seg-btn" + (group === g ? " seg-btn--active" : "")} aria-pressed={group === g} onClick={() => setGroup(g)}>
          {tr(label)}
        </button>
      ))}
    </div>
    {group && <p className="muted ds-note">{tr("noti.table_project_note")}</p>}
    <table className="noti-table">
      <caption className="noti-table-caption">{tr("noti.table_caption")}</caption>
      <thead>
        <tr>
          <th scope="col">{tr("noti.col_kind")}</th>
          {COLUMNS.map(([effect, label]) => (
            <th key={effect} scope="col">{tr(label)}</th>
          ))}
        </tr>
      </thead>
      <tbody>
        {(group ? PROJECT_ROWS : NOTIFY_ROWS).map((r) => (
          <tr key={r.row}>
            <th scope="row">
              <span className="noti-table-row">{tr(r.label)}</span>
              <span className="noti-table-hint">{tr(r.hint)}</span>
            </th>
            {COLUMNS.map(([effect, label]) => {
              const fixed = effect === "unread" && !!r.unreadFixed;
              const name = tr("noti.cell_aria", { row: tr(r.label), effect: tr(label) });
              return (
                <td key={effect} data-settings-item={fixed ? undefined : `notifications.${cellKey(r.row, group)}.${effect}`}>
                  <input
                    type="checkbox"
                    role="switch"
                    className="noti-switch"
                    checked={notifyCell(s, r.row, effect, group)}
                    disabled={fixed}
                    title={fixed ? tr("noti.cell_fixed") : undefined}
                    aria-label={fixed ? `${name} — ${tr("noti.cell_fixed")}` : name}
                    // Read the settings at the moment of the click, not the render's snapshot:
                    // the patch rewrites whole maps, and a stale copy would undo a cell another
                    // tab or a keyboard command changed in between.
                    onChange={(e) => setSettings(notifyCellPatch(getSettings(), r.row, effect, e.target.checked, group))}
                  />
                </td>
              );
            })}
          </tr>
        ))}
      </tbody>
    </table>
    </>
  );
}
