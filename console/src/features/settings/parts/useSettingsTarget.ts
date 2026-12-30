import { useEffect, type RefObject } from "react";
import { useSettingsUI } from "../store.ts";
import { parseMemoryTarget } from "../memory/memorySearch.ts";

const CARD_FLASH = "p-card-flash";
const ITEM_FLASH = "settings-item-flash";
const FLASH_MS = 1800;

// Honours `openSettings(section, { target })`: once the section's content exists (`ready`),
// scrolls the element carrying `data-settings-target="<target>"` into view and flashes it.
// The request is consumed either way, so a target that matches nothing (agent not installed or
// hidden) leaves the section at the top, as it was before targets existed, and does not linger
// to fire on a later, unrelated mount. Nothing here expands anything: the connection part of a
// card, where the login lives, is never collapsed.
//
// `ready` must stay false while the target's element may still be about to mount (async load),
// otherwise the request is consumed too early and the scroll is lost.
export function useSettingsTarget(root: RefObject<HTMLElement | null>, ready: boolean): void {
  const raw = useSettingsUI((s) => s.settingsTarget);
  // A memory request is addressed to Agent memory. While Settings switches sections this section is
  // still mounted for a render, and taking the request would drop it before its owner mounts.
  const target = parseMemoryTarget(raw) ? null : raw;
  const clear = useSettingsUI((s) => s.clearSettingsTarget);
  useEffect(() => {
    if (!target || !ready) return;
    clear();
    flashSettingsTarget(root.current, target);
  }, [target, ready, root, clear]);
}

/** Scrolls the element carrying `data-settings-target="<target>"` in r into view and flashes it. */
export function flashSettingsTarget(r: HTMLElement | null, target: string): void {
  // The root itself counts: a view whose own element carries the attribute has no descendant to find.
  const el = [...(r?.matches("[data-settings-target]") ? [r] : []), ...(r?.querySelectorAll<HTMLElement>("[data-settings-target]") ?? [])].find(
    (e) => e.dataset.settingsTarget === target,
  );
  if (!el) return;
  // Smooth scrolling is motion; people who asked for less of it get a jump.
  const reduce = window.matchMedia?.("(prefers-reduced-motion: reduce)").matches ?? false;
  el.scrollIntoView?.({ block: "start", behavior: reduce ? "auto" : "smooth" });
  flash(el, CARD_FLASH);
}

/** Marks an item of the settings list for a moment: a card with the ring around it, anything else with
 *  a tint (parts/common.css). */
export const flashSettingsItem = (el: HTMLElement): void => flash(el, el.classList.contains("p-card") ? CARD_FLASH : ITEM_FLASH);

const ending = new WeakMap<HTMLElement, number>();

function flash(el: HTMLElement, cls: string): void {
  // Asked for again while it still shows: from the start, and not ended by the first one's timer.
  // An animation starts anew only when the class was away for a layout.
  window.clearTimeout(ending.get(el));
  el.classList.remove(cls);
  void el.offsetWidth;
  el.classList.add(cls);
  // Not tied to an effect: consuming the request re-runs it, and a cleanup would cut the flash short.
  ending.set(el, window.setTimeout(() => el.classList.remove(cls), FLASH_MS));
}
