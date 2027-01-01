// Touch horizontal-swipe recognition — opening/closing the left pane, and rotating
// through running sessions (right = the row below in the rail, left = above).
//
// The recognition logic lives here rather than in an App.tsx useEffect so it can be
// tested: phone gestures can only be tried on a real device, but the decisions themselves
// (which direction, which distance, which state fires what) run in jsdom given nothing
// but window events. Screen-state reads and side effects are injected via SwipeSurfaces,
// so this module imports no store.
//
// Rules:
// - Phone (<=760px): the left pane is an off-canvas drawer. Closed -> swipe right from
//   the left third opens it; open -> swipe left closes it. While the drawer is closed a
//   horizontal swipe advances/rewinds the running session by one.
// - A rightward swipe starting at the left edge belongs to the drawer (that is where the
//   rail is pulled out from). In the ordering below it settles on the 50px drawer branch
//   first and never reaches the 70px rotate threshold, so moving down with a rightward
//   swipe only works when the gesture starts away from the edge.
// - Opening is subject to the same guard as rotating (swipeGuard.ts): a surface that pans
//   sideways owns the gesture. A Markdown table on a phone spans the full width, so its
//   left end sits inside the edge zone and scrolling it back to column 1 used to pull the
//   left pane out. Closing is not guarded where the open drawer's backdrop covers the content,
//   so the gesture can no longer start on a scroller behind it; beside a docked rail it is.
// - Tablet (>760px and touch): the same edge swipe shows the desktop rail as an overlay.
//   A docked rail leaves the main area in reach, so where the gesture starts decides: in
//   the main area it rotates sessions, anywhere else (the rail itself, the backdrop of a
//   floating rail) a left swipe closes the rail. Mouse machines emit no TouchEvent, so this
//   is inert there.
// - Vertical wins (|dx| <= |dy| is ignored) so scrolling is never stolen. Passing the
//   long-press window (500ms) cancels the candidate, so dragging the mirror's selection
//   handles cannot turn into an edge swipe.
// - One finger only: a second one means a pinch (zooming an image, the page) and cancels
//   the candidate, whenever it lands.
// - While the page itself is pinch-zoomed, nothing is recognised at all: a drag there is
//   the user panning the visual viewport.
import { swipeBlocked } from "./swipeGuard.ts";
import { zoom } from "./viewport.ts";

/** Screen-state reads and side effects (App.tsx wires these to the store). */
export interface SwipeSurfaces {
  /** Is this a phone width (<=760px)? */
  phone(): boolean;
  /** Is this a touch-first device? Used to spot a tablet when not at phone width. */
  coarse(): boolean;
  /** Is a modal up? While one is, the rail behind it must stay untouched. */
  modal(): boolean;
  drawerOpen(): boolean;
  railOpen(): boolean;
  /** May sessions be rotated here? False in a popped-out tab, or when the member turned it off. */
  rotatable(): boolean;
  setDrawer(open: boolean): void;
  openRailOverlay(): void;
  closeRail(): void;
  /** Did the gesture start in the main area (the panes), not on the rail or the bars? */
  inMain(target: EventTarget | null): boolean;
  /** Advance the running session by delta (right swipe = +1, the row below; left = -1, above).
   * `from` is where the gesture started, i.e. which of several panes it is about. */
  rotateSession(delta: number, from: EventTarget | null): void;
}

/** Horizontal travel needed to open or close the rail. */
export const SWIPE_DIST = 50;
/** Horizontal travel needed to switch session. Longer than the rail threshold because
 * the whole screen changes and undoing it costs the user work, so a small sideways
 * wobble while skim-reading must not fire it. */
export const ROTATE_DIST = 70;
/** Past this, the candidate gesture is cancelled (the browser's long-press window). */
export const LONG_PRESS_MS = 500;

/** Attach gesture recognition to win. The returned function detaches it (survives
 * StrictMode's double invocation). */
export function installSwipeGestures(win: Window, s: SwipeSurfaces): () => void {
  let sx = 0,
    sy = 0,
    mode: "open" | "close" | null = null,
    // Which surface this gesture drives, settled at touchstart: the phone drawer, or
    // the tablet's desktop rail (as an overlay).
    drawer = false,
    // May a horizontal swipe rotate sessions? Also settled at touchstart.
    rotate = false,
    from: EventTarget | null = null,
    longPressTimer: number | null = null;

  const cancelGesture = () => {
    mode = null;
    rotate = false;
    from = null;
    if (longPressTimer !== null) {
      win.clearTimeout(longPressTimer);
      longPressTimer = null;
    }
  };

  // The local is named `touch`, not `t`, so it cannot shadow the i18n `t`.
  const onStart = (e: TouchEvent) => {
    const touch = e.touches[0];
    cancelGesture();
    // A second finger is a pinch, never a session swipe. Leaving the candidate armed
    // would rotate mid-pinch: touches[0] is the finger already down, and spreading two
    // fingers carries it well past 70px sideways.
    if (e.touches.length > 1) return;
    // Once the page is pinch-zoomed, a one-finger drag pans the visual viewport to the
    // part being read; clientX travels with it, so every pan used to change session or
    // pull the drawer out. 1.01 is the same "not zoomed" tolerance as viewport.ts.
    // (win is the app window here, which is what zoom() measures against.)
    const vv = win.visualViewport;
    if (vv && zoom(vv) > 1.01) return;
    const phone = s.phone();
    // Above phone width this is only active on touch devices (tablets); a mouse machine
    // has no use for an edge-swipe rail.
    const tablet = !phone && s.coarse();
    drawer = phone;
    if (touch && (phone || tablet) && !s.modal()) {
      const isOpen = phone ? s.drawerOpen() : s.railOpen();
      const onMain = tablet && s.inMain(e.target);
      const inMain = onMain && s.rotatable();
      from = e.target;
      if (isOpen && !inMain) {
        // Where rotating is off, a swipe in the main area closes the docked rail. Nothing covers
        // the main area then, so what owns a sideways drag there (a divider, a table) keeps it.
        if (!onMain || !swipeBlocked(e.target)) mode = "close";
      } else {
        // Settled once, and shared by both branches: what the finger started on decides
        // whether this screen gesture may exist at all.
        const blocked = swipeBlocked(e.target);
        if (!isOpen && !blocked && touch.clientX < Math.min(win.innerWidth * 0.33, 160)) mode = "open";
        rotate = (inMain || (phone && s.rotatable())) && !blocked;
      }
    }
    if (touch) {
      sx = touch.clientX;
      sy = touch.clientY;
      if (mode || rotate) {
        longPressTimer = win.setTimeout(cancelGesture, LONG_PRESS_MS);
      }
    }
  };

  const onMove = (e: TouchEvent) => {
    if (!mode && !rotate) return;
    // A finger landing after the gesture started (pinch out of a one-finger pan) turns
    // it into a pinch; drop the candidate rather than measure the surviving finger.
    if (e.touches.length > 1) {
      cancelGesture();
      return;
    }
    const touch = e.touches[0];
    if (!touch) return;
    const dx = touch.clientX - sx;
    const dy = touch.clientY - sy;
    if (Math.abs(dx) <= Math.abs(dy)) return;
    if (mode === "open" && dx > SWIPE_DIST) {
      if (drawer) s.setDrawer(true);
      else s.openRailOverlay();
      cancelGesture();
    } else if (mode === "close" && dx < -SWIPE_DIST) {
      if (drawer) s.setDrawer(false);
      else s.closeRail();
      cancelGesture();
    } else if (rotate && dx < -ROTATE_DIST) {
      // A left swipe starting at the edge coexists with mode==="open" (which waits for
      // a rightward swipe), but direction lands it here, so the two never contend.
      s.rotateSession(-1, from);
      cancelGesture();
    } else if (rotate && dx > ROTATE_DIST) {
      // Only reached when the gesture did not start at the left edge; there the drawer
      // branch above settles first, at 50px.
      s.rotateSession(1, from);
      cancelGesture();
    }
  };

  const onEnd = () => cancelGesture();
  win.addEventListener("touchstart", onStart, { passive: true });
  win.addEventListener("touchmove", onMove, { passive: true });
  win.addEventListener("touchend", onEnd, { passive: true });
  win.addEventListener("touchcancel", onEnd, { passive: true });
  return () => {
    win.removeEventListener("touchstart", onStart);
    win.removeEventListener("touchmove", onMove);
    win.removeEventListener("touchend", onEnd);
    win.removeEventListener("touchcancel", onEnd);
    cancelGesture();
  };
}
