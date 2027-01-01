import { describe, expect, it } from "vitest";
import { DEFAULTS } from "../../../lib/settings/prefs.ts";
import { restoreRules } from "../items/agentBackup.ts";
import { learnedPatch, planInstructions, planPrefs, restoreRequest } from "./restorePlan.ts";
import { parseBundle, parseCopy } from "./settingsBundle.ts";
import type { UserNotes } from "./backupApi.ts";

const defaults = DEFAULTS as unknown as Record<string, unknown>;
const plan = (file: Record<string, unknown>, stored: Record<string, unknown> = {}) =>
  planPrefs(file, stored, defaults, restoreRules());

describe("the differences of a file", () => {
  it("does not offer what the Agent would refuse", () => {
    const got = plan({
      assistantAutoPilot: true,
      hiddenModels: { claude: ["x"] },
      launchTemplates: { a: 1 },
      agentLaunchDefaults: { claude: { route: { route: "bedrock" } }, pi: { route: { route: "x", connection: "c" } } },
      notAKey: 1,
    });
    expect(got.rows).toEqual([]);
    expect(got.not.sort()).toEqual([
      "agentLaunchDefaults.claude.route",
      "agentLaunchDefaults.pi.route",
      "assistantAutoPilot",
      "hiddenModels.claude",
      "launchTemplates",
    ]);
  });

  it("sees no difference in a value equal to what an unset one reads as", () => {
    expect(plan({ termSize: defaults.termSize }).rows).toEqual([]);
  });

  it("sends a default model with its effort", () => {
    const got = plan({ agentLaunchDefaults: { codex: { model: "m", effort: "low" } } }, {});
    expect(got.rows).toHaveLength(1);
    expect(restoreRequest(got.rows, []).prefs.map((c) => c.path[2])).toEqual(["model", "effort"]);
  });

  it("compares instructions the way the Agent stores them", () => {
    const seen = { text: "a\nb\n", enabled: true, targets: [{ kind: "cursor", supported: false, on: false }] } as unknown as UserNotes;
    const got = planInstructions({ text: "a\r\nb", enabled: true, targets: { cursor: true } }, seen);
    expect(got).toEqual({ rows: [], not: ["instructions.targets.cursor"] });
  });

  it("keeps learned data apart", () => {
    expect(plan({ quickReplies: { a: { text: "a", count: 1, at: 1 } } })).toEqual({ rows: [], not: [] });
    expect(Object.keys(learnedPatch({ quickRepliesPinned: ["a"], termSize: 1 }, { quickRepliesPinned: [] }))).toEqual([
      "quickRepliesPinned",
    ]);
  });
});

describe("what a screen reads", () => {
  it("reads both versions of a download, and the parts of the newer one only in it", () => {
    const file = (version: number) =>
      JSON.stringify({ kind: "agent-fleet-settings", version, sections: { prefs: {}, workspace: { a: 1 } }, unread: ["instructions", "x"] });
    const one = parseBundle(file(1));
    const two = parseBundle(file(2));
    expect("bundle" in one && one.bundle.sections.workspace).toBeUndefined();
    expect("bundle" in two && two.bundle.sections.workspace).toEqual({ a: 1 });
    expect("bundle" in two && two.bundle.unread).toEqual(["instructions"]);
    expect(parseBundle(file(3))).toEqual({ error: "bad_version" });
  });

  it("reads a copy, and nothing of it that is no copy", () => {
    const got = parseCopy(JSON.stringify({ version: 1, at: "t", prefs: { a: 1 }, instructions: { enabled: false } }));
    expect("bundle" in got && got.bundle.sections).toEqual({ prefs: { a: 1 } });
    expect(parseCopy("{}")).toEqual({ error: "bad_kind" });
    expect(parseCopy("no")).toEqual({ error: "bad_json" });
  });
});
