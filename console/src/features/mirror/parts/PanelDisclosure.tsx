import { useLayoutEffect, useRef, useState, type ReactNode, type Ref } from "react";
import { Icon } from "../../../ui/Icon.tsx";
import { t as tr } from "../../../lib/i18n/index.ts";

// Not transcript/blocks.tsx's readLS: importing that pulls the settings store in, and the node-project
// tests of these panels' pure helpers run without a localStorage at import time.
function readLS(key: string): string | null {
  try {
    return localStorage.getItem(key);
  } catch {
    return null;
  }
}

/** Without a stored choice a panel is open up to this many items and collapsed above it. */
export const PANEL_OPEN_MAX_ITEMS = 2;

/** usePanelOpen is a panel's open/closed state. The member's choice wins and is kept per session
 *  in localStorage (like the ToDo checklist); with none, the panel is open while it has few
 *  items. The default is derived from the live count, so a new item never opens a panel the
 *  member folded, and growing past the limit never opens one either. Choices are also held in
 *  memory per session key, so a write the storage refuses still wins when the member comes back
 *  to that session. Without a session (tests, a viewer with no session) nothing is stored.
 *
 *  When the panel folds by itself (the count grew) while focus is inside its list, focus moves
 *  to the toggle: a hidden row would otherwise drop the keyboard position. Attach `listRef` to
 *  the list and `toggleRef` to the toggle button. */
export function usePanelOpen(storageKey: string, session: string | undefined, count: number) {
  const key = session ? `${storageKey}.${session}` : "";
  const choices = useRef(new Map<string, boolean>());
  const [, bump] = useState(0);
  const listRef = useRef<HTMLElement | null>(null);
  const toggleRef = useRef<HTMLButtonElement | null>(null);
  let choice = choices.current.get(key);
  if (key && choice === undefined) {
    const v = readLS(key);
    if (v === "1" || v === "0") choice = v === "1";
  }
  const open = choice ?? count <= PANEL_OPEN_MAX_ITEMS;
  const wasOpen = useRef(open);
  // Read before React commits: an update that removes the focused row and folds the panel together
  // would otherwise leave nothing in the list to find focus in by the time the layout effect runs.
  const focusInList = useRef(false);
  const list = listRef.current;
  focusInList.current = !!list && list.contains(document.activeElement);
  useLayoutEffect(() => {
    if (wasOpen.current && !open && focusInList.current) toggleRef.current?.focus();
    wasOpen.current = open;
    focusInList.current = false;
  }, [open]);
  const toggle = () => {
    const next = !open;
    // A saved choice is read back from storage, so another tab's later save is seen when this
    // session comes back; only a choice storage refused (or one with no key) lives in memory.
    let saved = false;
    if (key) {
      try {
        localStorage.setItem(key, next ? "1" : "0");
        saved = true;
      } catch {
        /* storage unavailable: the in-memory choice below stands in */
      }
    }
    if (saved) choices.current.delete(key);
    else choices.current.set(key, next);
    bump((n) => n + 1);
  };
  return { open, toggle, listRef, toggleRef };
}

/** PanelToggle is the one-line header of a collapsible panel: a disclosure button holding the
 *  icon, the live count text and, when something needs attention, a warning mark that stays
 *  visible while the panel is folded. */
export function PanelToggle({
  open,
  onToggle,
  controls,
  buttonRef,
  icon,
  msgClass,
  children,
  attention,
}: {
  open: boolean;
  onToggle: () => void;
  controls: string;
  buttonRef: Ref<HTMLButtonElement>;
  icon: string;
  msgClass: string;
  children: ReactNode;
  /** Words for the warning mark; absent means nothing needs attention. */
  attention?: string;
}) {
  return (
    <button
      type="button"
      ref={buttonRef}
      className="mirror-panel-toggle"
      aria-expanded={open}
      aria-controls={controls}
      title={open ? tr("mirror.panel_collapse") : tr("mirror.panel_expand")}
      onClick={onToggle}
    >
      <Icon name={icon} />
      <span className={msgClass}>{children}</span>
      {attention && (
        <span className="mirror-panel-attention" role="img" aria-label={attention} title={attention}>
          <Icon name="warning" />
        </span>
      )}
      <Icon name={open ? "chevron-down" : "chevron-right"} />
    </button>
  );
}
