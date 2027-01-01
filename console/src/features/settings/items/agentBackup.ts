// What of the list the Agent's own copies hold (ADR 0160 decision 7): the preferences and the
// instructions that an item allows in a file. internal/settingsbackup/items.json is made from this.
import { DEFAULTS, isDeviceLocalSetting } from "../../../lib/settings/prefs.ts";
import { SETTINGS_ITEMS } from "./index.ts";
import type { SettingsItem } from "./types.ts";

export interface BackupEntry {
  key: string;
  items: { id: string; class: string }[];
}

// An item with no value is an action (a reset), and does not decide what a key is.
const values = SETTINGS_ITEMS.filter((i) => i.values.type !== "none");

const entry = (key: string, items: readonly SettingsItem[]): BackupEntry => ({
  key,
  items: items.map((i) => ({ id: i.id, class: i.class })),
});

/** A preference is in a copy when every item that writes it is held there and may be in a file. */
export function backupPrefs(): BackupEntry[] {
  const byKey = new Map<string, SettingsItem[]>();
  for (const i of values) for (const k of i.keys ?? []) byKey.set(k, [...(byKey.get(k) ?? []), i]);
  return [...byKey]
    .filter(([, items]) => items.every((i) => i.holder === "prefs" && i.file === "yes"))
    .map(([k, items]) => entry(k, items))
    .sort((a, b) => a.key.localeCompare(b.key, "en"));
}

/** The fields of the instructions, each an item of its own (`instructions.<field>`). */
export function backupInstructions(): BackupEntry[] {
  return values
    .filter((i) => i.section === "instructions" && i.holder === "agent" && i.file === "yes")
    .map((i) => entry(i.id.slice("instructions.".length), [i]));
}

/** The synced preferences that are in no copy, by name: the only names a copy may write as left out,
 *  as any other key of the stored file is whatever somebody put there. */
export function leftOutPrefs(): string[] {
  const kept = new Set(backupPrefs().map((e) => e.key));
  return (Object.keys(DEFAULTS) as (keyof typeof DEFAULTS)[])
    .filter((k) => !kept.has(k) && !isDeviceLocalSetting(k))
    .sort((a, b) => a.localeCompare(b, "en"));
}
