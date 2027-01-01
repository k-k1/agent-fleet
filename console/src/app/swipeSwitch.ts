// Does swiping switch views (the activity bar's scrub) and sessions (a horizontal swipe in the main
// area) on this device? Both gestures ask here, so the member's setting reaches them together.
// Swiping the left pane open or closed is not covered: it stays on whatever the setting says.
import type { SwipeSwitch } from "../lib/settings/options.ts";

/** `touch` is what the device looks like (phone width, or a coarse pointer); only "auto" asks it. */
export function swipeSwitches(setting: SwipeSwitch, touch: boolean): boolean {
  return setting === "on" || (setting === "auto" && touch);
}
