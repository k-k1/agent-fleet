// Opening Settings at one item (ADR 0160 decision 6, ADR 0162 decision 2). A link only opens: it
// carries no value, and nothing on the way may save a setting. It gives no access either: the Control
// Plane answers a page as it does without a link.
import { FORMER_CREDENTIALS } from "../agents/agentPages.ts";
import { isFormerConnectPage } from "../connect/connectPages.ts";
import { useSettingsUI } from "../store.ts";
import { DEPLOYMENT_ITEMS, DEPLOYMENT_SECTIONS } from "./deployment.ts";
import { SETTINGS_ITEMS, SETTINGS_SECTIONS } from "./index.ts";
import { TENANT_ITEMS, TENANT_SECTIONS } from "./tenant.ts";
import type { OrgItem, SettingsItem } from "./types.ts";

export const settingsItemOf = (id: string): SettingsItem | undefined => SETTINGS_ITEMS.find((i) => i.id === id);

const ORG_SECTIONS = { tenant: TENANT_SECTIONS, deployment: DEPLOYMENT_SECTIONS };

/** The address of a page of a tenant or of the deployment as a whole: `tenant.network`. */
export const orgPageId = (scope: OrgItem["scope"], section: string): string => `${scope}.${section}`;

const orgPages = (scope: OrgItem["scope"], role: OrgItem["role"]): OrgItem[] =>
  ORG_SECTIONS[scope].map((s) => ({
    id: orgPageId(scope, s.key), section: s.key, scope, role, label: s.label, words: [s.words], class: "member", file: "no", holds: "area", page: true,
  }));
const ORG_ENTRIES = new Map(
  [...TENANT_ITEMS, ...DEPLOYMENT_ITEMS, ...orgPages("tenant", "tenant_admin"), ...orgPages("deployment", "super_admin")].map((i) => [i.id, i]),
);

/** The entry an id names, or the page as a whole. */
export const orgItemOf = (id: string): OrgItem | undefined => ORG_ENTRIES.get(id);

/** Opens the page of the item and asks for the item on it. An id that is not in the list opens the
 *  page it names, if any, and the screen says that the setting is unknown. `tenant` is the slug of the
 *  tenant whose settings to open; without one a tenant's item opens in the one last used. */
export function openSettingsItem(id: string, tenant = ""): void {
  const [first, second] = id.split(".");
  const ui = useSettingsUI.getState();
  if (first === "tenant" || first === "deployment") {
    const item = orgItemOf(id);
    ui.openOrgItem({
      id,
      scope: first,
      area: first === "deployment" || item?.adminOnly ? "deployment" : "tenant",
      section: ORG_SECTIONS[first].find((s) => s.key === (item?.section ?? second))?.key ?? "",
      view: item?.view,
      slug: first === "tenant" ? tenant : "",
    });
    return;
  }
  const item = settingsItemOf(id);
  // The store knows where the page that is gone leads.
  const page = item?.section ?? (first === FORMER_CREDENTIALS || isFormerConnectPage(first) ? first : SETTINGS_SECTIONS.find((s) => s.key === first)?.key);
  ui.openSettings(page && item?.view ? `${page}:${item.view}` : page, { item: id });
}
