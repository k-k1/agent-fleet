import type { MsgKey } from "../../../lib/i18n/index.ts";
import type { ItemText, SettingsItem } from "./types.ts";

type Tr = (key: MsgKey) => string;

export const itemText = (tr: Tr, x: ItemText): string => (typeof x === "string" ? tr(x) : x.name);

/** The name of a setting away from its page: with the heading it sits under, where it has one. */
export const itemTitle = (tr: Tr, i: Pick<SettingsItem, "label" | "under">): string =>
  i.under ? `${itemText(tr, i.under)}: ${itemText(tr, i.label)}` : itemText(tr, i.label);
