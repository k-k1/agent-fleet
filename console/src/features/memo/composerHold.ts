// The holds the memo composer has on its unsent attachments (#5013). The files are in the
// workspace already, but no memo names them, so a sweep asked for by another tab or device
// would take them for orphans. The upload stores each one held; this hook renews the holds
// while a person comes back to the draft and releases them when the draft lets go.
import { useEffect, useRef } from "react";
import { memoImageHold } from "./api.ts";
import type { MemoAttachment } from "../../types/memo.ts";

/** The least time between two renewals; the hold itself lasts days. */
export const HOLD_RENEW_MS = 60 * 60_000;

/** releaseMemoImages gives up the holds on these images. A lost release is only hygiene: the
 *  hold expires on its own. */
export const releaseMemoImages = (names: string[]): void => {
  if (names.length) void memoImageHold(names, true).catch(() => {});
};

/** useComposerHold keeps `images` held while they are attached to the open draft: an image that
 *  leaves the list (removed, or taken by the memo just added) is released, and all of them are
 *  when the composer unmounts or the page closes. The list must lose its images only once the
 *  memo exists. */
export function useComposerHold(images: MemoAttachment[], workspaceRunning: boolean): void {
  const held = useRef<string[]>([]);
  const renewedAt = useRef(0);

  useEffect(() => {
    const now = images.map((a) => a.name);
    releaseMemoImages(held.current.filter((n) => !now.includes(n)));
    held.current = now;
    if (now.length === 0) renewedAt.current = 0;
  }, [images]);

  // Renewed when the person is at the tab, never on a timer: the Control Plane counts a POST as
  // activity, so an unattended tab would keep its workspace from stopping when idle.
  const any = images.length > 0;
  useEffect(() => {
    if (!any || !workspaceRunning) return;
    const renew = () => {
      const at = Date.now();
      if (document.hidden || at - renewedAt.current < HOLD_RENEW_MS) return;
      const before = renewedAt.current;
      renewedAt.current = at;
      const failed = () => {
        if (renewedAt.current === at) renewedAt.current = before;
      };
      void memoImageHold(held.current).then((r) => {
        if (!r.ok) failed();
      }, failed);
    };
    renew();
    document.addEventListener("visibilitychange", renew);
    window.addEventListener("focus", renew);
    return () => {
      document.removeEventListener("visibilitychange", renew);
      window.removeEventListener("focus", renew);
    };
  }, [any, workspaceRunning]);

  useEffect(() => {
    const letGo = () => {
      releaseMemoImages(held.current);
      held.current = [];
    };
    // A page kept for the back button comes back with its draft, so it keeps its holds.
    const pagehide = (e: PageTransitionEvent) => {
      if (!e.persisted) letGo();
    };
    window.addEventListener("pagehide", pagehide);
    return () => {
      window.removeEventListener("pagehide", pagehide);
      letGo();
    };
  }, []);
}
