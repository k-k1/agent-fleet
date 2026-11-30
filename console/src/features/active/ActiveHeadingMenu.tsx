// The context menu of an Active repository heading (#5354). Three ways in, one menu: a right
// click, the Menu key / Shift+F10 on the heading's fold button, and a long press on touch (iOS
// never sends `contextmenu` for one). Today it holds one entry, the bulk archive of stopped
// sessions in the repository's worktrees.
import { useLayoutEffect, useRef, useState } from "react";
import type { KeyboardEvent as RKeyboardEvent, MouseEvent as RMouseEvent } from "react";
import { createPortal } from "react-dom";
import { Icon } from "../../ui/Icon.tsx";
import { useT } from "../../lib/i18n/index.ts";
import { placeFixed } from "../../lib/placeFixed.ts";
import { useDismiss } from "../../lib/useDismiss.ts";
import { useMenuRoving } from "../../lib/useMenuRoving.ts";
import { useLongPressMenu } from "../../lib/useLongPressMenu.ts";
import { isContextMenuKey, menuAnchor } from "../project/contextMenuKey.ts";
import { useArchiveStoppedTarget } from "./archiveStoppedStore.ts";
import type { ActiveGroup } from "./active.ts";

interface OpenMenu {
  groupKey: string;
  label: string;
  x: number;
  y: number;
  /** Where focus goes back to when the menu closes. */
  from: HTMLElement | null;
}

/** What the heading element needs to open the menu. `enabled` is false for a heading that has
 *  none (not a repository, or a stopped workspace, where nothing can be archived). */
export function useActiveHeadingMenu(enabled: (g: ActiveGroup) => boolean, label: (g: ActiveGroup) => string) {
  const tr = useT();
  const [menu, setMenu] = useState<OpenMenu | null>(null);
  const menuRef = useRef<HTMLUListElement>(null);
  const press = useLongPressMenu();
  const openArchive = useArchiveStoppedTarget((s) => s.open);
  const open = (g: ActiveGroup, x: number, y: number, from: HTMLElement | null) => setMenu({ groupKey: g.key, label: label(g), x, y, from });
  const close = () => {
    const from = menu?.from;
    setMenu(null);
    // Focus is handed back only when nothing else took it (a click elsewhere keeps its own).
    if (from?.isConnected && (!document.activeElement || document.activeElement === document.body)) from.focus({ preventScroll: true });
  };
  useDismiss([menuRef], !!menu, close);
  useMenuRoving(menuRef, !!menu);
  useLayoutEffect(() => {
    if (menu && menuRef.current) placeFixed(menuRef.current, menu.x, menu.y, document.querySelector<HTMLElement>(".app-rail"));
  });

  /** Props for the heading's title row. */
  const bind = (g: ActiveGroup) => {
    if (!enabled(g)) return {};
    return {
      ...press.props((x, y) => open(g, x, y, null)),
      onContextMenu: (e: RMouseEvent<HTMLElement>) => {
        press.onContextMenu(e);
        e.preventDefault();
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
      <ul className="ui-menu act-gmenu" ref={menuRef} role="menu" aria-label={tr("active.menu_label", { repo: menu.label })} onMouseDown={(e) => e.stopPropagation()}>
        <li role="none">
          <button
            type="button"
            className="ui-menu-item"
            role="menuitem"
            tabIndex={-1}
            onClick={() => {
              const m = menu;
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
