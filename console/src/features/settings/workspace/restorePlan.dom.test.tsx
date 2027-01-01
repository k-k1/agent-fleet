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

  it("only adds learned data, and only entries of the right shape", () => {
    expect(plan({ quickReplies: { a: { text: "a", count: 1, at: 1 } } })).toEqual({ rows: [], not: [], invalid: [] });
    const mine = { text: "mine", count: 5, at: 2 };
    const got = learnedPatch(
      {
        quickReplies: { a: { text: "theirs", count: 1, at: 1 }, b: { text: "b", count: 1, at: 1 }, c: { text: 1 } },
        quickRepliesPinned: ["x", 2, "y"],
        launchHistory: { items: [{ repo: "r", text: "old", at: 1 }, { repo: "r", text: "new", at: 3 }, null] },
        termSize: 1,
      },
      { quickReplies: { a: mine }, quickRepliesPinned: ["y", "z"], launchHistory: { items: [{ repo: "r", text: "old", at: 2 }], at: 9 } },
    );
    expect(got.patch).toEqual({
      quickReplies: { a: mine, b: { text: "b", count: 1, at: 1 } },
      quickRepliesPinned: ["y", "z", "x"],
      launchHistory: { items: [{ repo: "r", text: "old", at: 2 }, { repo: "r", text: "new", at: 3 }], at: 9 },
    });
    expect([got.added, got.skipped]).toEqual([3, 3]);
  });

  it("adds no history the picker would drop, and keeps what is there", () => {
    const mine = [{ repo: "r", text: "m".repeat(2500), at: 1 }];
    const file = ["x".repeat(4000), "a".repeat(3000), "b".repeat(3000), "small"].map((text, i) => ({ repo: "r" + i, text, at: 1 }));
    const got = learnedPatch({ launchHistory: { items: file } }, { launchHistory: { items: mine } });
    const items = (got.patch.launchHistory as { items: { text: string }[] }).items;
    expect(items.map((i) => i.text[0])).toEqual(["m", "a", "s"]);
    expect([got.added, got.skipped]).toEqual([2, 2]);
  });

  it("offers no value whose parts the Agent would refuse", () => {
    const got = plan(
      {
        claudeCustomModels: ["ok", 3],
        ttsVoicePool: { a: { speed: 9 } },
        agentLaunchDefaults: { claude: { model: "opus", effort: "Very High!", route: { route: "bedrock-deployment" } }, codex: { route: { route: " bedrock " } } },
      },
    );
    expect(got.rows.map((r) => r.key)).toEqual(["agentLaunchDefaults.claude.route"]);
    expect(got.not).toEqual(["agentLaunchDefaults.codex.route"]);
    expect(got.invalid.sort()).toEqual(["agentLaunchDefaults.claude.effort", "claudeCustomModels", "ttsVoicePool"]);
  });

  it("reads a padded route as the Agent does, and sends it trimmed", () => {
    const got = plan({ agentLaunchDefaults: { claude: { route: { route: "\u0085bedrock-deployment " } } } });
    expect(got.rows.map((r) => r.change.now)).toEqual([{ route: "bedrock-deployment" }]);
  });

  it("sends the file's own instructions, and offers none over the Agent's limit", () => {
    const seen = { text: "mine\n", enabled: true, targets: [] } as unknown as UserNotes;
    const file = (text: string) => planInstructions({ text, targets: {} }, seen);
    expect(file(" \n").rows.map((r) => r.now)).toEqual([" \n"]);
    expect(file(" ".repeat(9000))).toEqual({ rows: [], not: ["instructions.text"] });
  });

  it("names a place below a setting that it has no rule for", () => {
    expect(plan({ agentLaunchDefaults: { claude: { nope: 1 } } }).not).toEqual(["agentLaunchDefaults.claude.nope"]);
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

  it("offers no instructions field a file does not state properly", () => {
    const parsed = parseBundle(
      JSON.stringify({ kind: "agent-fleet-settings", version: 2, sections: { instructions: { text: 3 } } }),
    );
    if (!("bundle" in parsed)) throw new Error("not read");
    const seen = { text: "mine\n", enabled: false, targets: [] } as unknown as UserNotes;
    expect(planInstructions(parsed.bundle.sections.instructions!, seen).rows).toEqual([]);
    expect(parsed.bundle.bad).toEqual(["instructions.text", "instructions.enabled", "instructions.targets"]);
  });

  it("keeps a copy's switches when the scan left its text out", () => {
    const got = parseCopy(
      JSON.stringify({ version: 1, prefs: {}, instructions: { enabled: false, targets: {} }, left_out: ["secret_scan:instructions.text", "mcp"] }),
    );
    expect("bundle" in got && got.bundle.sections.instructions).toEqual({ enabled: false, targets: {} });
    expect("bundle" in got && [got.bundle.redacted, got.bundle.bad]).toEqual([["instructions.text"], undefined]);
  });

  it("reads a copy, and nothing of it that is no copy", () => {
    const got = parseCopy(JSON.stringify({ version: 1, at: "t", prefs: { a: 1 }, instructions: { enabled: false } }));
    expect("bundle" in got && got.bundle.sections).toEqual({ prefs: { a: 1 }, instructions: { enabled: false, targets: {} } });
    expect(parseCopy("{}")).toEqual({ error: "bad_kind" });
    expect(parseCopy("no")).toEqual({ error: "bad_json" });
  });
});
