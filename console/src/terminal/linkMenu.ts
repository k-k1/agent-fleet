import type { ILink, ILinkProvider, Terminal } from "@xterm/xterm";
import { createLongPress } from "../lib/longPress.ts";

export const TERMINAL_LINK_MENU_EVENT = "terminal-link-menu";

export interface TerminalLinkMenuRequest {
  url: string;
  x: number;
  y: number;
}

function linkAt(term: Terminal, screen: HTMLElement, x: number, y: number): string | undefined {
  const r = screen.getBoundingClientRect();
  if (x < r.left || x >= r.right || y < r.top || y >= r.bottom) return;
  const col = Math.floor((x - r.left) * term.cols / r.width) + 1;
  const row = Math.floor((y - r.top) * term.rows / r.height) + term.buffer.active.viewportY + 1;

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

export function wireTerminalLinkMenu(term: Terminal, element: HTMLElement): () => void {
  const screen = element.querySelector<HTMLElement>(".xterm-screen");
  if (!screen) return () => {};

  const press = createLongPress();
  const events = new AbortController();
  const { signal } = events;
  let touch: TerminalLinkMenuRequest | undefined;
  let swallowTouch = false;

  const show = (detail: TerminalLinkMenuRequest) => {
    element.dispatchEvent(new CustomEvent<TerminalLinkMenuRequest>(TERMINAL_LINK_MENU_EVENT, { detail, bubbles: true }));
  };
  const endTouch = () => {
    press.end();
    touch = undefined;
  };
  const showTouch = () => {
    if (!touch || swallowTouch || touch.url !== linkAt(term, screen, touch.x, touch.y)) return;
    swallowTouch = true;
    show(touch);
  };
  element.addEventListener("pointerdown", (e) => {
    swallowTouch = false;
    press.pointerDown(e.pointerType);
  }, { signal });
  element.addEventListener("touchstart", (e) => {
    press.cancel();
    touch = undefined;
    if (e.touches.length !== 1) return;
    const { clientX: x, clientY: y } = e.touches[0];
    const url = linkAt(term, screen, x, y);
    if (!url) return;
    touch = { x, y, url };
    press.start(x, y, showTouch);
  }, { passive: true, signal });
  element.addEventListener("touchmove", (e) => {
    if (e.touches.length !== 1 || press.move(e.touches[0].clientX, e.touches[0].clientY)) endTouch();
  }, { passive: true, signal });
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
