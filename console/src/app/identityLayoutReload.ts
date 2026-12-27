// Puts the current user's layout on screen after the user changed inside one tenant.
//
// An unsaved-editor confirmation can be open at that moment. A second one asked then is refused at
// once, and nothing asks again, so the previous user's layout would stay for good: the reload waits
// for the open one to be answered, then asks its own if unsaved buffers are left.
import { useTenantStore } from "../core/store/tenant.ts";
import { afterDirtyGuard, confirmDirtyNavigation } from "../features/editor/dirtyRegistry.ts";

/** Runs `load` for the user and tenant current now, or not at all once either has changed again
 *  (that change brings its own reload). Cancelling the reload's own confirmation keeps the layout
 *  on screen, and its unsaved buffers; the layout store then stores nothing under the new user. */
export function reloadLayoutForIdentity(load: () => void): void {
  const { tenant, identityRev } = useTenantStore.getState();
  const still = () => {
    const s = useTenantStore.getState();
    return s.tenant === tenant && s.identityRev === identityRev;
  };
  afterDirtyGuard(() => {
    if (!still()) return;
    void confirmDirtyNavigation("layout").then((proceed) => {
      if (proceed && still()) load();
    });
  });
}
