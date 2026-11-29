import { useLayoutEffect, useRef, useState, type ReactNode, type Ref } from "react";
import { Icon } from "../../../ui/Icon.tsx";
import { t as tr } from "../../../lib/i18n/index.ts";
import { readLS, writeLS } from "../transcript/blocks.tsx";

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
  useLayoutEffect(() => {
    const list = listRef.current;
    if (wasOpen.current && !open && list && list.contains(document.activeElement)) toggleRef.current?.focus();
    wasOpen.current = open;
  }, [open]);
  const toggle = () => {
    const next = !open;
    choices.current.set(key, next);
    if (key) writeLS(key, next ? "1" : "0");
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
