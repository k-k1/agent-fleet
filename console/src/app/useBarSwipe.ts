// Vertical scrub on the activity bar: steps the left pane's view on a touch device for as long as the
// finger slides (ADR 0140).
//
// Own listeners on the bar rather than a branch in installSwipeGestures: that module is
// horizontal-only and window-level, and this gesture must start on the bar. The two share
// its constants and guards (long-press window, one finger, pinch-zoomed page) instead of
// re-deriving them.
//
// The listeners are passive. Pulling the page down (Chrome's pull-to-refresh, iOS
// rubber-banding) is kept off by CSS instead — `touch-action: pan-x` on `.actbar[data-fits]`,
// which this hook maintains — because preventDefault on a touch that already started
// scrolling is ignored, and a non-passive listener would block scrolling for everything
// under the bar.
import { useEffect, useRef } from "react";
import type { RefObject } from "react";
import { BAR_STEP_DIST, barFits, barScrub, barScrubStarts } from "./barSwipe.ts";
import { LONG_PRESS_MS } from "./swipeGestures.ts";
import { zoom } from "./viewport.ts";

export interface BarSwipeOptions {
  /** Is the gesture live at all (touch device, left pane shown)? Read at touchstart. */
  enabled: boolean;
  /** Step the view by delta (+ next, - previous), clamped. Returns true when the selection
   * now sits on the end of the list in delta's direction, whether or not it moved. */
  step(delta: number): boolean;
  /** Does the selection still sit on that end of the list? The list can grow mid-scrub. */
  atEnd(delta: number): boolean;
  /** The first step of a gesture was recognised: whatever else waits on this press must not. */
  onEngage(): void;
}

/** After a committed scrub, a click arriving within this window is swallowed. The browser
 * fires it straight after touchend, so the window only has to outlast that; a timer is what
 * stops the suppression from leaking onto the next unrelated tap. */
const CLICK_SWALLOW_MS = 400;

export function useBarSwipe(ref: RefObject<HTMLElement | null>, opts: BarSwipeOptions, deps: unknown[] = []) {
  // Read through a ref so a changing view list re-targets the gesture without re-attaching
  // listeners mid-touch.
  const optsRef = useRef(opts);
  optsRef.current = opts;

  // data-fits drives the CSS touch-action; recompute whenever the layout can have changed.
  // scrollHeight does not raise a resize event of its own, hence also on every render
  // (deps) and on window resize.
  useEffect(() => {
    const el = ref.current;
    if (!el) return;
    const sync = () => {
      if (optsRef.current.enabled && barFits(el)) el.setAttribute("data-fits", "");
      else el.removeAttribute("data-fits");
    };
    sync();
    window.addEventListener("resize", sync);
    const ro = typeof ResizeObserver === "undefined" ? null : new ResizeObserver(sync);
    ro?.observe(el);
    return () => {
      window.removeEventListener("resize", sync);
      ro?.disconnect();
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [ref, opts.enabled, ...deps]);

  useEffect(() => {
    const el = ref.current;
    if (!el) return;
    let sx = 0,
      sy = 0,
      armed = false,
      // Set by the first step; from then on the gesture lasts until the finger lifts.
      engaged = false,
      // The finger's y that the next step is measured from.
      anchor = 0,
      // The screen direction (+1 down, -1 up) in which the list has run out, 0 when neither.
      wall = 0,
      timer: number | null = null,
      swallowUntil = 0,
      // The element the finger went down on. Touch events keep targeting it, and if it is
      // removed mid-gesture (a conditional button, or a view's icon that is off and goes once
      // the scrub leaves it) they no longer bubble to the bar. So move and end are heard here.
      startTarget: EventTarget | null = null;

    const unwatchTarget = () => {
      startTarget?.removeEventListener("touchmove", onMove as EventListener);
      startTarget?.removeEventListener("touchend", onEnd);
      startTarget?.removeEventListener("touchcancel", onCancel);
      startTarget = null;
      window.removeEventListener("touchstart", onOtherFinger, true);
    };
    // A second finger ends the gesture wherever it lands. Outside the bar its touchstart never
    // reaches the bar, and the first finger sends no move while it holds still.
    const onOtherFinger = (e: TouchEvent) => {
      if (e.touches.length > 1) disarm();
    };

    const clearTimer = () => {
      if (timer !== null) {
        window.clearTimeout(timer);
        timer = null;
      }
    };
    const disarm = () => {
      armed = false;
      clearTimer();
    };
    const onStart = (e: TouchEvent) => {
      disarm();
      unwatchTarget();
      // A new touch ends any earlier suppression: the next tap must always work.
      swallowUntil = 0;
      if (!optsRef.current.enabled || e.touches.length !== 1) return;
      const vv = window.visualViewport;
      if (vv && zoom(vv) > 1.01) return;
      // An overflowing column scrolls natively; decided once, here, from its current size.
      if (!barFits(el)) return;
      const touch = e.touches[0];
      if (!touch || !e.target) return;
      sx = touch.clientX;
      sy = touch.clientY;
      armed = true;
      engaged = false;
      wall = 0;
      timer = window.setTimeout(disarm, LONG_PRESS_MS);
      startTarget = e.target;
      startTarget.addEventListener("touchmove", onMove as EventListener, { passive: true });
      startTarget.addEventListener("touchend", onEnd, { passive: true });
      startTarget.addEventListener("touchcancel", onCancel, { passive: true });
      window.addEventListener("touchstart", onOtherFinger, { capture: true, passive: true });
    };
    function onMove(e: TouchEvent) {
      if (!armed) return;
      if (!optsRef.current.enabled || e.touches.length > 1) {
        disarm();
        return;
      }
      const touch = e.touches[0];
      if (!touch) return;
      const y = touch.clientY;
      if (!engaged) {
        if (!barScrubStarts(touch.clientX - sx, y - sy)) return;
        engaged = true;
        // The long-press window judges only a finger that has not scrubbed yet.
        clearTimer();
        anchor = sy;
        swallowUntil = Number.POSITIVE_INFINITY; // until touchend arms the timer
        // The bar's long press hears moves through React, which a detached button's never reach.
        optsRef.current.onEngage();
      }
      // Travel past an end is not stored: coming back steps after one step distance from where
      // the finger turned, not after the overshoot is unwound.
      if ((y - anchor) * wall > 0) {
        if (optsRef.current.atEnd(barScrub(wall * BAR_STEP_DIST).delta)) anchor = y;
        else wall = 0; // an icon came back beyond that end
      }
      const { delta, used } = barScrub(y - anchor);
      if (delta === 0) return;
      const dir = Math.sign(used);
      if (optsRef.current.step(delta)) {
        // A short buzz where the device has one. Once per arrival: at a wall the outward travel
        // is absorbed above, so no further step is asked for in that direction.
        if (typeof navigator.vibrate === "function") navigator.vibrate(10);
        wall = dir;
        anchor = y;
      } else {
        wall = 0;
        anchor += used;
      }
    }
    function onEnd() {
      unwatchTarget();
      if (swallowUntil === Number.POSITIVE_INFINITY) swallowUntil = Date.now() + CLICK_SWALLOW_MS;
      disarm();
    }
    function onCancel() {
      unwatchTarget();
      swallowUntil = 0;
      disarm();
    }
    // Capture phase: runs before React's click handlers on the buttons.
    const onClick = (e: MouseEvent) => {
      // Only the click a finger lifts into is swallowed. Keyboard / assistive-technology
      // activations (trusted, detail 0), mouse clicks, and any click once the gesture is off
      // (the left pane was folded away) are real and must go through.
      const pt = (e as PointerEvent).pointerType;
      const notTouch = (pt !== undefined && pt !== "" && pt !== "touch") || (e.isTrusted && e.detail === 0);
      if (!optsRef.current.enabled || notTouch) {
        swallowUntil = 0;
        return;
      }
      if (Date.now() > swallowUntil) return;
      swallowUntil = 0;
      e.preventDefault();
      e.stopPropagation();
    };

    el.addEventListener("touchstart", onStart, { passive: true });
    el.addEventListener("click", onClick, true);
    return () => {
      el.removeEventListener("touchstart", onStart);
      el.removeEventListener("click", onClick, true);
      unwatchTarget();
      disarm();
    };
  }, [ref]);
}
