import { useEffect, useState, type RefObject } from "react";
import { useWorkspaceStore } from "../../../core/store/workspace.ts";
import { getSettings, subscribe } from "../../../lib/settings.ts";
import { isAgentPage, isCatalogPage } from "../agents/agentPages.ts";
import { AGENT_SECTIONS } from "../items/agents.ts";
import { orgItemOf, settingsItemOf } from "../items/link.ts";
import type { ItemText, OrgItem, SettingsItem } from "../items/types.ts";
import { useSettingsUI, type OrgItemAsk } from "../store.ts";
import { flashSettingsItem } from "./useSettingsTarget.ts";

/** How long a page may take to draw the item before the screen says that it is not there. */
const MISSING_MS = 3000;
/** How long the item is kept in view after it was found: what is above it may still be loading. */
const SETTLE_MS = 1500;
/** How long the link then waits for a page that is still checking whether it can offer the item. The
 *  check has no time limit of its own. An answer after this changes the page as it does without a
 *  link: an item that goes then goes without a reason. */
const CHECKING_MS = 10000;

/** Why the item a link asked for is not on the page. `of` names what it depends on. */
export interface LinkMiss {
  item?: Pick<SettingsItem, "label" | "under" | "requires">;
  why:
    | "unknown" | "page" | "unread" | "without" | "needs" | "stopped" | "agent" | "other"
    /** Of a tenant's or the deployment's pages. */
    | "tenant" | "grant" | "role" | "member";
  of?: ItemText;
}

/** Whether there is a page to look on: false = this deployment has none, null = not known yet,
 *  "unread" = that could not be read, "grant" = the tenant was not given it. */
export type PageOffer = boolean | null | "unread" | "grant";

const drawn = (root: HTMLElement, id: string) =>
  [...root.querySelectorAll<HTMLElement>("[data-settings-item]")].find((e) => e.dataset.settingsItem === id);

/** A switch that is on already is not what keeps the item away. */
const isOn = (i: SettingsItem) => i.holder === "prefs" && i.values.type === "switch" && !!i.keys?.every((k) => getSettings()[k] === true);

function reasonFor(item: SettingsItem, root: HTMLElement): LinkMiss {
  if (item.requires && root.querySelector(`[data-settings-without="${item.requires}"]`)) return { item, why: "without" };
  // The nearest item it depends on that is on the page: that is the one the member can change.
  let near = item.needs ? settingsItemOf(item.needs) : undefined;
  while (near && !drawn(root, near.id)) near = near.needs ? settingsItemOf(near.needs) : undefined;
  if (near && !isOn(near)) return { item, why: "needs", of: near.label };
  const running = useWorkspaceStore.getState().state === "running";
  // What the Agent or a CLI holds, and what is chosen from a live catalogue, comes from the workspace.
  const fromWorkspace =
    item.holder === "agent" || item.holder === "cli" || isCatalogPage(item.section) || (item.holder === "prefs" && item.values.type === "live");
  if (!running && fromWorkspace) return { item, why: "stopped" };
  // The page of an agent that is not offered, or is switched off, does not name itself (AgentPage).
  if (isAgentPage(item.section) && !root.querySelector(`[data-agent-page="${item.section}"]`)) {
    // The list's own object, not a new one: `same` compares by identity.
    return { item, why: "agent", of: AGENT_SECTIONS.find((s) => s.key === item.section)?.label };
  }
  return { item, why: "other" };
}

function orgReasonFor(item: OrgItem, root: HTMLElement): LinkMiss {
  const near = item.needs ? orgItemOf(item.needs) : undefined;
  return near && drawn(root, near.id) ? { item, why: "needs", of: near.label } : { item, why: "other" };
}

/** What differs between the personal settings and the organisation's. */
interface LinkKind<I> {
  of: (id: string) => I | undefined;
  /** The page of the item, as the screen names the one it shows. */
  page: (item: I) => string;
  reason: (item: I, root: HTMLElement) => LinkMiss;
}
type LinkedItem = Pick<SettingsItem, "id" | "label" | "under" | "page" | "requires"> & Pick<OrgItem, "ofMember">;
const PERSONAL: LinkKind<SettingsItem> = { of: settingsItemOf, page: (i) => i.section, reason: reasonFor };
const ORG: LinkKind<OrgItem> = { of: orgItemOf, page: (i) => `${i.scope}.${i.section}`, reason: orgReasonFor };

const same = (a: LinkMiss | null, b: LinkMiss | null) => a?.item === b?.item && a?.why === b?.why && a?.of === b?.of;

/** Honours openSettingsItem in the personal settings. */
export function useSettingsItemLink(content: RefObject<HTMLElement | null>, section: string, offered: PageOffer): LinkMiss | null {
  const asked = useSettingsUI((s) => s.settingsItem);
  const clear = useSettingsUI((s) => s.clearSettingsItem);
  return useItemLink(PERSONAL, asked, clear, content, section, offered);
}

/** The same on the pages of a tenant and of the deployment. `asked` is the request when it is for them, and
 *  `onMember` says that the page of one member is open. */
export function useOrgItemLink(
  asked: OrgItemAsk | null,
  content: RefObject<HTMLElement | null>,
  page: string,
  offered: PageOffer,
  isSuper: boolean,
  onMember: boolean,
): LinkMiss | null {
  const clear = useSettingsUI((s) => s.clearOrgItem);
  const item = asked ? orgItemOf(asked.id) : undefined;
  const known = item?.role === "super_admin" && !isSuper ? "role" : item?.ofMember && !onMember ? "member" : undefined;
  return useItemLink(ORG, asked, clear, content, page, offered, known);
}

/** Scrolls the item's element into view and flashes it once the page has drawn it. Returns why it is
 *  not there when the page does not draw it, for the screen to say; the item is still found when it
 *  appears later, and the reason goes. `known` is a reason that needs no waiting. */
function useItemLink<I extends LinkedItem>(
  kind: LinkKind<I>,
  asked: { id: string } | null,
  clear: () => void,
  content: RefObject<HTMLElement | null>,
  page: string,
  offered: PageOffer,
  known?: "role" | "member",
): LinkMiss | null {
  const [miss, setMiss] = useState<LinkMiss | null>(null);
  useEffect(() => {
    const root = content.current;
    if (!asked || !root) return;
    const forget = () => setMiss(null);
    const item = kind.of(asked.id);
    if (!item) {
      setMiss({ why: "unknown" });
      return forget;
    }
    // While the screen switches pages, the old one is still drawn for a render.
    if (kind.page(item) !== page || offered === null) return;
    if (offered !== true) {
      setMiss({ item, why: offered === false ? "page" : offered });
      return forget;
    }
    if (item.page) {
      clear();
      return;
    }
    let late = !!known;
    let settle: ReturnType<typeof setTimeout> | undefined;
    let giveUp: ReturnType<typeof setTimeout> | undefined;
    let settled = false;
    let shown: HTMLElement | undefined;
    // Someone already using the page is not scrolled away from what they are doing.
    let touched = false;
    const touch = () => {
      touched = true;
    };
    const inputs = ["pointerdown", "wheel", "touchstart", "keydown"] as const;
    const finish = () => {
      if (item.requires && root.querySelector(`[data-settings-checking="${item.requires}"]`)) giveUp ??= setTimeout(clear, CHECKING_MS);
      else clear();
    };
    const look = () => {
      const el = drawn(root, item.id);
      if (!el) {
        // Gone again before it settled: the link waits for it as before.
        clearTimeout(settle);
        clearTimeout(giveUp);
        settle = giveUp = shown = undefined;
        settled = false;
        if (!late) return;
        // Setting an equal reason again would draw the notice again, which this observer sees.
        const next: LinkMiss = known ? { item, why: known } : kind.reason(item, root);
        setMiss((cur) => (same(cur, next) ? cur : next));
        return;
      }
      if (!touched && !settled) {
        const tall = el.offsetHeight > root.clientHeight / 2;
        el.scrollIntoView?.({ block: tall ? "start" : "center" });
      }
      if (el !== shown) {
        // Also another element than the one marked: the page drew the item anew.
        shown = el;
        setMiss(null);
        flashSettingsItem(el);
      }
      if (settled) finish();
      settle ??= setTimeout(() => {
        settled = true;
        finish();
      }, SETTLE_MS);
    };
    const observer = new MutationObserver(look);
    // `hidden`: what a page keeps in a view not showing (tabbedViews.tsx) can only be scrolled to after.
    observer.observe(root, { childList: true, subtree: true, attributeFilter: ["data-settings-without", "data-settings-checking", "hidden"] });
    // A switch the reason names can change without the page drawing anything else.
    const unsubscribe = subscribe(look);
    inputs.forEach((e) => root.addEventListener(e, touch, { passive: true }));
    const missing = setTimeout(() => {
      late = true;
      look();
    }, MISSING_MS);
    look();
    return () => {
      observer.disconnect();
      unsubscribe();
      inputs.forEach((e) => root.removeEventListener(e, touch));
      clearTimeout(missing);
      clearTimeout(settle);
      clearTimeout(giveUp);
      forget();
    };
  }, [kind, asked, page, offered, known, content, clear]);
  return miss;
}
