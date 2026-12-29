// writeRefused: a latch-free signal for "the Control Plane refused a write because this page is open
// as one user and the login cookie is another's" (signed_in_as_other, control-plane/internal/writegate).
//
// Tabs share one login cookie, so a sign-in in another tab changes this tab's session too. The page
// is not switched to the new user here: that would take the first user's unsaved text off the
// screen, and signing in as them again in another tab makes their save work as it is.
//
// Mirrors authExpired.ts: no React and no ./client import (an import cycle).

export const WRITE_REFUSED_CODE = "signed_in_as_other";

let refusedAs = "";
const listeners = new Set<(user: string) => void>();

/** The user named by the last refused write, "" before one. */
export const writeRefusedAs = (): string => refusedAs;

export function signalWriteRefused(user: string): void {
  refusedAs = user;
  for (const fn of listeners) {
    try {
      fn(user);
    } catch {
      /* a listener throwing must not block the others */
    }
  }
}

export function subscribeWriteRefused(fn: (user: string) => void): () => void {
  listeners.add(fn);
  return () => listeners.delete(fn);
}
