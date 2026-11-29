import { useState, type ReactNode } from "react";
import { Icon } from "../../../ui/Icon.tsx";
import { t as tr } from "../../../lib/i18n/index.ts";
import { readLS, writeLS } from "../transcript/blocks.tsx";

/** Without a stored choice a panel is open up to this many items and collapsed above it. */
export const PANEL_OPEN_MAX_ITEMS = 2;

/** usePanelOpen is a panel's open/closed state. The member's choice wins and is kept per session
 *  in localStorage (like the ToDo checklist); with none, the panel is open while it has few
 *  items. The default is derived from the live count, so a new item never opens a panel the
 *  member folded, and growing past the limit never opens one either. Without a session (tests,
 *  a viewer with no session) nothing is stored. */
export function usePanelOpen(storageKey: string, session: string | undefined, count: number) {
  const key = session ? `${storageKey}.${session}` : "";
  const read = (): boolean | null => {
    const v = key ? readLS(key) : null;
    return v === "1" ? true : v === "0" ? false : null;
  };
  const [state, setState] = useState<{ key: string; choice: boolean | null }>(() => ({ key, choice: read() }));
  // The same component instance can be handed another session: re-read that session's choice.
  const choice = state.key === key ? state.choice : read();
  if (state.key !== key) setState({ key, choice });
  const open = choice ?? count <= PANEL_OPEN_MAX_ITEMS;
  const toggle = () => {
    const next = !open;
    setState({ key, choice: next });
    if (key) writeLS(key, next ? "1" : "0");
  };
  return { open, toggle };
}

/** PanelToggle is the one-line header of a collapsible panel: a disclosure button holding the
 *  icon, the live count text and, when something needs attention, a warning mark that stays
 *  visible while the panel is folded. */
export function PanelToggle({
  open,
  onToggle,
  controls,
  icon,
  msgClass,
  children,
  attention,
}: {
  open: boolean;
  onToggle: () => void;
  controls: string;
  icon: string;
  msgClass: string;
  children: ReactNode;
  /** Words for the warning mark; absent means nothing needs attention. */
  attention?: string;
}) {
  return (
    <button
      type="button"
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
