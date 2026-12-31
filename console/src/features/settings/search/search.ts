// The search over the settings lists (ADR 0162 decision 3): the member's own, tenant settings and
// Admin. It reads catalogue text only: labels, page names and search words, in every language. No
// preference, no stored value and no request is behind a result.
import { tLocales, type MsgKey } from "../../../lib/i18n/index.ts";
import { DEPLOYMENT_ITEMS, DEPLOYMENT_SECTIONS } from "../items/deployment.ts";
import { SETTINGS_ITEMS, SETTINGS_SECTIONS } from "../items/index.ts";
import { TENANT_ITEMS, TENANT_SECTIONS } from "../items/tenant.ts";
import type { ItemText, OrgItem, SettingsItem, SettingsSection } from "../items/types.ts";
import { foldText, queryWords } from "./normalize.ts";

export type AnyItem = SettingsItem | OrgItem;
/** `section` is the page, and `scope` is set for one of tenant settings or Admin. */
export type SearchHit = { section: SettingsSection; scope?: OrgItem["scope"] } & ({ kind: "page" } | { kind: "item"; item: AnyItem });

export interface Offered {
  page: (section: SettingsSection, scope?: OrgItem["scope"]) => boolean;
  /** Whether a page that is there may be a result itself, not only its items. Absent = yes. */
  pageHit?: (section: SettingsSection, scope?: OrgItem["scope"]) => boolean;
  item: (item: AnyItem) => boolean;
}

interface Entry {
  hit: SearchHit;
  /** Its own name: the label, with the heading it sits under. */
  name: string;
  /** Its label alone, one per language, for a query that is exactly it. */
  own: readonly string[];
  /** Everything it can be found by. */
  all: string;
}

const texts = (x: ItemText | undefined): string[] => (x === undefined ? [] : typeof x === "string" ? tLocales(x) : [x.name]);
/** A line per text, so a word cannot match across two of them. */
const fold = (xs: readonly string[]) => foldText(xs.join("\n"));
/** A name or a query as compared for equality: folded, with single spaces. */
const asTyped = (s: string) => queryWords(s).join(" ");
const words = (keys: readonly MsgKey[]) => keys.flatMap((k) => tLocales(k));

const LISTS: { scope?: OrgItem["scope"]; sections: readonly SettingsSection[]; items: readonly AnyItem[] }[] = [
  { sections: SETTINGS_SECTIONS, items: SETTINGS_ITEMS },
  { scope: "tenant", sections: TENANT_SECTIONS, items: TENANT_ITEMS },
  { scope: "deployment", sections: DEPLOYMENT_SECTIONS, items: DEPLOYMENT_ITEMS },
];

// The catalogues do not change at run time.
let built: { pages: Entry[]; items: Entry[] } | null = null;

function entries(): { pages: Entry[]; items: Entry[] } {
  if (built) return built;
  const pages: Entry[] = [];
  const items: Entry[] = [];
  for (const { scope, sections, items: list } of LISTS) {
    for (const section of sections) {
      const at = { section, scope };
      const own = list.filter((i) => i.section === section.key);
      const pageName = texts(section.label);
      const pageWords = tLocales(section.words);
      // An item that stands for a whole page is found as that page, not beside it.
      const whole = words(own.filter((i) => i.page).flatMap((i) => i.words));
      pages.push({ hit: { kind: "page", ...at }, name: fold(pageName), own: pageName.map(asTyped), all: fold([...pageName, ...pageWords, ...whole]) });
      for (const item of own.filter((i) => !i.page)) {
        const name = [...texts(item.under), ...texts(item.label)];
        items.push({ hit: { kind: "item", item, ...at }, name: fold(name), own: texts(item.label).map(asTyped), all: fold([...name, ...words(item.words), ...pageName, ...pageWords]) });
      }
    }
  }
  return (built = { pages, items });
}

const every = (hay: string, qs: readonly string[]) => qs.every((q) => hay.includes(q));

/** The pages and items every word of the query is found in, among those `offered` has. A page or
 *  item whose own name is the query comes first, then a name that matches comes before a match by
 *  search words or page name; otherwise the member's own settings come first, and the order is the
 *  rail's. */
export function searchSettings(query: string, offered: Offered): SearchHit[] {
  const qs = queryWords(query);
  if (!qs.length) return [];
  const { pages, items } = entries();
  const typed = qs.join(" ");
  const rank: SearchHit[][] = [[], [], [], [], [], []];
  for (const e of pages) {
    if (!every(e.all, qs) || !offered.page(e.hit.section, e.hit.scope) || offered.pageHit?.(e.hit.section, e.hit.scope) === false) continue;
    rank[e.own.includes(typed) ? 0 : every(e.name, qs) ? 1 : 3].push(e.hit);
  }
  for (const e of items) {
    if (e.hit.kind !== "item" || !every(e.all, qs) || !offered.page(e.hit.section, e.hit.scope) || !offered.item(e.hit.item)) continue;
    rank[e.own.includes(typed) ? 0 : every(e.name, qs) ? 2 : qs.some((q) => e.name.includes(q)) ? 4 : 5].push(e.hit);
  }
  return rank.flat();
}
