// The context menu of an Active repository or space heading (#5354, #7522). Three ways in, one
// menu: a right click, the Menu key / Shift+F10 on the heading's fold button, and a long press on
// touch (iOS never sends `contextmenu` for one). A repository's holds the bulk archive of stopped
// sessions in its worktrees; a space's holds the folder entries of the Sessions view's space row.
import { useEffect, useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
import type { KeyboardEvent as RKeyboardEvent, MouseEvent as RMouseEvent, PointerEvent as RPointerEvent, TouchEvent as RTouchEvent } from "react";
import { createPortal } from "react-dom";
import { Icon } from "../../ui/Icon.tsx";
import { useT } from "../../lib/i18n/index.ts";
import { placeFixed } from "../../lib/placeFixed.ts";
import { useCloseOnAnchorScroll } from "../../lib/useCloseOnAnchorScroll.ts";
import { useDismiss } from "../../lib/useDismiss.ts";
import { useMenuRoving } from "../../lib/useMenuRoving.ts";
import { useLongPressMenu } from "../../lib/useLongPressMenu.ts";
import { isContextMenuKey, menuAnchor } from "../project/contextMenuKey.ts";
import { getFoldScopeRev, subscribeFoldScope } from "../../lib/foldStore.ts";
import { copyText } from "../../lib/clipboard.ts";
import { useToast } from "../../ui/ToastProvider.tsx";
import { useFilesStore } from "../files/store.ts";
import { spacesOwner, type Space } from "../spaces/store.ts";
import { useArchiveStoppedTarget } from "./archiveStoppedStore.ts";
import type { ActiveGroup, ActiveGroupKind } from "./active.ts";

interface OpenMenu {
  groupKey: string;
  kind: ActiveGroupKind;
  /** The group's `hint`: for a space, its folder under ~/spaces. */
  hint: string;
  label: string;
  x: number;
  y: number;
  /** The fold scope revision it was opened in: a switch (even one that comes back) drops it. */
  rev: number;
  /** Where focus goes back to when the menu closes. */
  from: HTMLElement | null;
}

/** How long after the finger lifts a touch `contextmenu` still belongs to that press. */
const PRESS_GRACE_MS = 300;
/** How long a press that never reported its end (the heading's handlers were detached while the
 *  list of a new scope loaded) still judges a touch `contextmenu`. A native one comes after about
 *  500 ms, so an older record is another press's. */
const PRESS_MAX_MS = 3000;

// A portal rendered by a child (the Launch menu) bubbles its events through the React tree to the
// heading, though they were not made on it.
const fromPortal = (e: { currentTarget: Element; target: EventTarget }) => !e.currentTarget.contains(e.target as Node);

/** What the heading element needs to open the menu. `usable` says whether a heading has one now
 *  (one that left the list has none); `space` reads the listed space of a folder, and `running` whether the workspace
 *  can show its files. */
export function useActiveHeadingMenu({ usable, space, running }: {
  usable: (kind: ActiveGroupKind, groupKey: string) => boolean;
  space: (folder: string) => Space | undefined;
  running: boolean;
}) {
  const tr = useT();
  const toast = useToast();
  const [menu, setMenu] = useState<OpenMenu | null>(null);
  const menuRef = useRef<HTMLUListElement>(null);
  const press = useLongPressMenu();
  // The scope revision a touch press began in. Both ways a press opens the menu (the timer and the
  // native `contextmenu` the browser sends for the same press) check it: a switch in between leaves
  // the same heading on screen for another scope, and the press was not meant for it.
  // The timer reads `startRev`, which only the next touchstart replaces, so no other event can
  // cancel it. The native one reads `pressed`, which outlives the lift by PRESS_GRACE_MS (some
  // browsers deliver `contextmenu` on the lift) and no longer: an older tap must not judge a press
  // whose own handlers were not attached yet.
  const startRev = useRef<number | null>(null);
  // The pointer and touch identifiers of the latest press whose start was seen: an end that carries
  // another one belongs to a press this heading did not see begin.
  const ids = useRef<{ pointer?: number; touch?: number }>({});
  // `pointerId` is the press's own; `foreign` marks a record that an end of another press stamped.
  type Press = { rev: number; at: number; endedAt: number | null; pointerId?: number; foreign: boolean };
  const pressed = useRef<Press | null>(null);
  // The presses whose start was seen, by pointer id: with two fingers down the single record above
  // holds only the later one, and the earlier finger's `contextmenu` must still be judged by the
  // scope that finger began in.
  const byPointer = useRef(new Map<number, Press>());
  const pressBegan = () => {
    const p: Press = { rev: getFoldScopeRev(), at: Date.now(), endedAt: null, pointerId: ids.current.pointer, foreign: false };
    pressed.current = p;
  };
  const pointerBegan = (id: number | undefined) => {
    const now = Date.now();
    for (const [k, v] of byPointer.current) if (now - (v.endedAt ?? v.at) > 2 * PRESS_MAX_MS) byPointer.current.delete(k);
    pressBegan();
    if (id !== undefined && pressed.current) byPointer.current.set(id, pressed.current);
  };
  // The end of a touch is the end of the pointer it came with, whose own `pointerup` may not have
  // been seen: the press is looked up by pointer id first, so its record must end too.
  const touchEnded = (e: RTouchEvent) => {
    const mine = sameId(ids.current.touch, e.changedTouches?.[0]?.identifier);
    if (mine !== false) pointerEnded(ids.current.pointer);
    pressEnded(mine);
  };
  const pointerEnded = (id: number | undefined) => {
    const own = id === undefined ? undefined : byPointer.current.get(id);
    if (own && own.endedAt === null) own.endedAt = Date.now();
  };
  /** `mine`: whether the end is the recorded press's own (undefined when an id is missing). */
  const pressEnded = (mine?: boolean) => {
    const p = pressed.current;
    if (!p || p.endedAt !== null) return;
    // Without ids to compare, a record older than PRESS_MAX_MS is taken as no longer anyone's.
    if (mine === undefined && Date.now() - p.at >= PRESS_MAX_MS) {
      pressed.current = null;
      return;
    }
    // Whose end it was cannot be told from a lone `pointerup`: the recorded finger may still be down
    // (another one lifting first) or the record may be an old press's that never reported its end.
    // Both stamp the record, as for any end; one that is not the record's own is marked, and the
    // `contextmenu` that follows says whose it is by its pointer id.
    p.endedAt = Date.now();
    p.foreign = mine === false;
  };
  const sameId = (seen: number | undefined, now: number | undefined) => (seen === undefined || now === undefined ? undefined : seen === now);
  const openArchive = useArchiveStoppedTarget((s) => s.open);
  const open = (g: ActiveGroup, x: number, y: number, from: HTMLElement | null) => setMenu({ groupKey: g.key, kind: g.kind, hint: g.hint, label: g.label, x, y, rev: getFoldScopeRev(), from });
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
  const menuUsable = !!menu && usable(menu.kind, menu.groupKey);
  useEffect(() => {
    if (menu && (!menuUsable || revNow !== menu.rev)) setMenu(null);
  }, [menu, menuUsable, revNow]);
  useDismiss([menuRef], !!menu, () => close());
  // Set before the hook's own layout effect measures it. The fold button moves with the heading.
  const anchorRef = useRef<HTMLElement | null>(null);
  useLayoutEffect(() => {
    anchorRef.current = menu ? foldOf(menu) : null;
  });
  useCloseOnAnchorScroll(anchorRef, !!menu, close);
  useMenuRoving(menuRef, !!menu);
  // An item that turns disabled under the focus (the workspace stopped, the space left the list)
  // drops the keyboard to <body>, where the menu hears no arrow keys.
  // Some engines blur it at once, others only at the next frame, so both are answered. Skipped on
  // the commit that opens the menu: the roving hook focuses the first item there.
  const shownMenu = useRef<OpenMenu | null>(null);
  useLayoutEffect(() => {
    if (shownMenu.current !== menu) {
      shownMenu.current = menu;
      return;
    }
    const el = menuRef.current;
    const at = document.activeElement as HTMLButtonElement | null;
    if (el && at && (at === document.body || (at.disabled && el.contains(at)))) el.querySelector<HTMLElement>(".ui-menu-item:not(:disabled)")?.focus({ preventScroll: true });
  });
  useLayoutEffect(() => {
    if (menu && menuRef.current) placeFixed(menuRef.current, menu.x, menu.y, document.querySelector<HTMLElement>(".app-rail"));
  });

  /** Props for the heading's title row. */
  const bind = (g: ActiveGroup) => {
    if (!usable(g.kind, g.key)) return {};
    const touch = press.props((x, y) => {
      // The timer fires 500 ms after the press began.
      if (startRev.current === getFoldScopeRev()) open(g, x, y, null);
    });
    return {
      ...touch,
      onPointerDown: (e: RPointerEvent) => {
        if (fromPortal(e)) return;
        // A touch press can reach `contextmenu` without a `touchstart` of its own to rely on first.
        if (e.pointerType === "touch") {
          ids.current.pointer = e.pointerId;
          pointerBegan(e.pointerId);
        }
        touch.onPointerDown(e);
      },
      onTouchStart: (e: RTouchEvent) => {
        if (fromPortal(e)) return;
        startRev.current = getFoldScopeRev();
        ids.current.touch = e.changedTouches?.[0]?.identifier;
        pressBegan();
        touch.onTouchStart(e);
      },
      onTouchEnd: (e: RTouchEvent) => {
        touchEnded(e);
        touch.onTouchEnd(e);
      },
      onTouchCancel: (e: RTouchEvent) => {
        touchEnded(e);
        touch.onTouchCancel();
      },
      // Another pointer's end (a mouse button released over the heading) is not the touch's.
      onPointerUp: (e: RPointerEvent) => { if (e.pointerType === "touch") { pointerEnded(e.pointerId); pressEnded(sameId(ids.current.pointer, e.pointerId)); } },
      onPointerCancel: (e: RPointerEvent) => { if (e.pointerType === "touch") { pointerEnded(e.pointerId); pressEnded(sameId(ids.current.pointer, e.pointerId)); } },
      // The lift of a long press can still deliver a click: it must not fold the heading or press
      // the launch button under the finger.
      onClickCapture: (e: RMouseEvent<HTMLElement>) => {
        if (press.clickSwallowed()) {
          e.preventDefault();
          e.stopPropagation();
        }
      },
      onContextMenu: (e: RMouseEvent<HTMLElement>) => {
        if (fromPortal(e)) return;
        press.onContextMenu(e);
        e.preventDefault();
        // A touch-derived one belongs to the press that began it; a mouse right click, and a
        // touch one with no press seen, belong to now.
        const cid = (e.nativeEvent as PointerEvent).pointerId;
        // A press whose start was seen is judged by its own record, whichever finger came later.
        const p = (cid !== undefined ? byPointer.current.get(cid) : undefined) ?? pressed.current;
        // Another press's end stamped this record: a `contextmenu` of a different pointer is not its.
        const theirs = p !== null && p.foreign && cid !== undefined && p.pointerId !== undefined && cid !== p.pointerId;
        const live = p !== null && !theirs && (p.endedAt === null ? Date.now() - p.at < PRESS_MAX_MS : Date.now() - p.endedAt < PRESS_GRACE_MS);
        if ((e.nativeEvent as PointerEvent).pointerType === "touch" && live && p.rev !== getFoldScopeRev()) return;
        open(g, e.clientX, e.clientY, e.currentTarget.querySelector<HTMLElement>(".act-gfold"));
      },
      onKeyDown: (e: RKeyboardEvent<HTMLElement>) => {
        if (fromPortal(e) || !isContextMenuKey(e)) return;
        e.preventDefault();
        const { x, y } = menuAnchor(e.currentTarget);
        open(g, x, y, e.target instanceof HTMLElement ? e.target : null);
      },
    };
  };

  /** Closes the menu and runs `fn`, unless the scope or the conditions moved on since it opened. */
  const run = (m: OpenMenu, fn: () => void) => {
    if (m.rev !== getFoldScopeRev() || !usable(m.kind, m.groupKey)) {
      setMenu(null);
      return;
    }
    // A dialog's focus trap returns focus to whatever holds it now: the heading, not the menu item
    // that is about to unmount.
    foldOf(m)?.focus({ preventScroll: true });
    setMenu(null);
    fn();
  };
  const copy = (value: string, copied: string) => {
    const owner = spacesOwner();
    void copyText(value).then((ok) => {
      if (spacesOwner() === owner) toast(ok ? copied : tr("common.copy_failed"), ok ? { kind: "success" } : { kind: "error" });
    });
  };
  const item = (m: OpenMenu, icon: string, text: string, fn: () => void, disabled = false) => (
    <li role="none">
      <button type="button" className="ui-menu-item" role="menuitem" tabIndex={-1} disabled={disabled} onClick={() => run(m, fn)}>
        <Icon name={icon} /> {text}
      </button>
    </li>
  );
  const spaceItems = (m: OpenMenu) => {
    const sp = space(m.hint);
    return (
      <>
        {item(m, "folder-opened", tr("repo.open_folder"), () => useFilesStore.getState().revealInFiles("spaces/" + m.hint, { focus: true }), !running || !sp)}
        {item(m, "copy", tr("view.copy_path"), () => { if (sp?.dir) copy(sp.dir, tr("gallery.copied_path")); }, !sp?.dir)}
        {item(m, "copy", tr("repo.copy_dir"), () => copy(m.hint, tr("repo.dir_copied", { dir: m.hint })))}
      </>
    );
  };

  const element =
    menu &&
    createPortal(
      <ul className="ui-menu act-gmenu" ref={menuRef} role="menu" aria-label={menu.kind === "space" ? tr("pj.space_actions", { name: menu.label }) : tr("active.menu_label", { repo: menu.label })} onMouseDown={(e) => e.stopPropagation()}
        onKeyDown={(e) => { if (e.key === "Tab") close(); }}>
        {menu.kind === "space"
          ? spaceItems(menu)
          : item(menu, "archive", tr("active.menu_archive_worktrees"), () => openArchive({ groupKey: menu.groupKey, label: menu.label }))}
      </ul>,
      document.body,
    );
  return { bind, element };
}
