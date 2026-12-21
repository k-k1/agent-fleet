// useFocusTrap — keep the keyboard inside the dialog on top and restore focus to the opener on
// close (docs: keymap redesign P3). Complements useEscLayer (Esc close) and useBackClose (device
// back). Keyboard-only users can't fall out of a dialog into the dialog or page behind it, and
// closing returns them to where they were.
//
// Initial focus is DESKTOP-ONLY: on touch, focusing would pop the soft keyboard, so we
// leave it to the user's tap (mirrors ui/Modal's existing coarse-pointer blur).
import { useEffect, useRef } from "react";
import type { RefObject } from "react";
import { coarsePointer } from "./device.ts";

const FOCUSABLE =
  'a[href], button:not([disabled]), input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])';

interface Trap {
  container: HTMLElement;
  opener: HTMLElement | null;
  /** The control last focused inside, to go back to when a lock lifts. */
  last: HTMLElement | null;
  locked: boolean;
  /** Set by a lock, cleared once focus has gone back: a lock can lift under another dialog. */
  restorePending: boolean;
}

// Open dialogs in mount order.
const traps: Trap[] = [];
const dialogOpenListeners = new Set<() => void>();

export function hasOpenDialog(): boolean {
  return traps.length > 0;
}

export function subscribeDialogOpen(listener: () => void): () => void {
  dialogOpenListeners.add(listener);
  return () => { dialogOpenListeners.delete(listener); };
}

// The dialog the user sees on top. A confirm's layer covers every modal whatever order they
// mounted in (ui.css); within a layer the later mount is above.
function topTrap(): Trap | undefined {
  for (let i = traps.length - 1; i >= 0; i--) {
    if (traps[i].container.closest(".ui-confirm-backdrop")) return traps[i];
  }
  return traps[traps.length - 1];
}

function usable(el: HTMLElement): boolean {
  return el.isConnected && !el.matches(":disabled") && !el.closest("[inert]");
}

function focusable(root: HTMLElement): HTMLElement[] {
  // offsetParent is null for display:none subtrees — filter those out so Tab doesn't
  // land on a hidden control. (position:fixed elements report null too, but dialog
  // contents aren't fixed.) A locked dialog's controls still match the selector from inside
  // their inert subtree; counting them would let the browser's own Tab walk out of the dialog.
  return Array.from(root.querySelectorAll<HTMLElement>(FOCUSABLE)).filter(
    (el) =>
      (el.offsetParent !== null || el === document.activeElement) && !el.matches(":disabled") && !el.closest("[inert]"),
  );
}

// Focus the remembered control, else the first usable `[data-autofocus]` one (e.g. a confirm dialog's primary
// action, so Space/Enter can fire it without Tabbing), else the first, else the container. A
// hidden control passes every attribute check and silently ignores focus(), so see that it landed.
function focusInside(trap: Trap, options?: FocusOptions): void {
  const { container, last } = trap;
  if (trap.locked) {
    container.focus(options);
    return;
  }
  const marked = container.querySelectorAll<HTMLElement>("[data-autofocus]");
  for (const el of [last, ...marked, ...focusable(container)]) {
    if (!el || !container.contains(el) || !usable(el)) continue;
    el.focus(options);
    if (document.activeElement === el) return;
  }
  container.focus(options);
}

// Once a lock is over and the dialog is on top, put focus back where the request took it from.
function settle(trap: Trap): void {
  if (!trap.restorePending || trap.locked || topTrap() !== trap) return;
  trap.restorePending = false;
  if (coarsePointer()) return;
  const el = document.activeElement;
  // Anything else means the caller already put focus where it wants it.
  if (el === trap.container || el === document.body) focusInside(trap, { preventScroll: true });
}

// Match the surfaces layered above the backdrop in CSS. A body portal or ARIA dialog role
// alone says nothing about paint order (the command palette sits below both dialog layers).
function isBehind(el: Element | null, top: Trap): boolean {
  if (!el || el === document.body || el === document.documentElement) return true;
  if (top.container.contains(el)) return false;
  if (traps.some((t) => t.container.contains(el))) return true;
  if (el.closest(".ui-toasts, .mcp-oauth-return, body > :is(.ui-menu, .port-menu)")) return false;
  if (el.closest("body > .mirror-lightbox.over-modal") && !top.container.closest(".ui-confirm-backdrop")) return false;
  return true;
}

// Capture phase on document: a key aimed behind the dialog is taken before any handler there.
function onKeyBehind(e: KeyboardEvent): void {
  if (e.key !== "Tab" && e.key !== "Enter" && e.key !== " ") return;
  const top = topTrap();
  const el = e.target instanceof Element ? e.target : null;
  // A locked dialog keeps these wherever they land inside it: a portal's keys bubble through React
  // to the element that rendered it (maybe the dialog underneath), and a link in the text is
  // not something a disabled fieldset disables.
  if (!top || !((top.locked && !!el && top.container.contains(el)) || isBehind(el, top))) return;
  // Enter / Space on <body> activate nothing; other listeners may still want them.
  if (e.key !== "Tab" && (!el || el === document.body)) return;
  e.preventDefault();
  e.stopPropagation();
  const items = e.key === "Tab" && !top.locked ? focusable(top.container) : [];
  (items[e.shiftKey ? items.length - 1 : 0] ?? top.container).focus();
}

// A dialog underneath can focus itself late (a deferred autofocus); that goes back to the top one.
// Not on touch, where a focus() of ours could pop the soft keyboard.
function onFocusBehind(e: FocusEvent): void {
  const top = topTrap();
  const el = e.target as Node;
  if (!top || coarsePointer() || top.container.contains(el)) return;
  if (traps.some((t) => t.container.contains(el))) focusInside(top);
}

/** `locked` = a request is in flight and the dialog's controls are disabled: focus waits on the
 *  container itself (which therefore needs a tabindex) and goes back when the lock lifts. */
export function useFocusTrap(ref: RefObject<HTMLElement | null>, active = true, locked = false): void {
  const trapRef = useRef<Trap | null>(null);
  const lockedRef = useRef(locked);
  lockedRef.current = locked;
  useEffect(() => {
    if (!active) return;
    const container = ref.current;
    if (!container) return;
    const opener = document.activeElement as HTMLElement | null;
    const trap: Trap = {
      container,
      opener,
      last: opener !== container && container.contains(opener) ? opener : null,
      locked: lockedRef.current,
      restorePending: false,
    };
    trapRef.current = trap;
    if (traps.push(trap) === 1) {
      document.addEventListener("keydown", onKeyBehind, true);
      document.addEventListener("focusin", onFocusBehind);
      for (const listener of dialogOpenListeners) {
        try {
          listener();
        } catch (error) {
          // A subscriber must not prevent the effect from registering its cleanup.
          console.warn("[focusTrap] dialog-open listener failed", error);
        }
      }
    }

    const onFocus = (e: FocusEvent) => {
      if (e.target !== container) trap.last = e.target as HTMLElement;
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== "Tab") return;
      const items = focusable(container);
      if (items.length === 0) {
        e.preventDefault();
        return;
      }
      const first = items[0];
      const last = items[items.length - 1];
      const el = document.activeElement;
      // The container itself is an edge too: Shift+Tab from it would otherwise leave backwards.
      const outside = el === container || !container.contains(el);
      if (e.shiftKey) {
        if (el === first || outside) {
          e.preventDefault();
          last.focus();
        }
      } else if (el === last || outside) {
        e.preventDefault();
        first.focus();
      }
    };
    container.addEventListener("focusin", onFocus);
    container.addEventListener("keydown", onKey);

    // Give the dialog focus so Tab has somewhere to cycle from — unless a child
    // already grabbed it (autoFocus) or we're on touch. One that mounts behind a confirm takes
    // nothing, and hands back what a child's autoFocus took.
    if (!coarsePointer()) {
      const top = topTrap()!;
      const el = document.activeElement;
      if (top === trap) {
        if (!container.contains(el)) focusInside(trap);
      } else if (el === document.body || container.contains(el)) {
        focusInside(top);
      }
    }

    return () => {
      container.removeEventListener("focusin", onFocus);
      container.removeEventListener("keydown", onKey);
      const wasTop = topTrap() === trap;
      traps.splice(traps.indexOf(trap), 1);
      if (traps.length === 0) {
        document.removeEventListener("keydown", onKeyBehind, true);
        document.removeEventListener("focusin", onFocusBehind);
      }
      trapRef.current = null;
      // A dialog opened from this one must not lose its way back when this one goes first.
      for (const t of traps) if (t.opener && container.contains(t.opener)) t.opener = trap.opener;
      if (coarsePointer()) return;
      const next = topTrap();
      // Closed under another dialog: focus stays with the one on top, or goes back to it.
      if (!wasTop) {
        const el = document.activeElement;
        if (next && (el === document.body || container.contains(el))) focusInside(next);
        return;
      }
      // Return focus to whoever opened the dialog, if it's still around.
      if (trap.opener && document.contains(trap.opener)) trap.opener.focus?.();
      if (!next) return;
      // The opener can be gone or disabled by now; keep the keyboard in the dialog underneath.
      // An opener above it (a toast's button) keeps the focus it just got back.
      if (isBehind(document.activeElement, next)) next.container.focus();
      settle(next);
    };
  }, [active, ref]);

  // Declared after the trap's effect, so the trap exists when this runs on mount.
  useEffect(() => {
    const trap = trapRef.current;
    if (!trap) return;
    const { container } = trap;
    trap.locked = locked;
    if (!locked) {
      settle(trap);
      return;
    }
    trap.restorePending = true;
    const el = document.activeElement;
    // Park focus if the lock disables the focused control. On touch, focus outside the
    // dialog can still be on its opener, where opening the dialog deliberately left it.
    if (topTrap() === trap && (container.contains(el) || (!coarsePointer() && isBehind(el, trap)))) {
      container.focus({ preventScroll: true });
    }
  }, [active, locked]);
}
