// The three ways into a row's context menu: a right click, the Menu key / Shift+F10, and a long press
// on touch (iOS never sends `contextmenu` for one).
import type { KeyboardEvent, MouseEvent, TouchEvent } from "react";
import { useLongPressMenu } from "../../lib/useLongPressMenu.ts";
import { isContextMenuKey, menuAnchor } from "../project/contextMenuKey.ts";

export function useMenuTrigger() {
  const press = useLongPressMenu();
  return (open: (x: number, y: number, anchor: HTMLElement) => void, click: () => void) => {
    let pressed: HTMLElement | null = null;
    const touch = press.props((x, y) => {
      if (pressed) open(x, y, pressed);
    });
    return {
      ...touch,
      onTouchStart: (e: TouchEvent<HTMLElement>) => {
        pressed = e.currentTarget;
        touch.onTouchStart(e);
      },
      onContextMenu: (e: MouseEvent<HTMLElement>) => {
        e.preventDefault();
        press.onContextMenu(e);
        open(e.clientX, e.clientY, e.currentTarget);
      },
      onKeyDown: (e: KeyboardEvent<HTMLElement>) => {
        if (!isContextMenuKey(e)) return;
        e.preventDefault();
        const a = menuAnchor(e.currentTarget);
        open(a.x, a.y, e.currentTarget);
      },
      onClick: () => {
        if (!press.clickSwallowed()) click();
      },
    };
  };
}
