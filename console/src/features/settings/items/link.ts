// Opening Settings at one item (ADR 0160 decision 6). A link only opens: it carries no value, and
// nothing on the way may save a setting.
import { useSettingsUI } from "../store.ts";
import { SETTINGS_ITEMS, SETTINGS_SECTIONS } from "./index.ts";
import type { SettingsItem } from "./types.ts";

export const settingsItemOf = (id: string): SettingsItem | undefined => SETTINGS_ITEMS.find((i) => i.id === id);

/** Opens the page of the item and asks for the item on it. An id that is not in the list opens the
 *  page its first word names, if any, and the dialog says that the setting is unknown. */
export function openSettingsItem(id: string): void {
  const item = settingsItemOf(id);
  const page = item?.section ?? SETTINGS_SECTIONS.find((s) => s.key === id.split(".")[0])?.key;
  useSettingsUI.getState().openSettings(page && item?.view ? `${page}:${item.view}` : page, { item: id });
}

/** The id in `?settings=<id>` (null: none), and the query without it. The sign-in returns read the
 *  same query string, so nothing else in it is touched. */
export function parseSettingsLink(search: string): { id: string; rest: string } | null {
  const q = new URLSearchParams(search);
  const id = q.get("settings");
  if (id === null) return null;
  q.delete("settings");
  const s = q.toString();
  return { id, rest: s ? "?" + s : "" };
}
