// Scroll-close checks for rail menus. jsdom has no layout, so a row "moves" by mocking its rect.
import { act } from "react";
import { vi } from "vitest";

/** Fires a scroll on `from`, an ancestor of `anchor`, after moving `anchor` up (`moves` false: a
 *  scroll that leaves it where it was, as under a pinned header). */
export async function scrollRail(from: Element, anchor: Element, moves = true): Promise<void> {
  if (moves) vi.spyOn(anchor, "getBoundingClientRect").mockReturnValue({ top: -40, left: 0, right: 0, bottom: 0, width: 0, height: 0 } as DOMRect);
  await act(async () => {
    from.dispatchEvent(new Event("scroll"));
  });
}
