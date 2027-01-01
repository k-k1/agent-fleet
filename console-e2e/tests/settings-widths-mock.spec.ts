// The settings rows at the widths between a phone and a desktop (#7603), in the real build
// (console/dist): a label next to a wide control keeps a readable width, and a table or a chart
// stays inside the page. Needs neither CP nor Docker.
//
// console/scripts/settings-widths/check.mjs does the measuring, on the screenshot stub with many
// choices in the segmented controls. This runs it over the pages that broke; by hand it covers
// every settings page. jsdom has no layout, so the vitest side can only hold the rule text
// (console/src/features/settings/parts/rowWidthCss.test.ts).
import { spawnSync } from "node:child_process";
import path from "node:path";
import { test, expect } from "@playwright/test";

const check = path.resolve(__dirname, "../../console/scripts/settings-widths/check.mjs");

for (const locale of ["ja", "en"]) {
  test(`settings keep their labels readable from 390 to 1280 px (${locale})`, () => {
    const run = spawnSync(process.execPath, [check, "--locale", locale, "--only", "codex,muse,env,subscription"], {
      encoding: "utf8",
      timeout: 110_000,
      env: {
        ...process.env,
        CHROMIUM: process.env.E2E_CHROMIUM_PATH || process.env.CHROMIUM || "",
        // The CI runner cannot create Chromium's sandbox, as for pdf:check in ci.yml. Anywhere else it stays on.
        ...(process.env.CI ? { SHOTS_NO_SANDBOX: "1" } : {}),
      },
    });
    const said = `${run.stdout}\n${run.stderr}`;
    expect(run.status, said).toBe(0);
    // A key that no longer exists is skipped by --only, and a run that measured nothing is green.
    for (const page of ["agents/codex", "agents/muse", "me/env", "reports/subscription"]) expect(said).toContain(`${page} at 585`);
  });
}
