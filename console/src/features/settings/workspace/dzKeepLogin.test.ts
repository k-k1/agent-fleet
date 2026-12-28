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
    expect(line).not.toMatch(/github|bitbucket|gitlab|gitea|forgejo|claude|codex/i);
  });
});
