import { useEffect, useState, type RefObject } from "react";
import { useWorkspaceStore } from "../../../core/store/workspace.ts";
import { getSettings, subscribe } from "../../../lib/settings.ts";
import { settingsItemOf } from "../items/link.ts";
import type { ItemText, SettingsItem } from "../items/types.ts";
import { useSettingsUI } from "../store.ts";
import { flashSettingsItem } from "./useSettingsTarget.ts";

/** How long a page may take to draw the item before the dialog says that it is not there. */
const MISSING_MS = 3000;
/** How long the item is kept in view after it was found: what is above it may still be loading. */
const SETTLE_MS = 1500;
/** How long the link then waits for a page that is still checking whether it can offer the item. The
 *  check has no time limit of its own. An answer after this changes the page as it does without a
 *  link: an item that goes then goes without a reason. */
const CHECKING_MS = 10000;

/** Why the item a link asked for is not on the page. `of` names what it depends on. */
export interface LinkMiss {
  item?: SettingsItem;
  why: "unknown" | "page" | "unread" | "without" | "needs" | "stopped" | "agent" | "other";
  of?: ItemText;
}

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
    item.holder === "agent" || item.holder === "cli" || item.section === "agents" || (item.holder === "prefs" && item.values.type === "live");
  if (!running && fromWorkspace) return { item, why: "stopped" };
  const kind = item.section === "agents" ? item.id.split(".")[1] : "";
  if (kind && ![...root.querySelectorAll<HTMLElement>("[data-settings-target]")].some((e) => e.dataset.settingsTarget === kind)) {
    return { item, why: "agent", of: item.under };
  }
  return { item, why: "other" };
}

const same = (a: LinkMiss | null, b: LinkMiss | null) => a?.item === b?.item && a?.why === b?.why && a?.of === b?.of;

/** Honours openSettingsItem: scrolls the item's element into view and flashes it once the page has
 *  drawn it. Returns why it is not there when the page does not draw it, for the dialog to say; the
 *  item is still found when it appears later, and the reason goes. `offered` is false for a page this
 *  deployment does not have, null while that is not known, and "unread" when it could not be read. */
export function useSettingsItemLink(content: RefObject<HTMLElement | null>, section: string, offered: boolean | null | "unread"): LinkMiss | null {
  const asked = useSettingsUI((s) => s.settingsItem);
  const clear = useSettingsUI((s) => s.clearSettingsItem);
  const [miss, setMiss] = useState<LinkMiss | null>(null);
  useEffect(() => {
    const root = content.current;
    if (!asked || !root) return;
    const forget = () => setMiss(null);
    const item = settingsItemOf(asked.id);
    if (!item) {
      setMiss({ why: "unknown" });
      return forget;
    }
    // While the dialog switches pages, the old one is still drawn for a render.
    if (item.section !== section || offered === null) return;
    if (offered !== true) {
      setMiss({ item, why: offered === false ? "page" : "unread" });
      return forget;
    }
    if (item.page) {
      clear();
      return;
    }
    let late = false;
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
        const next = reasonFor(item, root);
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
    observer.observe(root, { childList: true, subtree: true, attributeFilter: ["data-settings-without", "data-settings-checking"] });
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
  }, [asked, section, offered, content, clear]);
  return miss;
}
