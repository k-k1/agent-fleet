// Says that a change was not saved because another tab or device had changed the same setting first.
// The screen already shows that value; without this a switch would just jump back. A toast and not a
// line of the dialog: settings are also changed from the sidebar, a menu or a key.
import { t } from "../../lib/i18n/index.ts";
import { subscribePrefsConflict, type Settings } from "../../lib/settings.ts";
import { toast } from "../../ui/toast.ts";
import { isAgentPage } from "./agents/agentPages.ts";

const NAMED = 3;

export function wirePrefsConflictToast(): () => void {
  return subscribePrefsConflict((keys) => void tell(keys));
}

async function tell(keys: (keyof Settings)[]): Promise<void> {
  const names = await namesOf(keys);
  const rest = names.length - NAMED;
  const shown = names.slice(0, NAMED).join(", ");
  toast(t("set.prefs_conflict", { names: rest > 0 ? t("set.prefs_conflict_more", { names: shown, n: rest }) : shown }), { kind: "warn" });
}

// The list of settings is only needed here once a conflict happens, so it stays out of the first load.
async function namesOf(keys: (keyof Settings)[]): Promise<string[]> {
  const other = t("set.prefs_conflict_other");
  try {
    const [{ SETTINGS_ITEMS, SETTINGS_SECTIONS }, { itemText, itemTitle }] = await Promise.all([import("./items/index.ts"), import("./items/title.ts")]);
    const name = (k: keyof Settings): string => {
      const items = SETTINGS_ITEMS.filter((i) => i.keys?.includes(k));
      if (!items.length) return other;
      // One key behind several settings: the page is all that is known, and behind the same setting of
      // several agents (their launch defaults) only that it is the agents'.
      if (items.some((i) => i.section !== items[0].section) && items.every((i) => i.section === "agents" || isAgentPage(i.section))) return t("set.scope_agents");
      const page = SETTINGS_SECTIONS.find((s) => s.key === items[0].section);
      return items.length > 1 && page ? itemText(t, page.label) : itemTitle(t, items[0]);
    };
    return [...new Set(keys.map(name))];
  } catch {
    return [other];
  }
}
