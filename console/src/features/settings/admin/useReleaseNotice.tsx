// Tells a deployment administrator, once per release, that a newer one is out. Wired once
// from App.
//
// Only a deployment administrator asks: the route is super_admin-only, so anyone else would
// get a 403 on every poll. The Control Plane never waits on GitHub, so the first answer after
// it boots is "nothing yet" and the lookup it started finishes behind that call — hence a
// second early check, then a slow interval. A release is announced once per browser (the
// versions are remembered as a set, and the key survives sign-out), because a sticky toast on
// every reload reads as nagging and a pointer to "the latest" that moves back (a rolled-back
// `latest`) must not announce an old release again; the Admin panel (adminReleaseNotice.tsx)
// always shows the current state.
//
// The toast is sticky, so it is withdrawn here once what it announced stops being true: the
// poll says the notice is off (or has nothing newer), or this browser's user is no longer a
// deployment administrator. Without that it would outlive the switch and stay until closed by hand.
import { useEffect } from "react";
import { useToast } from "../../../ui/ToastProvider.tsx";
import { dismissToast } from "../../../ui/toast.ts";
import { RELEASE_NOTICE_SEEN_KEY } from "../../../lib/keptStorageKeys.ts";
import { useT } from "../../../lib/i18n/index.ts";
import { useTenantStore } from "../../../core/store/tenant.ts";
import { isOk } from "../api.ts";
import { getReleaseNotice } from "./adminApi.ts";
import { ReleaseNoticeBody, usable } from "./adminReleaseNotice.tsx";

const FIRST_CHECK_DELAY_MS = 4000;
const SECOND_CHECK_DELAY_MS = 30_000;
const CHECK_INTERVAL_MS = 30 * 60 * 1000;
export const SEEN_KEY = RELEASE_NOTICE_SEEN_KEY;
// The set is trimmed to the newest entries so the key cannot grow for ever.
const SEEN_MAX = 20;
export const TOAST_KEY = "release-notice";

// The stored value is a JSON array of versions, oldest first. An older build stored the bare
// version string, which is read as a one-entry set.
function readSeen(): string[] {
  try {
    const raw = localStorage.getItem(SEEN_KEY);
    if (!raw) return [];
    if (raw.startsWith("[")) {
      const v: unknown = JSON.parse(raw);
      return Array.isArray(v) ? v.filter((x): x is string => typeof x === "string") : [];
    }
    return [raw];
  } catch {
    return [];
  }
}

function seen(version: string): boolean {
  return readSeen().includes(version);
}

function markSeen(version: string): void {
  try {
    const next = [...readSeen().filter((v) => v !== version), version].slice(-SEEN_MAX);
    localStorage.setItem(SEEN_KEY, JSON.stringify(next));
  } catch {
    // Private mode: the notice may come back on the next load, which is harmless.
  }
}

export function useReleaseNotice(): void {
  const toast = useToast();
  const tr = useT();
  const superAdmin = useTenantStore((s) => s.superAdmin);

  // Rights lost (or signed out) while the toast is up: it was meant for a deployment administrator.
  useEffect(() => {
    if (!superAdmin) dismissToast(TOAST_KEY);
  }, [superAdmin]);

  useEffect(() => {
    if (!superAdmin) return;
    let alive = true;
    let announced = "";

    const check = async () => {
      if (!alive) return;
      try {
        const d = await getReleaseNotice();
        // An error, a null and an empty or non-JSON 2xx (the API client folds it to {}) are
        // failed reads: they say nothing either way and leave a toast that is up where it is.
        if (!alive || !isOk(d) || !usable(d)) return;
        // Only a whole answer that says there is nothing to announce withdraws it.
        if (!d.enabled || !d.latest || d.target === "") {
          dismissToast(TOAST_KEY);
          return;
        }
        if (d.latest === announced || seen(d.latest)) return;
        announced = d.latest;
        markSeen(d.latest);
        toast(<ReleaseNoticeBody s={d} />, { kind: "info", duration: 0, key: TOAST_KEY });
      } catch {
        // A failed read shows nothing; the next tick asks again.
      }
    };

    const first = window.setTimeout(() => void check(), FIRST_CHECK_DELAY_MS);
    const second = window.setTimeout(() => void check(), SECOND_CHECK_DELAY_MS);
    const interval = window.setInterval(() => void check(), CHECK_INTERVAL_MS);
    return () => {
      alive = false;
      clearTimeout(first);
      clearTimeout(second);
      clearInterval(interval);
    };
  }, [toast, tr, superAdmin]);
}
