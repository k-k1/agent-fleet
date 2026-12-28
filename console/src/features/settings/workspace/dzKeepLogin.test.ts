import { describe, expect, it } from "vitest";
import { en } from "../../../lib/i18n/locales/en.ts";
import { ja } from "../../../lib/i18n/locales/ja.ts";

// What a wipe keeps grows with every Git host and agent CLI that gets a login, so a line
// that names some of them reads as if the rest were lost.
describe.each(["env.dz_keep_login", "env.dz_keep_login_clean"] as const)("%s", (key) => {
  it.each([
    ["en", en],
    ["ja", ja],
  ])("names no service in %s", (_, catalog) => {
    const line = catalog[key];
    expect(line).not.toBe("");
    expect(line).not.toMatch(/github|bitbucket|gitlab|gitea|forgejo|claude|codex|aws|google|agy|grok|kiro|opencode/i);
  });
});

// The warning is the one place that names logins: the ones a clean home deletes.
describe("env.dz_lose_signins", () => {
  it.each([
    ["en", en],
    ["ja", ja],
  ])("names the deleted sign-ins in %s", (_, catalog) => {
    for (const name of ["AWS", "Google Cloud", "agy", "Grok", "Kiro", "opencode"]) {
      expect(catalog["env.dz_lose_signins"]).toContain(name);
    }
  });
});
