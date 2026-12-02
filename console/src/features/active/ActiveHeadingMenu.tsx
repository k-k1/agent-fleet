// The context menu of an Active repository heading (#5354). Three ways in, one menu: a right
// click, the Menu key / Shift+F10 on the heading's fold button, and a long press on touch (iOS
// never sends `contextmenu` for one). Today it holds one entry, the bulk archive of stopped
// sessions in the repository's worktrees.
import { useEffect, useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
import type { KeyboardEvent as RKeyboardEvent, MouseEvent as RMouseEvent, PointerEvent as RPointerEvent, TouchEvent as RTouchEvent } from "react";
import { createPortal } from "react-dom";
import { Icon } from "../../ui/Icon.tsx";
import { useT } from "../../lib/i18n/index.ts";
import { placeFixed } from "../../lib/placeFixed.ts";
import { useDismiss } from "../../lib/useDismiss.ts";
import { useMenuRoving } from "../../lib/useMenuRoving.ts";
import { useLongPressMenu } from "../../lib/useLongPressMenu.ts";
import { isContextMenuKey, menuAnchor } from "../project/contextMenuKey.ts";
import { getFoldScopeRev, subscribeFoldScope } from "../../lib/foldStore.ts";
import { useArchiveStoppedTarget } from "./archiveStoppedStore.ts";
import type { ActiveGroup } from "./active.ts";

interface OpenMenu {
  groupKey: string;
  label: string;
  x: number;
  y: number;
  /** The fold scope revision it was opened in: a switch (even one that comes back) drops it. */
  rev: number;
  /** Where focus goes back to when the menu closes. */
  from: HTMLElement | null;
}

/** What the heading element needs to open the menu. `enabled` is false for a heading that has
 *  none (not a repository, or a stopped workspace, where nothing can be archived). */
export function useActiveHeadingMenu(enabled: (g: ActiveGroup) => boolean, label: (g: ActiveGroup) => string, usable: boolean) {
  const tr = useT();
  const [menu, setMenu] = useState<OpenMenu | null>(null);
  const menuRef = useRef<HTMLUListElement>(null);
  const press = useLongPressMenu();
  // The scope revision a touch press began in. Both ways a press opens the menu (the timer and the
  // native `contextmenu` Android sends for the same press) check it: a switch in between leaves the
  // same heading on screen for another scope, and the press was not meant for it.
  const pressRev = useRef<number | null>(null);
  const openArchive = useArchiveStoppedTarget((s) => s.open);
  const open = (g: ActiveGroup, x: number, y: number, from: HTMLElement | null) => setMenu({ groupKey: g.key, label: label(g), x, y, rev: getFoldScopeRev(), from });
  // The heading's fold button, where focus belongs after the menu: the group is found by key, so a
  // touch or mouse open (which has no focused opener) returns there too.
  const foldOf = (m: OpenMenu) =>
    m.from?.isConnected ? m.from : [...document.querySelectorAll<HTMLElement>("[data-active-group]")].find((el) => el.dataset.activeGroup === m.groupKey)?.querySelector<HTMLElement>(".act-gfold") ?? null;
  const close = () => {
    if (!menu) return;
    const m = menu;
    // Read before the menu unmounts: the focused item is still in the document here, and focus is
    // taken back only when it sits in the menu or nowhere (a click elsewhere keeps its own).
    const at = document.activeElement;
    const inMenu = !!at && (at === document.body || !!menuRef.current?.contains(at));
    setMenu(null);
    if (inMenu) foldOf(m)?.focus({ preventScroll: true });
  };
  // An open menu belongs to the scope and the conditions it was opened in: binding no longer
  // being offered does not remove it, so it is dropped here.
  const revNow = useSyncExternalStore(subscribeFoldScope, getFoldScopeRev);
  useEffect(() => {
    if (menu && (!usable || revNow !== menu.rev)) setMenu(null);
  }, [menu, usable, revNow]);
  useDismiss([menuRef], !!menu, () => close());
  useMenuRoving(menuRef, !!menu);
  useLayoutEffect(() => {
    if (menu && menuRef.current) placeFixed(menuRef.current, menu.x, menu.y, document.querySelector<HTMLElement>(".app-rail"));
  });

  /** Props for the heading's title row. */
  const bind = (g: ActiveGroup) => {
    if (!usable || !enabled(g)) return {};
    const touch = press.props((x, y) => {
      // The timer fires 500 ms after the press began.
      if (pressRev.current === getFoldScopeRev()) open(g, x, y, null);
    });
    return {
      ...touch,
      onPointerDown: (e: RPointerEvent) => {
        // A touch press can reach `contextmenu` without a `touchstart` of its own to rely on first.
        if (e.pointerType === "touch") pressRev.current = getFoldScopeRev();
        touch.onPointerDown(e);
      },
      onTouchStart: (e: RTouchEvent) => {
        pressRev.current = getFoldScopeRev();
        touch.onTouchStart(e);
      },
      // A finished press leaves no record: a later touch `contextmenu` that has no press of its own
      // (the heading's handlers were not attached when it began) is not judged by an older tap.
      onTouchEnd: (e: RTouchEvent) => {
        pressRev.current = null;
        touch.onTouchEnd(e);
      },
      onTouchCancel: () => {
        pressRev.current = null;
        touch.onTouchCancel();
      },
      onPointerUp: () => { pressRev.current = null; },
      onPointerCancel: () => { pressRev.current = null; },
      // The lift of a long press can still deliver a click: it must not fold the heading or press
      // the launch button under the finger.
      onClickCapture: (e: RMouseEvent<HTMLElement>) => {
        if (press.clickSwallowed()) {
          e.preventDefault();
          e.stopPropagation();
        }
      },
      onContextMenu: (e: RMouseEvent<HTMLElement>) => {
        press.onContextMenu(e);
        e.preventDefault();
        // A touch-derived one belongs to the press that began it; a mouse right click, and a
        // touch one with no press seen, belong to now.
        if ((e.nativeEvent as PointerEvent).pointerType === "touch" && pressRev.current !== null && pressRev.current !== getFoldScopeRev()) return;
        open(g, e.clientX, e.clientY, e.currentTarget.querySelector<HTMLElement>(".act-gfold"));
      },
      onKeyDown: (e: RKeyboardEvent<HTMLElement>) => {
        if (!isContextMenuKey(e)) return;
        e.preventDefault();
        const { x, y } = menuAnchor(e.currentTarget);
        open(g, x, y, e.target instanceof HTMLElement ? e.target : null);
      },
    };
  };

  const element =
    menu &&
    createPortal(
      <ul className="ui-menu act-gmenu" ref={menuRef} role="menu" aria-label={tr("active.menu_label", { repo: menu.label })} onMouseDown={(e) => e.stopPropagation()}
        onKeyDown={(e) => { if (e.key === "Tab") close(); }}>
        <li role="none">
          <button
            type="button"
            className="ui-menu-item"
            role="menuitem"
            tabIndex={-1}
            onClick={() => {
              const m = menu;
              if (m.rev !== getFoldScopeRev() || !usable) {
                setMenu(null);
                return;
              }
              // The dialog's focus trap returns focus to whatever holds it now: the heading, not the
              // menu item that is about to unmount.
              foldOf(m)?.focus({ preventScroll: true });
              setMenu(null);
              openArchive({ groupKey: m.groupKey, label: m.label });
            }}
          >
            <Icon name="archive" /> {tr("active.menu_archive_worktrees")}
          </button>
        </li>
      </ul>,
      document.body,
    );
  return { bind, element };
}
