// Links to a registered setting in what an assistant wrote (ADR 0160 decision 6):
// `[any text](?settings=<id>)`, for a tenant's setting also with `&tenant=<slug>`. Pressed, Settings
// opens in place. The link only opens, so an assistant can point at a setting it may not change.
import { t } from "../../../lib/i18n/index.ts";
import { openSettingsItem, orgItemOf, settingsItemOf } from "../../settings/items/link.ts";
import { parseSettingsLink } from "../../settings/items/linkUrl.ts";
import { itemTitle } from "../../settings/items/title.ts";

function settingsLinkOf(href: string): { id: string; tenant: string } | null {
  try {
    const url = new URL(href, `${location.origin}/`);
    return url.origin === location.origin && url.pathname === "/" ? parseSettingsLink(url.search) : null;
  } catch {
    return null;
  }
}

/** Runs before wireLinks, which would take the address for a file of the repository. */
export function wireSettingsLinks(root: HTMLElement): void {
  root.querySelectorAll<HTMLAnchorElement>("a[href]").forEach((a) => {
    const link = settingsLinkOf(a.getAttribute("href") ?? "");
    if (!link) return;
    const item = settingsItemOf(link.id) ?? orgItemOf(link.id);
    if (!item) {
      a.replaceWith(...a.childNodes);
      return;
    }
    const to = document.createElement("a");
    to.className = "md-ref-link md-settings-link";
    // The name comes from the list, not from the text: a link cannot be passed off as another's.
    to.textContent = itemTitle(t, item);
    to.setAttribute("role", "link");
    to.tabIndex = 0;
    const open = (e: Event) => {
      e.preventDefault();
      openSettingsItem(link.id, link.tenant);
    };
    to.addEventListener("click", open);
    to.addEventListener("keydown", (e) => {
      if (e.key === "Enter" || e.key === " ") open(e);
    });
    a.replaceWith(to);
  });
}
