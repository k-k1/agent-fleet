// jsdom has no layout. This stands one in for a settings rail: a viewport of `height` pixels over
// 20px items stacked in document order, scrolled by the rail's scrollTop.
export const railLayout = {
  height: 100,
  /** What arrived above the items (a probe's answer, the tenant picker). */
  pushed: 0,
  /** The phone drill-down: display:none, so every rect is empty. */
  hidden: false,
};

const rect = (top: number, height: number) => ({ top, bottom: top + height, height }) as DOMRect;

/** Install the layout; returns what removes it again. */
export function fakeRailLayout(): () => void {
  Object.assign(railLayout, { height: 100, pushed: 0, hidden: false });
  const scrolled = new WeakMap<Element, number>();
  const realRect = Element.prototype.getBoundingClientRect;
  Element.prototype.getBoundingClientRect = function (this: Element) {
    if (this.classList.contains("settings-rail")) return rect(0, railLayout.hidden ? 0 : railLayout.height);
    if (this.classList.contains("settings-rail-item")) {
      if (railLayout.hidden) return rect(0, 0);
      const rail = this.closest(".settings-rail")!;
      const index = Array.from(rail.querySelectorAll(".settings-rail-item")).indexOf(this);
      return rect(index * 20 + railLayout.pushed - rail.scrollTop, 20);
    }
    return realRect.call(this);
  };
  Object.defineProperty(HTMLElement.prototype, "scrollTop", {
    configurable: true,
    get(this: Element) {
      return scrolled.get(this) ?? 0;
    },
    set(this: Element, v: number) {
      scrolled.set(this, Math.max(0, v));
    },
  });
  return () => {
    Element.prototype.getBoundingClientRect = realRect;
    delete (HTMLElement.prototype as { scrollTop?: number }).scrollTop;
  };
}

/** Whether the chosen item of the rail on screen is inside the rail's viewport. */
export function chosenInSight(): boolean {
  const rail = document.querySelector(".settings-rail")!.getBoundingClientRect();
  const item = document.querySelector(".settings-rail-item--active")!.getBoundingClientRect();
  return item.height > 0 && item.top >= rail.top && item.bottom <= rail.bottom;
}
