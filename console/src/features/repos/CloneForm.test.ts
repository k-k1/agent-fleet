import { describe, expect, it } from "vitest";
import { en } from "../../lib/i18n/locales/en.ts";
import { ja } from "../../lib/i18n/locales/ja.ts";

// The picker's tabs include every connected GitLab / Gitea / Forgejo server and the
// built-in Git, so a help line that lists hosts is wrong as soon as it leaves one out.
describe("rp.source_help_picker", () => {
  it.each([
    ["en", en],
    ["ja", ja],
  ])("names no Git host in %s", (_, catalog) => {
    const line = catalog["rp.source_help_picker"];
    expect(line).not.toBe("");
    expect(line).not.toMatch(/github|bitbucket|gitlab|gitea|forgejo/i);
  });
});
