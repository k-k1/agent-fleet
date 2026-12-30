import { useEffect, useState, type RefObject } from "react";
import { useWorkspaceStore } from "../../../core/store/workspace.ts";
import { settingsItemOf } from "../items/link.ts";
import type { ItemText, SettingsItem } from "../items/types.ts";
import { useSettingsUI } from "../store.ts";
import { flashSettingsItem } from "./useSettingsTarget.ts";

/** How long a page may take to draw the item before the dialog says that it is not there. */
const MISSING_MS = 3000;
/** How long the item is kept in view after it was found: what is above it may still be loading. */
const SETTLE_MS = 1500;

/** Why the item a link asked for is not on the page. `of` names the item or agent it depends on. */
export interface LinkMiss {
  item?: SettingsItem;
  why: "unknown" | "page" | "unread" | "needs" | "stopped" | "agent" | "other";
  of?: ItemText;
}

const drawn = (root: HTMLElement, id: string) =>
  [...root.querySelectorAll<HTMLElement>("[data-settings-item]")].find((e) => e.dataset.settingsItem === id);

function reasonFor(item: SettingsItem, root: HTMLElement): LinkMiss {
  // The nearest item it depends on that is on the page: that is the one the member can change.
  for (let n = item.needs && settingsItemOf(item.needs); n; n = n.needs && settingsItemOf(n.needs)) {
    if (drawn(root, n.id)) return { item, why: "needs", of: n.label };
  }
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
    let shown: HTMLElement | undefined;
    // Someone already using the page is not scrolled away from what they are doing.
    let touched = false;
    const touch = () => {
      touched = true;
    };
    const inputs = ["pointerdown", "wheel", "touchstart", "keydown"] as const;
    const look = () => {
      const el = drawn(root, item.id);
      if (!el) {
        // Gone again before it settled: the link waits for it as before.
        clearTimeout(settle);
        settle = shown = undefined;
        if (!late) return;
        // Setting an equal reason again would draw the notice again, which this observer sees.
        const next = reasonFor(item, root);
        setMiss((cur) => (same(cur, next) ? cur : next));
        return;
      }
      if (!touched) {
        const tall = el.offsetHeight > root.clientHeight / 2;
        el.scrollIntoView?.({ block: tall ? "start" : "center" });
      }
      if (el === shown) return;
      // Another element than the one marked: the page drew the item anew.
      shown = el;
      setMiss(null);
      flashSettingsItem(el);
      settle ??= setTimeout(clear, SETTLE_MS);
    };
    const observer = new MutationObserver(look);
    observer.observe(root, { childList: true, subtree: true });
    inputs.forEach((e) => root.addEventListener(e, touch, { passive: true }));
    const missing = setTimeout(() => {
      late = true;
      look();
    }, MISSING_MS);
    look();
    return () => {
      observer.disconnect();
      inputs.forEach((e) => root.removeEventListener(e, touch));
      clearTimeout(missing);
      clearTimeout(settle);
      forget();
    };
  }, [asked, section, offered, content, clear]);
  return miss;
}
