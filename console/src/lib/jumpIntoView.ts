// A jump the reader asks for from outside a scroller (a row of the mark list, a pane-find hit)
// moves it with no input reaching it. A view holding a reading position has to be told, or it takes
// the move for layout and pulls itself back to that position.

/** Fired on the target before it is scrolled to. It bubbles, so only the views holding the target
 * hear it. */
export const JUMP_EVENT = "af:jump";

export function jumpIntoView(el: Element, options: ScrollIntoViewOptions): void {
  el.dispatchEvent(new CustomEvent(JUMP_EVENT, { bubbles: true }));
  el.scrollIntoView(options);
}
