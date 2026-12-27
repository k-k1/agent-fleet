// ActiveSpaceLaunch — the Launch split button on an Active space heading: the same ▷ / ▼ as the
// Sessions view's space row, launching into that existing space (useSpaceLaunch). A space is one
// folder, so unlike a repository heading there is no clone to choose first.
import { useEffect, useLayoutEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { useT } from "../../lib/i18n/index.ts";
import { placeFixed } from "../../lib/placeFixed.ts";
import { useCloseOnAnchorScroll } from "../../lib/useCloseOnAnchorScroll.ts";
import { useDismiss } from "../../lib/useDismiss.ts";
import { useMenuRoving } from "../../lib/useMenuRoving.ts";
import { useViewShown } from "../../lib/viewShown.ts";
import { LaunchKindItems, LaunchSplit } from "../repos/LaunchSplit.tsx";
import { useSpaceLaunch, type SpaceLaunchOptions } from "../spaces/useSpaceLaunch.ts";

export type ActiveSpaceLaunchProps = Omit<SpaceLaunchOptions, "anchorRef"> & { label: string };

export function ActiveSpaceLaunch({ label, ...options }: ActiveSpaceLaunchProps) {
  const tr = useT();
  const shown = useViewShown();
  const split = useRef<HTMLDivElement>(null);
  const mainBtn = useRef<HTMLButtonElement>(null);
  const caretBtn = useRef<HTMLButtonElement>(null);
  const menu = useRef<HTMLDivElement>(null);
  const [wanted, setWanted] = useState(false);
  const { kinds, usedUp, hasAgents, canChange, canQuick, launching, unavailable, openLaunch, quick } = useSpaceLaunch({ ...options, anchorRef: split });
  const open = wanted && shown && canQuick;
  const close = () => {
    setWanted(false);
    caretBtn.current?.focus({ preventScroll: true });
  };
  // A menu whose conditions no longer hold (the workspace stopped, the view was hidden) is
  // dropped rather than left to reopen when they come back.
  useEffect(() => {
    if (wanted && !open) setWanted(false);
  }, [wanted, open]);
  useDismiss([split, menu], open, close);
  // Focus goes back to the caret through the cleanup below.
  useCloseOnAnchorScroll(split, open, () => setWanted(false));
  useLayoutEffect(() => {
    const el = menu.current;
    if (!open || !split.current || !el) return;
    const anchor = split.current.getBoundingClientRect();
    placeFixed(el, anchor.right - el.offsetWidth, anchor.bottom + 2, split.current.closest<HTMLElement>(".app-rail"));
  });
  useLayoutEffect(() => {
    if (!open) return;
    return () => {
      // A list update can remove the focused menu item and disable the caret at once.
      const from = caretBtn.current;
      if (!from?.isConnected || document.activeElement !== document.body) return;
      const fallback = from.disabled ? from.closest(".act-gtitle")?.querySelector<HTMLButtonElement>(".act-gfold") : from;
      fallback?.focus({ preventScroll: true });
    };
  }, [open]);
  useMenuRoving(menu, open);

  const launchLabel = tr("pj.space_launch", { name: label });
  return (
    <>
      <LaunchSplit
        running={options.running}
        hasAgents={hasAgents}
        usedUp={usedUp}
        unavailable={unavailable}
        mainLabel={launchLabel}
        splitRef={split}
        mainRef={mainBtn}
        caretRef={caretBtn}
        mainProps={{
          "aria-description": unavailable,
          "aria-haspopup": "dialog",
          ...(canChange && !launching && hasAgents ? { title: launchLabel } : null),
        }}
        // Stays focusable while a launch is pending: a focused button that turns disabled drops
        // the keyboard to <body>, and the form that may follow would have nowhere to return to.
        // The menu cannot open then (canQuick).
        caretDisabled={!canQuick && !launching}
        caretProps={{
          "aria-label": tr("pj.space_quick_launch", { name: label }),
          "aria-description": unavailable,
          "aria-haspopup": "menu",
          "aria-expanded": open,
          "aria-disabled": launching || undefined,
        }}
        onMain={() => {
          setWanted(false);
          // The dialog's focus trap records the element focused now as the one to return to.
          mainBtn.current?.focus({ preventScroll: true });
          openLaunch();
        }}
        onCaret={() => {
          if (open) close();
          else setWanted(true);
        }}
      />
      {open && createPortal(
        <div className="ui-menu launch-menu" ref={menu} role="menu" aria-label={tr("repo.quick_launch")} onMouseDown={(e) => e.stopPropagation()}
          onKeyDown={(e) => { if (e.key === "Tab") close(); }}>
          <LaunchKindItems menu kinds={kinds} usedUp={usedUp} onPick={(kind, newPane) => { close(); void quick(kind, newPane); }} />
        </div>,
        document.body,
      )}
    </>
  );
}
