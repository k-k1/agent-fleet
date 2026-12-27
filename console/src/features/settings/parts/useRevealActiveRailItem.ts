import { useEffect, useRef, type RefObject } from "react";

// useRevealActiveRailItem — keeps the chosen rail item in sight, in all three settings dialogs.
//
// No dependency list on purpose: the item can move without the choice changing (items that arrive
// after a capability probe, the tenant picker, the phone drill-down showing the rail again).
// Scrolling only when the item or its position changed leaves the member's own rail scrolling alone.
export function useRevealActiveRailItem(railRef: RefObject<HTMLElement | null>) {
  const revealed = useRef("");
  useEffect(() => {
    const el = railRef.current?.querySelector<HTMLElement>(".settings-rail-item.settings-rail-item--active");
    if (!el) return;
    const at = `${el.textContent}@${el.offsetTop}`;
    if (at === revealed.current) return;
    revealed.current = at;
    el.scrollIntoView?.({ block: "nearest" });
  });
}
