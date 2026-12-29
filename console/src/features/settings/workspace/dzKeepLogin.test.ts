import { describe, expect, it } from "vitest";
import { en } from "../../../lib/i18n/locales/en.ts";
import { ja } from "../../../lib/i18n/locales/ja.ts";

// What a wipe keeps grows with every Git host and agent CLI that gets a login, so a line
// that names some of them reads as if the rest were lost.
describe("env.dz_keep_login", () => {
  it.each([
    ["en", en],
    ["ja", ja],
  ])("names no service in %s", (_, catalog) => {
    const line = catalog["env.dz_keep_login"];
    expect(line).not.toBe("");
    expect(line).not.toMatch(/github|bitbucket|gitlab|gitea|forgejo|claude|codex|aws|google|agy|grok|kiro|opencode/i);
  });
});
