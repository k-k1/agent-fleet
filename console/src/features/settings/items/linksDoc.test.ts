// workspace/agent/knowledge/settings-links.md, the list the guide assistant looks up a setting in
// before it links to it (ADR 0160 decision 6, ADR 0162 decision 2). It is made from the lists here:
//   AF_UPDATE_SETTINGS_LINKS=1 npx vitest run --project=node src/features/settings/items/linksDoc.test.ts
// It is for links alone and says so. What the Assistant may propose never comes from this file.
import { existsSync, readFileSync, writeFileSync } from "node:fs";
import { expect, it } from "vitest";
import { tLocales } from "../../../lib/i18n/index.ts";
import { DEPLOYMENT_ITEMS, DEPLOYMENT_SECTIONS } from "./deployment.ts";
import { SETTINGS_ITEMS, SETTINGS_SECTIONS } from "./index.ts";
import { orgItemOf, settingsItemOf } from "./link.ts";
import { TENANT_ITEMS, TENANT_SECTIONS } from "./tenant.ts";
import type { ItemText, OrgItem, SettingsItem, SettingsSection } from "./types.ts";

const FILE = new URL("../../../../../workspace/agent/knowledge/settings-links.md", import.meta.url);

const HEAD = `# Settings a link can open

Made from the Console's list of settings; do not edit by hand.

In an answer in the Console, \`[name](?settings=<id>)\` becomes a link that opens the setting. Only the
ids below work, and the Console writes the name itself, in the reader's language. The link only opens:
it changes nothing, and it gives no access to a setting the reader's role does not have.

A setting is changed by the reader, on its page. Never offer to change one, and never say that you did.
`;

const both = (x: ItemText) => (typeof x === "string" ? tLocales(x).join(" / ") : x.name);
const line = (i: SettingsItem | OrgItem) =>
  `- \`${i.id}\` ${i.under ? `${both(i.under)}: ` : ""}${both(i.label)}${"role" in i && i.role === "super_admin" && i.scope === "tenant" ? " (deployment administrators only)" : ""}`;
const part = (title: string, sections: readonly SettingsSection[], items: readonly (SettingsItem | OrgItem)[]) =>
  [
    `## ${title}`,
    ...sections.map((s) => [`### ${tLocales(s.label).join(" / ")}`, items.filter((i) => i.section === s.key).map(line).join("\n")].join("\n\n")),
  ].join("\n\n");

const doc = () =>
  [
    HEAD.trimEnd(),
    part("Personal settings (every member)", SETTINGS_SECTIONS, SETTINGS_ITEMS),
    part("Tenant settings (tenant and deployment administrators)", TENANT_SECTIONS, TENANT_ITEMS),
    part("Admin (deployment administrators only)", DEPLOYMENT_SECTIONS, DEPLOYMENT_ITEMS),
  ].join("\n\n") + "\n";

it("the guide assistant's list of settings is the present one", () => {
  if (process.env.AF_UPDATE_SETTINGS_LINKS === "1") writeFileSync(FILE, doc());
  const text = existsSync(FILE) ? readFileSync(FILE, "utf8") : "";
  expect(text === doc(), "settings-links.md is out of date; run this test with AF_UPDATE_SETTINGS_LINKS=1").toBe(true);
  const ids = [...text.matchAll(/^- `([^`]+)`/gm)].map((m) => m[1]);
  expect(ids).toHaveLength(SETTINGS_ITEMS.length + TENANT_ITEMS.length + DEPLOYMENT_ITEMS.length);
  expect(ids.filter((id) => !settingsItemOf(id) && !orgItemOf(id))).toEqual([]);
});
