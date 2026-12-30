// The shape of one entry of the settings list (ADR 0160 decision 1, ADR 0162). An entry is what the
// member operates, not a storage key: one key may hold several (an agent's default model and its
// permission prompts), and one may stand for a whole form or page.
import type { MsgKey } from "../../../lib/i18n/index.ts";
import type { Settings } from "../../../lib/settings/prefs.ts";

/** A catalogue key, or a name that is the same in every language ("GitHub"). */
export type ItemText = MsgKey | { name: string };

/** Who holds the value. Only "prefs" (ui-prefs.json) can be proposed by the Assistant. */
export type ItemHolder =
  | "prefs"
  /** Another store of the Agent: the instructions, MCP servers, sign-ins, memory. */
  | "agent"
  /** A CLI's own settings file. */
  | "cli"
  | "control-plane"
  /** This browser only. */
  | "browser"
  /** An action on entries with different holders; see each entry in `resets`. */
  | "mixed";

/** Who may change it (ADR 0160 decision 2). "member" is anything that loosens a permission, sends
 *  data out or destroys it, also indirectly; when in doubt, "member". */
export type ItemClass = "ordinary" | "careful" | "member";

export type ItemValues =
  | { type: "switch" }
  | { type: "choice"; of: readonly (string | number)[] }
  | { type: "number"; min: number; max: number; step: number }
  /** The same members in another order. */
  | { type: "order"; of?: readonly string[] }
  /** A model, route or version out of a live catalogue; not known here. */
  | { type: "live" }
  | { type: "text" }
  /** Entries the member adds and removes (hidden models, key assignments). */
  | { type: "list" }
  /** Not a value: a form, an action or a report. */
  | { type: "none" };

/** Whether it may be written to the file a member downloads (ADR 0160 decision 8), which carries what
 *  the browser and the Control Plane hold too. The copy the Agent makes by itself has only what the
 *  Agent holds, so it also goes by the holder. "apart" is a part of its own, not ticked: text the member
 *  once sent. */
export type ItemFile = "yes" | "no" | "apart";

export type ItemEffect =
  | "now"
  /** Sessions created or started after the change; a running one keeps the old value. */
  | "new-session"
  | "workspace-start";

export interface SettingsItem {
  /** Stable: links and stored history use it, so it stays when the item moves to another page. */
  id: string;
  /** The page it is on: a key of the settings rail. */
  section: string;
  label: ItemText;
  /** The heading or card it sits under, where the label alone does not name it ("Font"). */
  under?: ItemText;
  holder: ItemHolder;
  class: ItemClass;
  values: ItemValues;
  file: ItemFile;
  effect: ItemEffect;
  /** Catalogue keys of comma-separated search words, former names included. */
  words: readonly MsgKey[];
  /** The preferences it writes. */
  keys?: readonly (keyof Settings)[];
  /** Items its change also resets; they are part of the change and of its undo. */
  resets?: readonly string[];
  /** The view it is on, where the page has several (parts/viewNav.tsx). */
  view?: string;
  /** The item that decides whether this one is drawn. A link here says so when it is not. */
  needs?: string;
  /** What the deployment has to have for it. Only its page knows: `data-settings-without` names it
   *  there when it is not available, and `data-settings-checking` until that is known, while the page
   *  may show the item and take it away again. */
  requires?: "VOICEVOX";
  /** The page as a whole: nothing on it is a setting, so it has no element of its own. */
  page?: true;
}

export interface SettingsSection {
  key: string;
  label: MsgKey;
  /** As SettingsItem.words; they count for every item on the page. */
  words: MsgKey;
}

/** An entry for tenant settings or Admin (ADR 0162 decision 2). It is there for links and the search
 *  only, so it carries what those need and no value, and it is kept in lists of its own: what
 *  proposes, backs up, exports or restores a setting reads SETTINGS_ITEMS and never meets one. */
export interface OrgItem extends Pick<SettingsItem, "id" | "section" | "label" | "under" | "words" | "view" | "page"> {
  scope: "tenant" | "deployment";
  class: "member";
  file: "no";
  /** Who sees it on the page. A tenant administrator can see one that only the deployment
   *  administrator changes. The Control Plane decides what is allowed; this never does. */
  role: "tenant_admin" | "super_admin";
  /** What stands behind it: one setting, one setting edited with several controls, or a form,
   *  table or action. */
  holds: "value" | "list" | "area";
  /** Drawn only where Admin shows a tenant, not in tenant settings. */
  adminOnly?: true;
  /** On the detail page of one member, whom a link cannot name. */
  ofMember?: true;
}
