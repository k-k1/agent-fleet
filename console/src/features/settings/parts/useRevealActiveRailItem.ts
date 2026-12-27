import { useCallback, useEffect, useRef, useState } from "react";

const ACTIVE = ".settings-rail-item.settings-rail-item--active";

function inSight(rail: HTMLElement, item: HTMLElement): boolean {
  const view = rail.getBoundingClientRect();
  const box = item.getBoundingClientRect();
  // A pixel of slack: scrollTop is rounded, the rects are not.
  return box.top >= view.top - 1 && box.bottom <= view.bottom + 1;
}

// useRevealActiveRailItem — keeps the chosen item of a settings rail in sight, in all three
// dialogs. Returns the ref for the rail.
//
// A new choice is scrolled to. After that the item is followed only while the member can see it:
// items arriving after a capability probe, the tenant picker or a resize may push it out, but once
// the member has scrolled away from it the rail stays where they put it.
//
// Only the rail's scrollTop is written: scrollIntoView would also move ancestors, and it can cut
// short a smooth scroll to a card in the content pane.
export function useRevealActiveRailItem(): (rail: HTMLElement | null) => void {
  // State, not a ref: Admin mounts its rail only after the tenants have loaded.
  const [rail, setRail] = useState<HTMLElement | null>(null);
  const chosen = useRef<HTMLElement | null>(null);
  const following = useRef(true);

  const reveal = useCallback(() => {
    const item = rail?.querySelector<HTMLElement>(ACTIVE);
    if (!rail || !item) return;
    if (item === chosen.current && !following.current) return;
    // While the phone drill-down hides the rail every rect is empty, so nothing moves.
    const view = rail.getBoundingClientRect();
    const box = item.getBoundingClientRect();
    if (box.top < view.top) rail.scrollTop -= view.top - box.top;
    else if (box.bottom > view.bottom) rail.scrollTop += box.bottom - view.bottom;
    chosen.current = item;
    following.current = true;
  }, [rail]);

  // No dependency list: the item can move in any commit without the choice changing.
  useEffect(reveal);

  useEffect(() => {
    if (!rail) return;
    const onScroll = () => {
      const item = rail.querySelector<HTMLElement>(ACTIVE);
      if (item) following.current = inSight(rail, item);
    };
    rail.addEventListener("scroll", onScroll, { passive: true });
    // A window resize moves the item without any commit.
    const resized = typeof ResizeObserver === "undefined" ? null : new ResizeObserver(() => reveal());
    resized?.observe(rail);
    return () => {
      rail.removeEventListener("scroll", onScroll);
      resized?.disconnect();
    };
  }, [rail, reveal]);

  return setRail;
}
