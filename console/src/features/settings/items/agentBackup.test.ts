// workspace/agent/internal/settingsbackup/items.json, what the Agent writes into its copies of the
// settings (ADR 0160 decision 7). It is made from the lists here:
//   AF_UPDATE_BACKUP_ITEMS=1 npx vitest run --project=node src/features/settings/items/agentBackup.test.ts
import { existsSync, readFileSync, writeFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import { backupInstructions, backupPrefs, leftOutPrefs } from "./agentBackup.ts";

const FILE = new URL("../../../../../workspace/agent/internal/settingsbackup/items.json", import.meta.url);
const doc = () => JSON.stringify({ prefs: backupPrefs(), instructions: backupInstructions(), left_out: leftOutPrefs() }, null, 1) + "\n";

describe("the part of the list the Agent's backup uses", () => {
  it("is the one checked in", () => {
    if (process.env.AF_UPDATE_BACKUP_ITEMS === "1") writeFileSync(FILE, doc());
    const text = existsSync(FILE) ? readFileSync(FILE, "utf8") : "";
    expect(text === doc(), "items.json is out of date; run this test with AF_UPDATE_BACKUP_ITEMS=1").toBe(true);
  });

  it("has no learned data, history or setting of one browser", () => {
    const keys = backupPrefs().map((e) => e.key);
    for (const k of ["quickReplies", "quickRepliesPinned", "quickRepliesHidden", "launchHistory", "ssmHostUsage", "theme"])
      expect(keys).not.toContain(k);
    for (const k of ["agentLaunchDefaults", "hiddenModels", "ttsSpeed", "locale"]) expect(keys).toContain(k);
    expect(backupInstructions().map((e) => e.key)).toEqual(["enabled", "text", "targets"]);
  });
});
