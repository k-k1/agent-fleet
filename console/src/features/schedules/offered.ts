// Whether the left pane has the Schedules view.
import { useSessionsStore } from "../sessions/store.ts";
import { useTenantStore } from "../../core/store/tenant.ts";

/** Deployment gate: only with the CP scheduler enabled (AF_SCHEDULER_INTERVAL set) — otherwise
 *  schedules can never fire, so the section is hidden.
 *  An UNRESOLVED identity (whoami errored / the CP was down at boot) fails OPEN: hiding a whole
 *  feature because a capability flag could not be read reads as "my schedules are gone", which is
 *  worse than showing a section the deployment may not drive. Only an answered whoami can hide it —
 *  and that answer is re-read on push reconnect (wire.ts), so enabling the scheduler no longer needs
 *  a browser reload.
 *  Sessions a schedule started are listed only in the Schedules view, so the view stays while any
 *  exist even where the scheduler was switched off afterwards. */
export function useSchedulesOffered(): boolean {
  const on = useTenantStore((s) => (s.whoami ? !!s.whoami.scheduler_enabled : true));
  const hasRuns = useSessionsStore((s) => s.sessions.some((x) => x.origin === "schedule"));
  return on || hasRuns;
}
