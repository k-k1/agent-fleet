// useCloseOnAnchorScroll: close a position:fixed menu once a scroll carries its anchor away. The
// menu does not move with the anchor, so it would end up beside another row or heading.
import { useEffect, useLayoutEffect, useRef, type RefObject } from "react";

export function useCloseOnAnchorScroll(anchorRef: RefObject<HTMLElement | null>, open: boolean, onClose: () => void): void {
  const cb = useRef(onClose);
  cb.current = onClose;
  const placed = useRef<DOMRect | null>(null);
  // No deps: the callers place their menu again after every render.
  useLayoutEffect(() => {
    placed.current = open ? (anchorRef.current?.getBoundingClientRect() ?? null) : null;
  });
  useEffect(() => {
    if (!open) return;
    const onScroll = (e: Event) => {
      const anchor = anchorRef.current;
      const from = placed.current;
      // Only a scroll of the anchor's own ancestors: a transcript streaming in another pane
      // scrolls all the time. And only if the anchor moved: a sticky heading stays put.
      if (!anchor || !from || !(e.target instanceof Node) || !e.target.contains(anchor)) return;
      const now = anchor.getBoundingClientRect();
      if (Math.abs(now.top - from.top) >= 1 || Math.abs(now.left - from.left) >= 1) cb.current();
    };
    // Capture: a scroll on an inner container does not bubble to window.
    window.addEventListener("scroll", onScroll, { capture: true, passive: true });
    return () => window.removeEventListener("scroll", onScroll, { capture: true });
  }, [anchorRef, open]);
}

// useRowAnchor: the anchorRef for a list-owned menu, whose row can be remounted while the menu is
// open (moved to another group by a poll). The row is looked up again after every render, so call
// this before useCloseOnAnchorScroll: its layout effect has to run first. `attr` is a data-*
// attribute and `value` undefined means no menu; a null `rootRef` searches the document. No
// selector is built from `value`.
export function useRowAnchor(rootRef: RefObject<HTMLElement | null> | null, attr: string, value: string | undefined): RefObject<HTMLElement | null> {
  const anchorRef = useRef<HTMLElement | null>(null);
  useLayoutEffect(() => {
    const root = rootRef ? rootRef.current : document;
    const rows = value === undefined ? undefined : root?.querySelectorAll<HTMLElement>(`[${attr}]`);
    anchorRef.current = Array.from(rows ?? []).find((el) => el.getAttribute(attr) === value) ?? null;
  });
  return anchorRef;
}
