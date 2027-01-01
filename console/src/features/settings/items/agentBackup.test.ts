// workspace/agent/internal/settingsbackup/items.json, what the Agent writes into its copies of the
// settings (ADR 0160 decision 7). It is made from the lists here:
//   AF_UPDATE_BACKUP_ITEMS=1 npx vitest run --project=node src/features/settings/items/agentBackup.test.ts
import { existsSync, readFileSync, writeFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import { backupInstructions, backupPrefs, leftOutPrefs, restoreRules } from "./agentBackup.ts";

const FILE = new URL("../../../../../workspace/agent/internal/settingsbackup/items.json", import.meta.url);
const doc = () => {
  const json = JSON.stringify({ prefs: backupPrefs(), instructions: backupInstructions(), left_out: leftOutPrefs() }, null, 1);
  // One rule to a line: indented, they were most of the file.
  const rules = restoreRules().map((r) => JSON.stringify(r)).join(",\n  ");
  return `${json.slice(0, -2)},\n "restore": [\n  ${rules}\n ]\n}\n`;
};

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

  it("lets a restore write one item's place only, and never the permission prompts or the approvals", () => {
    const rules = restoreRules();
    const never = rules.filter((r) => r.never).map((r) => r.id);
    expect(never).toContain("assistant.auto-pilot");
    expect(never).toContain("agents.claude.permission-prompts");
    expect(never).toContain("agents.claude.hidden-models");
    // The Agent refuses an order whose names it does not have.
    expect(rules.filter((r) => r.values.type === "order" && !r.values.of?.length)).toEqual([]);
    // Nothing the copy before a restore does not hold.
    const kept = backupPrefs().map((e) => e.key);
    expect(rules.filter((r) => !kept.includes(r.path[0]))).toEqual([]);
    expect(rules.filter((r) => r.path[0] === "agentLaunchDefaults" && r.path.length !== 3)).toEqual([]);
    expect(rules.filter((r) => r.path.some((p) => !p))).toEqual([]);
    expect(rules.find((r) => r.id === "agents.codex.model")!.path).toEqual(["agentLaunchDefaults", "codex", "model"]);
    // One place, one item; the two items of the opencode catalogue are the same switch.
    const places = rules.map((r) => r.path.join("."));
    expect(places.filter((p, i) => places.indexOf(p) !== i)).toEqual(["opencodeCatalog"]);
  });
});
