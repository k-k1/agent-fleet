// What of the list the Agent's own copies hold (ADR 0160 decision 7): the preferences and the
// instructions that an item allows in a file. internal/settingsbackup/items.json is made from this.
import { DEFAULTS, isDeviceLocalSetting } from "../../../lib/settings/prefs.ts";
import { TTS_SPEEDS } from "../../../lib/settings/options.ts";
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

/** One place a restore may write (ADR 0160 decisions 2 and 9): the Agent refuses every other. */
export interface RestoreRule {
  /** The preference, and below it the part one item stands for. */
  path: string[];
  id: string;
  class: string;
  values: { type: string; of?: readonly (string | number)[]; min?: number; max?: number; step?: number };
  /** The kind of JSON value a whole preference holds, from its default. */
  json?: string;
  /** Never restored from a file. */
  never?: true;
}

// Never from a file: skipping permission prompts and the Assistant's own approvals. Its sources,
// extracts, unasked messages and pause are not preferences, so no rule reaches them.
// Hidden models are left out too: hiding one moves saved choices elsewhere, which one change of
// this list would not carry.
const never = (id: string) => id.endsWith(".permission-prompts") || id === "assistant.auto-pilot" || id.endsWith(".hidden-models");

const LAUNCH_FIELD: Record<string, string> = {
  route: "route",
  model: "model",
  effort: "effort",
  "start-mode": "startMode",
  "permission-prompts": "skipPermissions",
};

// The preferences that hold one value per agent, feature or row, and which of them an item stands
// for. Without this a restore of one item would have to write its neighbours too.
const BELOW: Record<string, (id: string[]) => string[]> = {
  agentLaunchDefaults: ([, kind, field]) => [kind, LAUNCH_FIELD[field]],
  agentEnabled: ([, kind]) => [kind],
  hiddenModels: ([, kind]) => [kind],
  expandThinking: ([, kind]) => [kind],
  assistantModels: ([, , kind]) => [kind],
  aiShortModels: ([, , kind]) => [kind],
  aiProseModels: ([, , kind]) => [kind],
  aiFeatureAgents: (id) => [id.slice(1, -1).join(".")],
  aiFeatureModels: (id) => [id.slice(1, -1).join(".")],
  notifyUnread: ([, row]) => [row],
};

const kindOf = (v: unknown) => (Array.isArray(v) ? "array" : typeof v);

export function restoreRules(): RestoreRule[] {
  const rules: RestoreRule[] = [];
  // Only what the copy made before a restore holds: a value that cannot be kept is not replaced.
  // Learned data and preferences no item names are therefore not restored.
  const kept = new Set(backupPrefs().map((e) => e.key));
  for (const i of values) {
    for (const key of i.keys ?? []) {
      if (!kept.has(key)) continue;
      const path = [key, ...(BELOW[key]?.(i.id.split(".")) ?? [])];
      const v = i.values;
      rules.push({
        path,
        id: i.id,
        class: i.class,
        values: {
          type: v.type,
          ...((v.type === "choice" || v.type === "order") && v.of && { of: v.of }),
          // A character's own speed is picked from the same ones as the shared speed.
          ...(key === "ttsVoicePool" && { of: TTS_SPEEDS.map(([n]) => n) }),
          ...(v.type === "number" && { min: v.min, max: v.max, step: v.step }),
        },
        ...(path.length === 1 && { json: kindOf(DEFAULTS[key as keyof typeof DEFAULTS]) }),
        ...(never(i.id) && { never: true as const }),
      });
    }
  }
  return rules.sort((a, b) => a.path.join("\0").localeCompare(b.path.join("\0"), "en") || a.id.localeCompare(b.id, "en"));
}
