// Modal — the shared dialog shell: backdrop, centered panel, header with title +
// close. Backdrop click / Escape close unless `lockClose` (an operation in
// flight — the contents go inert, the panel keeps the focus and the close button
// becomes a spinner). Pass
// `as="form"` + onSubmit for form dialogs. Port of the old components/Modal.
import { useEffect, useId, useRef } from "react";
import { createPortal } from "react-dom";
import type { ReactNode, MouseEvent, FormEvent } from "react";
import { Icon } from "./Icon.tsx";
import { IconButton } from "./Button.tsx";
import { useT } from "../lib/i18n/index.ts";
import { coarsePointer } from "../lib/device.ts";
import { useEscLayer } from "../lib/escLayer.ts";
import { useBackClose } from "../lib/backClose.ts";
import { useFocusTrap } from "../lib/focusTrap.ts";
import { useBackdropClose } from "../lib/backdropClose.ts";

const swallow = () => {};
const holdBack = () => "hold" as const;

interface ModalProps {
  title?: ReactNode;
  /** The whole head, for a surface that has a bar of its own (the settings screen). It takes the
   * place of the title and the close button, so it has to offer the way out, and `label` names the
   * dialog. */
  head?: ReactNode;
  label?: string;
  onClose?: () => void;
  className?: string;
  as?: "div" | "form";
  onSubmit?: (e: FormEvent) => void;
  lockClose?: boolean;
  /** With `lockClose`, keep this dialog's Escape and back layers (swallowing the keys) instead of
   * dropping them: dropped, the keys fall to the dialog underneath, which closes with whatever
   * the locked one was holding. Use it for a dialog stacked on another that must not close. */
  holdKeys?: boolean;
  /** Disable the throwaway browser-history entry for dialogs that themselves
   * arbitrate layout history (the dirty editor guard). */
  backClose?: boolean;
  /** What the device's Back does instead of `onClose`, for a dialog with a popover of its own
   * open over it: answer "hold" to keep the dialog (the popover took the press). Esc and the
   * backdrop still use `onClose`. */
  onBack?: () => void | "hold";
  children?: ReactNode;
}

export function Modal({
  title,
  head,
  label,
  onClose,
  className = "",
  as = "div",
  onSubmit,
  lockClose = false,
  holdKeys = false,
  backClose = true,
  onBack,
  children,
}: ModalProps) {
  const tr = useT();
  // Esc closes (unless an operation is in flight) — layered, so with a confirm
  // dialog open above this modal, Esc peels the confirm first, not both at once.
  const holding = lockClose && holdKeys;
  useEscLayer(holding ? swallow : onClose, !lockClose || holdKeys);
  // The device/browser back button (and back-swipe) closes the modal too, instead
  // of navigating the page away — same layered peel as Esc.
  useBackClose(holding ? holdBack : (onBack ?? onClose), (!lockClose || holdKeys) && backClose);

  // On touch devices, undo any child's autoFocus once the panel mounts so opening a
  // dialog doesn't pop the soft keyboard (GBoard) — the user usually reviews/taps
  // before typing. autoFocus is applied synchronously on mount, so this effect (which
  // runs after) blurs whatever landed inside. Desktop keeps autofocus for keyboard flow.
  const panelRef = useRef<HTMLElement>(null);
  useEffect(() => {
    if (!coarsePointer()) return;
    const el = document.activeElement as HTMLElement | null;
    if (el && panelRef.current?.contains(el)) el.blur();
  }, []);
  // Trap Tab inside the dialog (keyboard-only users can't fall out behind it) and
  // restore focus to the opener on close. Active for the whole mount (not tied to
  // lockClose): a locked dialog keeps the trap, with focus on the panel itself.
  // Desktop-only initial focus (see the hook).
  useFocusTrap(panelRef, true, lockClose);
  const titleId = useId();
  const backdrop = useBackdropClose(onClose, !lockClose);

  const Panel = as;
  const panelProps: Record<string, unknown> = {
    ref: panelRef,
    className: ("ui-modal " + className).trim(),
    onClick: (e: MouseEvent) => e.stopPropagation(),
    role: "dialog",
    "aria-modal": true,
    // Programmatic-focus fallback for the trap when the dialog has no focusable child,
    // and where focus waits while the dialog is locked.
    tabIndex: -1,
  };
  if (title) panelProps["aria-labelledby"] = titleId;
  else if (label) panelProps["aria-label"] = label;
  if (as === "form") panelProps.onSubmit = onSubmit;
  // Portal to <body>: many modals are mounted deep inside the left rail sections,
  // and on mobile the rail is an off-canvas drawer with `transform: translateX()`.
  // A transformed ancestor becomes the containing block for position:fixed, which
  // would trap the backdrop/panel inside the ~320px drawer instead of the viewport.
  // Rendering at body decouples the modal from wherever it's invoked. Context
  // (stores / toast / confirm) still flows through — portals preserve the React tree.
  return createPortal(
    // Stop contextmenu bubbling past the backdrop: a modal may render inside an
    // element with its own onContextMenu (e.g. a repo row's right-click menu).
    <div
      className="ui-modal-backdrop"
      {...backdrop}
      onContextMenu={(e) => e.stopPropagation()}
    >
      <Panel {...panelProps}>
        {head ?? (
          <header className="ui-modal-head">
            <h3 className="ui-modal-title" id={titleId}>{title}</h3>
            {lockClose ? (
              <Icon name="loading" spin title={tr("ui.processing")} />
            ) : (
              <IconButton icon="close" label={tr("ui.close")} onClick={onClose} />
            )}
          </header>
        )}
        {/* The contents are disabled, not the panel: an inert panel cannot hold focus, and Tab
            then walks into whatever is behind the dialog. React 19: `inert` is a boolean prop.
            display:contents (ui.css) leaves the head / body / foot layout to the panel. */}
        <div className="ui-modal-lock" inert={lockClose}>
          {children}
        </div>
      </Panel>
    </div>,
    document.body,
  );
}
