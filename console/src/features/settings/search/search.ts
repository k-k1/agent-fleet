// The search over the settings list (ADR 0162 decision 3). It reads catalogue text only: labels,
// page names and search words, in every language. No preference, no stored value and no request is
// behind a result.
import { tLocales, type MsgKey } from "../../../lib/i18n/index.ts";
import { SETTINGS_ITEMS, SETTINGS_SECTIONS } from "../items/index.ts";
import type { ItemText, SettingsItem, SettingsSection } from "../items/types.ts";
import { foldText, queryWords } from "./normalize.ts";

export type SearchHit = { kind: "page"; section: SettingsSection } | { kind: "item"; item: SettingsItem };

export interface Offered {
  section: (key: string) => boolean;
  item: (item: SettingsItem) => boolean;
}

interface Entry {
  hit: SearchHit;
  /** Its own name: the label, with the heading it sits under. */
  name: string;
  /** Everything it can be found by. */
  all: string;
}

const texts = (x: ItemText | undefined): string[] => (x === undefined ? [] : typeof x === "string" ? tLocales(x) : [x.name]);
/** A line per text, so a word cannot match across two of them. */
const fold = (xs: readonly string[]) => foldText(xs.join("\n"));
const words = (keys: readonly MsgKey[]) => keys.flatMap((k) => tLocales(k));

// The catalogues do not change at run time.
let built: { pages: Entry[]; items: Entry[] } | null = null;

function entries(): { pages: Entry[]; items: Entry[] } {
  if (built) return built;
  const sections = new Map(SETTINGS_SECTIONS.map((s) => [s.key, s]));
  // An item that stands for a whole page is found as that page, not beside it.
  const pageWords = (key: string) => words(SETTINGS_ITEMS.filter((i) => i.page && i.section === key).flatMap((i) => i.words));
  const pages = SETTINGS_SECTIONS.map((section): Entry => {
    const name = tLocales(section.label);
    return { hit: { kind: "page", section }, name: fold(name), all: fold([...name, ...tLocales(section.words), ...pageWords(section.key)]) };
  });
  const items = SETTINGS_ITEMS.filter((i) => !i.page).map((item): Entry => {
    const section = sections.get(item.section)!;
    const name = [...texts(item.under), ...texts(item.label)];
    return { hit: { kind: "item", item }, name: fold(name), all: fold([...name, ...words(item.words), ...tLocales(section.label), ...tLocales(section.words)]) };
  });
  return (built = { pages, items });
}

const every = (hay: string, qs: readonly string[]) => qs.every((q) => hay.includes(q));

/** The pages and items every word of the query is found in, among those `offered` has. A name that
 *  matches comes before a match by search words or page name; otherwise the order is the rail's. */
export function searchSettings(query: string, offered: Offered): SearchHit[] {
  const qs = queryWords(query);
  if (!qs.length) return [];
  const { pages, items } = entries();
  const rank: SearchHit[][] = [[], [], [], [], []];
  for (const e of pages) {
    const hit = e.hit as Extract<SearchHit, { kind: "page" }>;
    if (!every(e.all, qs) || !offered.section(hit.section.key)) continue;
    rank[every(e.name, qs) ? 0 : 2].push(hit);
  }
  for (const e of items) {
    const { item } = e.hit as Extract<SearchHit, { kind: "item" }>;
    if (!every(e.all, qs) || !offered.section(item.section) || !offered.item(item)) continue;
    rank[every(e.name, qs) ? 1 : qs.some((q) => e.name.includes(q)) ? 3 : 4].push(e.hit);
  }
  return rank.flat();
}
