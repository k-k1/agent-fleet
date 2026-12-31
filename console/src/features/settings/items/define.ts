// From prefs.ts, not the lib/settings.ts barrel: that one starts the sync, which needs a browser.
import { isDeviceLocalSetting, type Settings } from "../../../lib/settings/prefs.ts";
import type { MsgKey } from "../../../lib/i18n/index.ts";
import type { ItemClass, ItemText, ItemValues, OrgItem, SettingsItem } from "./types.ts";

type Rest = Partial<Pick<SettingsItem, "under" | "file" | "effect" | "resets" | "view" | "needs" | "requires" | "section">>;

const sectionOf = (id: string) => id.slice(0, id.indexOf("."));

/** An item held in the preferences. The holder follows the key's own scope, so the two cannot
 *  disagree. The section is the id's first word unless `rest` names another: an id stays when its item moves. */
export function pref(
  id: string,
  label: ItemText,
  cls: ItemClass,
  values: ItemValues,
  words: readonly MsgKey[],
  keys: keyof Settings | readonly (keyof Settings)[],
  rest: Rest = {},
): SettingsItem {
  const list = typeof keys === "string" ? [keys] : keys;
  return {
    id,
    section: sectionOf(id),
    label,
    holder: list.every(isDeviceLocalSetting) ? "browser" : list.some(isDeviceLocalSetting) ? "mixed" : "prefs",
    class: cls,
    values,
    file: "yes",
    effect: "now",
    words,
    keys: list,
    ...rest,
  };
}

/** An item held anywhere else. Not in a file unless it says so. */
export function held(
  holder: SettingsItem["holder"],
  id: string,
  label: ItemText,
  cls: ItemClass,
  values: ItemValues,
  words: readonly MsgKey[],
  rest: Rest & { page?: true } = {},
): SettingsItem {
  return { id, section: sectionOf(id), label, holder, class: cls, values, file: "no", effect: "now", words, ...rest };
}

export const SWITCH: ItemValues = { type: "switch" };
export const NONE: ItemValues = { type: "none" };
export const LIVE: ItemValues = { type: "live" };
export const LIST: ItemValues = { type: "list" };
export const TEXT: ItemValues = { type: "text" };
export const oneOf = (of: readonly (string | number)[]): ItemValues => ({ type: "choice", of });
export const range = (min: number, max: number, step: number): ItemValues => ({ type: "number", min, max, step });

type OrgRest = Partial<Pick<OrgItem, "under" | "view" | "needs" | "holds" | "adminOnly" | "ofMember" | "page">>;

/** Entries for one side of the organisation's settings. The id is `<scope>.<page>.<name>`: a page
 *  there can have the name of a personal one. */
export const orgItems =
  (scope: OrgItem["scope"], role: OrgItem["role"]) =>
  (name: string, label: ItemText, words: readonly MsgKey[], rest: OrgRest = {}): OrgItem => ({
    id: `${scope}.${name}`,
    section: sectionOf(name),
    scope,
    role,
    label,
    class: "member",
    file: "no",
    holds: "value",
    words,
    ...rest,
  });

/** A page that is read as a whole: a report, with nothing on it to set. */
export const reportPage = (scope: OrgItem["scope"], role: OrgItem["role"]) => {
  const item = orgItems(scope, role);
  return (section: string, label: MsgKey, words: readonly MsgKey[]): OrgItem => item(`${section}.page`, label, words, { holds: "area", page: true });
};
