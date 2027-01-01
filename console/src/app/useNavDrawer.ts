// The mobile drawer's open state and its place in the browser history.
import { useEffect, useRef, useState } from "react";
import type { Dispatch, SetStateAction } from "react";
import { layoutEntry, restorableLayout } from "../layout/store.ts";
import type { Layout } from "../layout/types.ts";
import { MOBILE_QUERY } from "../lib/device.ts";

const CLOSE_EVENT = "af-nav-drawer-close";

/** Closes the mobile drawer for an action that may leave the layout as it is (choosing what is
 *  already on screen), which the layout effect below cannot see. */
export const closeNavDrawer = (): void => void window.dispatchEvent(new Event(CLOSE_EVENT));

export function useNavDrawer(layout: Layout): [boolean, Dispatch<SetStateAction<boolean>>] {
  const [navOpen, setNavOpen] = useState(false);

  useEffect(() => {
    const close = () => setNavOpen(false);
    window.addEventListener(CLOSE_EVENT, close);
    return () => window.removeEventListener(CLOSE_EVENT, close);
  }, []);

  // Any navigation (layout change) closes the mobile drawer so the main area
  // comes forward — covers every open-path without threading closeNav around.
  // popstate-driven layout changes are exempt: there the drawer flag from the
  // history entry decides (popNavRef), so back can REOPEN the drawer.
  const popNavRef = useRef<boolean | null>(null);
  useEffect(() => {
    if (popNavRef.current !== null) {
      popNavRef.current = null;
      return;
    }
    setNavOpen(false);
  }, [layout]);

  // Drawer ↔ history integration. Opening the mobile drawer pushes a {drawer:true}
  // entry so the device/browser back button CLOSES the drawer instead of leaving the
  // page (which otherwise trips the terminal's beforeunload guard). Deriving the
  // "are we on a drawer entry" from history.state keeps push/consume balanced across
  // both UI toggles and popstate:
  //   - open by UI on a non-drawer entry → push a guard entry
  //   - close by UI while still on the drawer entry (backdrop / swipe / hamburger)
  //     → history.back() consumes it
  //   - navigating away from an open drawer leaves the guard entry buried, so a later
  //     back reopens the drawer over the previous view (old pushDrawerEntry behavior)
  //   - popstate-driven open/close already sits on the right entry → both no-op
  const drawerHistSynced = useRef(false);
  useEffect(() => {
    // Skip the first mount: reloading while on a drawer entry leaves history.state.drawer
    // behind, so the initial closed-state run would fire history.back() and navigate one
    // step away. Only real open/close transitions need syncing.
    if (!drawerHistSynced.current) {
      drawerHistSynced.current = true;
      return;
    }
    const onDrawerEntry = !!(history.state && history.state.drawer);
    const onMobile = window.matchMedia(MOBILE_QUERY).matches;
    if (navOpen && onMobile && !onDrawerEntry) {
      try {
        history.pushState({ ...layoutEntry(), drawer: true }, "");
      } catch {}
    } else if (!navOpen && onDrawerEntry) {
      try {
        history.back();
      } catch {}
    }
  }, [navOpen]);

  // popstate restores navOpen from the entry's drawer flag; popNavRef tells the
  // "close on layout change" effect above to skip (so back can REOPEN the drawer). An entry that
  // restores no layout changes none: told to skip then, the effect would skip the next navigation
  // and leave the drawer open over it.
  useEffect(() => {
    const onPop = (e: PopStateEvent) => {
      const open = !!(e.state && e.state.drawer);
      popNavRef.current = restorableLayout(e.state) ? open : null;
      setNavOpen(open);
    };
    window.addEventListener("popstate", onPop);
    return () => window.removeEventListener("popstate", onPop);
  }, []);

  return [navOpen, setNavOpen];
}
