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
  wasLocked: boolean;
}

// Open dialogs in mount order.
const traps: Trap[] = [];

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
    (el) => (el.offsetParent !== null || el === document.activeElement) && !el.closest("[inert]"),
  );
}

// A `[data-autofocus]` descendant (e.g. a confirm dialog's primary action) wins over the plain
// first-focusable fallback, so Space/Enter can fire it without Tabbing.
function initialFocus(container: HTMLElement): HTMLElement {
  const marked = container.querySelector<HTMLElement>("[data-autofocus]");
  return (marked && usable(marked) ? marked : focusable(container)[0]) ?? container;
}

// Whether a key aimed at el belongs to nothing above the dialog on top: focus was lost to <body>,
// sits in a dialog underneath, or in the page. Popovers and menus portaled to <body>, toasts and
// overlays that call themselves dialogs are above it and keep their keys.
function isBehind(el: Element | null, top: Trap): boolean {
  if (!el || el === document.body || el === document.documentElement) return true;
  if (top.container.contains(el)) return false;
  if (traps.some((t) => t.container.contains(el))) return true;
  return !!document.getElementById("root")?.contains(el) && !el.closest('[role="dialog"], .ui-toasts');
}

// Capture phase on document: a key aimed behind the dialog is taken before any handler there.
function onKeyBehind(e: KeyboardEvent): void {
  if (e.key !== "Tab" && e.key !== "Enter" && e.key !== " ") return;
  const top = topTrap();
  const el = e.target instanceof Element ? e.target : null;
  if (!top || !isBehind(el, top)) return;
  // Enter / Space on <body> activate nothing; other listeners may still want them.
  if (e.key !== "Tab" && (!el || el === document.body)) return;
  e.preventDefault();
  e.stopPropagation();
  const items = e.key === "Tab" ? focusable(top.container) : [];
  (items[e.shiftKey ? items.length - 1 : 0] ?? top.container).focus();
}

/** `locked` = a request is in flight and the dialog's controls are disabled: focus waits on the
 *  container itself (which therefore needs a tabindex) and goes back when the lock lifts. */
export function useFocusTrap(ref: RefObject<HTMLElement | null>, active = true, locked = false): void {
  const trapRef = useRef<Trap | null>(null);
  useEffect(() => {
    if (!active) return;
    const container = ref.current;
    if (!container) return;
    const opener = document.activeElement as HTMLElement | null;
    const trap: Trap = {
      container,
      opener,
      last: opener !== container && container.contains(opener) ? opener : null,
      wasLocked: false,
    };
    trapRef.current = trap;
    if (traps.push(trap) === 1) document.addEventListener("keydown", onKeyBehind, true);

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
    // already grabbed it (autoFocus) or we're on touch.
    if (!coarsePointer() && !container.contains(document.activeElement)) initialFocus(container).focus?.();

    return () => {
      container.removeEventListener("focusin", onFocus);
      container.removeEventListener("keydown", onKey);
      const wasTop = topTrap() === trap;
      traps.splice(traps.indexOf(trap), 1);
      if (traps.length === 0) document.removeEventListener("keydown", onKeyBehind, true);
      trapRef.current = null;
      // A dialog opened from this one must not lose its way back when this one goes first.
      for (const t of traps) if (t.opener && container.contains(t.opener)) t.opener = trap.opener;
      // Closed under another dialog: focus stays with the one on top.
      if (!wasTop || coarsePointer()) return;
      // Return focus to whoever opened the dialog, if it's still around.
      if (trap.opener && document.contains(trap.opener)) trap.opener.focus?.();
      // The opener can be gone or disabled by now; keep the keyboard in the dialog underneath.
      const next = topTrap();
      if (next && !next.container.contains(document.activeElement)) next.container.focus();
    };
  }, [active, ref]);

  // Declared after the trap's effect, so the trap exists when this runs on mount.
  useEffect(() => {
    const trap = trapRef.current;
    if (!trap) return;
    const { container } = trap;
    if (locked) {
      trap.wasLocked = true;
      const el = document.activeElement;
      // The focused control is about to be disabled, which would drop focus to <body>.
      if (topTrap() === trap && (container.contains(el) || isBehind(el, trap))) {
        container.focus({ preventScroll: true });
      }
      return;
    }
    if (!trap.wasLocked) return;
    trap.wasLocked = false;
    if (topTrap() !== trap || coarsePointer()) return;
    const el = document.activeElement;
    // Anything else means the caller already put focus where it wants it.
    if (el !== container && el !== document.body) return;
    const back = trap.last && container.contains(trap.last) && usable(trap.last) ? trap.last : initialFocus(container);
    back.focus({ preventScroll: true });
  }, [active, locked]);
}
