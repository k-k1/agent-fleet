import type { ILink, ILinkProvider, Terminal } from "@xterm/xterm";
import { createLongPress } from "../lib/longPress.ts";

export const TERMINAL_LINK_MENU_EVENT = "terminal-link-menu";

/** Right-click opens it on a link only (elsewhere it pastes); a touch long press opens it
 * anywhere, as it is the only way a phone can paste. */
export interface TerminalLinkMenuRequest {
  url?: string;
  /** Absent when the pane has nowhere to send text. */
  paste?: () => void;
  x: number;
  y: number;
}

function linkAt(term: Terminal, screen: HTMLElement, x: number, y: number): string | undefined {
  const r = screen.getBoundingClientRect();
  if (x < r.left || x >= r.right || y < r.top || y >= r.bottom) return;
  const col = Math.max(1, Math.ceil((x - r.left) * term.cols / r.width));
  const row = Math.max(1, Math.ceil((y - r.top) * term.rows / r.height)) + term.buffer.active.viewportY;

  // xterm 5.5 exposes provider registration but no link lookup without hover.
  // Ask its built-in OSC 8 and WebLinks providers directly so a tap can resolve
  // the same link as a mouse, including wrapped cells and scrollback.
  const providers = (term as unknown as {
    _core?: { _linkProviderService?: { linkProviders?: readonly ILinkProvider[] } };
  })._core?._linkProviderService?.linkProviders;
  for (const provider of providers ?? []) {
    let link: ILink | undefined;
    // Both bundled providers answer synchronously. A delayed result cannot own this gesture.
    provider.provideLinks(row, (links) => {
      link = links?.find(({ range: { start, end } }) =>
        (row > start.y || (row === start.y && col >= start.x)) &&
        (row < end.y || (row === end.y && col <= end.x)),
      );
    });
    if (link && /^https?:\/\//i.test(link.text)) return link.text;
  }
}

/** pasteAt captures where a paste would go at the moment of the gesture. */
export function wireTerminalLinkMenu(
  term: Terminal,
  element: HTMLElement,
  pasteAt: () => (() => void) | undefined,
): () => void {
  const screen = element.querySelector<HTMLElement>(".xterm-screen");
  if (!screen) return () => {};

  const press = createLongPress();
  const events = new AbortController();
  const { signal } = events;
  // Undefined means no touchstart was observed. Null means the touch has no eligible
  // target, or was canceled, and must not be reopened by a late native contextmenu.
  let touch: { x: number; y: number; url?: string } | null | undefined;
  let touchActive = false;
  let swallowTouch = false;

  const show = (at: { x: number; y: number; url?: string }) => {
    const detail: TerminalLinkMenuRequest = { ...at, paste: pasteAt() };
    if (!detail.url && !detail.paste) return false;
    element.dispatchEvent(new CustomEvent<TerminalLinkMenuRequest>(TERMINAL_LINK_MENU_EVENT, { detail, bubbles: true }));
    return true;
  };
  const endTouch = () => {
    press.end();
    touch = null;
    touchActive = false;
  };
  const showTouch = () => {
    if (!touch || swallowTouch || (touch.url && touch.url !== linkAt(term, screen, touch.x, touch.y))) return;
    // With no menu to own the press, the finger stays free to scroll.
    swallowTouch = show(touch);
  };
  element.addEventListener("pointerdown", (e) => {
    if (!touchActive || e.pointerType !== "touch") {
      touch = undefined;
      swallowTouch = false;
    }
    press.pointerDown(e.pointerType);
  }, { signal });
  element.addEventListener("touchstart", (e) => {
    press.cancel();
    touchActive = true;
    touch = null;
    if (e.touches.length !== 1) return;
    const { clientX: x, clientY: y } = e.touches[0];
    touch = { x, y, url: linkAt(term, screen, x, y) };
    press.start(x, y, showTouch);
  }, { passive: true, signal });
  element.addEventListener("touchmove", (e) => {
    if (swallowTouch) {
      // The menu owns the rest of this press. The terminal's scroll listener must not
      // move the URL under it before the finger lifts.
      e.preventDefault();
      e.stopImmediatePropagation();
      return;
    }
    if (e.touches.length !== 1 || press.move(e.touches[0].clientX, e.touches[0].clientY)) {
      press.cancel();
      touch = null;
    }
  }, { passive: false, signal });
  element.addEventListener("touchend", (e) => {
    endTouch();
    // Prevent compatibility mouse events, including an outside press that would close the menu.
    if (swallowTouch) e.preventDefault();
  }, { passive: false, signal });
  element.addEventListener("touchcancel", endTouch, { signal });
  element.addEventListener("contextmenu", (e) => {
    const event = e as PointerEvent & { sourceCapabilities?: { firesTouchEvents?: boolean } };
    const fromTouch = event.pointerType === "touch" || event.sourceCapabilities?.firesTouchEvents;
    const { clientX: x, clientY: y } = event;
    const url = linkAt(term, screen, x, y);
    if (!fromTouch && !url) return;
    e.preventDefault();
    e.stopImmediatePropagation();
    if (fromTouch) {
      press.cancel();
      // A touchstart without its pointerdown is the press that put an open menu away.
      if (touch && !press.pointerSeen()) return;
      if (touch === undefined) touch = { x, y, url };
      showTouch();
    } else if (url) {
      show({ x, y, url });
    }
  }, { capture: true, signal });
  element.addEventListener("mouseup", (e) => {
    // xterm activates links on mouseup for any button, including the release of a right click.
    if ((e.button === 0 && swallowTouch) || (e.button === 2 && linkAt(term, screen, e.clientX, e.clientY))) {
      e.stopImmediatePropagation();
    }
  }, { capture: true, signal });
  return () => {
    endTouch();
    events.abort();
  };
}
