import { useLayoutEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { copyText } from "../../lib/clipboard.ts";
import { useT } from "../../lib/i18n/index.ts";
import { placeFixed } from "../../lib/placeFixed.ts";
import { shellPlaceKey } from "../../lib/project.ts";
import { useCloseOnAnchorScroll } from "../../lib/useCloseOnAnchorScroll.ts";
import { useDismiss } from "../../lib/useDismiss.ts";
import { useLongPressMenu } from "../../lib/useLongPressMenu.ts";
import { useMenuRoving } from "../../lib/useMenuRoving.ts";
import { useViewShown } from "../../lib/viewShown.ts";
import { Icon } from "../../ui/Icon.tsx";
import { useToast } from "../../ui/ToastProvider.tsx";
import { useFilesStore } from "../files/store.ts";
import { LaunchKindItems, LaunchSplit } from "../repos/LaunchSplit.tsx";
import type { QuickLaunch } from "../repos/useQuickLaunch.ts";
import type { RepoRailContext } from "../repos/useRepoRail.ts";
import type { Space } from "../spaces/store.ts";
import { useSpaceLaunch } from "../spaces/useSpaceLaunch.ts";
import { TerminalChip } from "../terminals/TerminalChip.tsx";

interface SpaceRowProps {
  folder: string;
  label: string;
  space?: Space;
  owner: string;
  level: number;
  owns: string;
  ctx: RepoRailContext;
  quickLaunch: QuickLaunch;
  onRename: () => void;
  onDelete: () => void;
}

type RowMenu = { kind: "quick" | "actions"; opener: HTMLElement; point?: { x: number; y: number } };

export function SpaceRow({ folder, label, space, owner, level, owns, ctx, quickLaunch, onRename, onDelete }: SpaceRowProps) {
  const tr = useT();
  const toast = useToast();
  const shown = useViewShown();
  const rowRef = useRef<HTMLDivElement>(null);
  const caretRef = useRef<HTMLButtonElement>(null);
  const menuRef = useRef<HTMLDivElement>(null);
  const [menu, setMenu] = useState<RowMenu | null>(null);
  const longPress = useLongPressMenu();
  const { kinds, usedUp, hasAgents, canChange, canQuick, launching, unavailable, stillHere, openLaunch, quick } = useSpaceLaunch({
    folder, space, owner, running: ctx.running, launchKinds: ctx.launchKinds, access: ctx.access, quickLaunch, anchorRef: rowRef,
  });
  const quickOpen = shown && menu?.kind === "quick" && canQuick;
  const actionsOpen = shown && menu?.kind === "actions";
  const open = quickOpen || actionsOpen;
  const menuLabel = tr("pj.space_actions", { name: label });
  const close = () => {
    if (menuRef.current?.contains(document.activeElement)) menu?.opener.focus({ preventScroll: true });
    setMenu(null);
  };
  useDismiss([rowRef, menuRef], open, close);
  useCloseOnAnchorScroll(caretRef, quickOpen, close);
  useCloseOnAnchorScroll(rowRef, actionsOpen, close);
  useMenuRoving(menuRef, quickOpen);
  useMenuRoving(menuRef, actionsOpen);
  useLayoutEffect(() => {
    const el = menuRef.current;
    if (!el || !open || !menu) return;
    const anchor = menu.opener.getBoundingClientRect();
    const { x, y } = menu.point ?? { x: anchor.right - el.offsetWidth, y: anchor.bottom + 2 };
    placeFixed(el, x, y, rowRef.current?.closest<HTMLElement>(".app-rail"));
  });
  useLayoutEffect(() => {
    // The rail can hide this row without unmounting it. Drop its portal and its open state.
    if (menu && !open) {
      if (shown && document.activeElement === document.body) rowRef.current?.focus({ preventScroll: true });
      setMenu(null);
    }
  }, [menu, open, shown]);

  const copy = (value: string, copied: string) => {
    void copyText(value).then((ok) => {
      if (stillHere()) toast(ok ? copied : tr("common.copy_failed"), ok ? { kind: "success" } : { kind: "error" });
    });
  };
  const runAction = (action: () => void) => {
    close();
    if (stillHere()) action();
  };
  const launchLabel = tr("pj.space_launch", { name: label });

  return (
    <>
      <div
        className="space-group-row"
        ref={rowRef}
        role="treeitem"
        aria-label={label}
        aria-level={level}
        aria-expanded={owns ? true : undefined}
        aria-owns={owns || undefined}
        aria-haspopup="menu"
        tabIndex={-1}
        data-rail-row=""
        title={space?.dir || tr("pj.space_folder_hint", { folder })}
        // iOS Safari fires no contextmenu on a long press, and this row has no overflow button.
        {...longPress.props((x, y) => {
          const el = rowRef.current;
          if (el) setMenu({ kind: "actions", opener: el, point: { x, y } });
        })}
        // A fired long press must not also press the launch button it started on.
        onClickCapture={(e) => {
          if (!longPress.clickSwallowed()) return;
          e.preventDefault();
          e.stopPropagation();
        }}
        onContextMenu={(e) => {
          longPress.onContextMenu(e);
          e.preventDefault();
          e.currentTarget.focus({ preventScroll: true });
          setMenu({ kind: "actions", opener: e.currentTarget, point: { x: e.clientX, y: e.clientY } });
        }}
      >
        <Icon name="folder" />
        <span className="space-group-name">{label}</span>
        <TerminalChip groupKey={shellPlaceKey({ kind: "space", folder })} />
        <div className={"space-group-launch" + (quickOpen ? " space-group-launch--open" : "")}>
          <LaunchSplit
            running={ctx.running}
            hasAgents={hasAgents}
            usedUp={usedUp}
            unavailable={unavailable}
            mainLabel={launchLabel}
            mainProps={{
              "aria-haspopup": "dialog",
              ...(canChange && !launching && hasAgents ? { title: launchLabel } : null),
            }}
            caretRef={caretRef}
            // Stays focusable while a launch is pending: a focused button that turns disabled
            // drops the keyboard to <body>. The menu cannot open then (canQuick).
            caretDisabled={!canQuick && !launching}
            caretProps={{
              "aria-label": tr("repo.quick_launch"),
              "aria-description": unavailable,
              "aria-haspopup": "menu",
              "aria-expanded": quickOpen,
              "aria-disabled": launching || undefined,
            }}
            onMain={() => {
              close();
              openLaunch();
            }}
            onCaret={() => {
              if (quickOpen) close();
              else if (canQuick && caretRef.current) setMenu({ kind: "quick", opener: caretRef.current });
            }}
          />
        </div>
      </div>
      {open && createPortal(
        <div
          className="ui-menu"
          ref={menuRef}
          role="menu"
          aria-label={quickOpen ? tr("repo.quick_launch") : menuLabel}
          onKeyDown={(e) => { if (e.key === "Tab") close(); }}
        >
          {quickOpen ? (
            <LaunchKindItems menu kinds={kinds} usedUp={usedUp} onPick={(kind, split) => { close(); void quick(kind, split); }} />
          ) : (
            <>
              <button type="button" className="ui-menu-item" role="menuitem" tabIndex={-1} disabled={!canChange}
                onClick={() => runAction(() => useFilesStore.getState().revealInFiles("spaces/" + folder, { focus: true }))}>
                <Icon name="folder-opened" /> {tr("repo.open_folder")}
              </button>
              <button type="button" className="ui-menu-item" role="menuitem" tabIndex={-1} disabled={!space?.dir}
                onClick={() => runAction(() => { if (space?.dir) copy(space.dir, tr("gallery.copied_path")); })}>
                <Icon name="copy" /> {tr("view.copy_path")}
              </button>
              <button type="button" className="ui-menu-item" role="menuitem" tabIndex={-1}
                onClick={() => runAction(() => copy(folder, tr("repo.dir_copied", { dir: folder })))}>
                <Icon name="copy" /> {tr("repo.copy_dir")}
              </button>
              <div className="ui-menu-sep" role="separator" />
              <button type="button" className="ui-menu-item" role="menuitem" tabIndex={-1} disabled={!canChange}
                onClick={() => runAction(onRename)}>
                <Icon name="edit" /> {tr("pj.space_rename")}
              </button>
              <button type="button" className="ui-menu-item danger" role="menuitem" tabIndex={-1} disabled={!canChange}
                onClick={() => runAction(onDelete)}>
                <Icon name="trash" /> {tr("pj.space_delete")}
              </button>
            </>
          )}
        </div>,
        document.body,
      )}
    </>
  );
}
