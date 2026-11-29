import { api, errText } from "../../core/api/client.ts";
import { t } from "../../lib/i18n/index.ts";
import { useConfirm } from "../../ui/ConfirmProvider.tsx";
import { useToast } from "../../ui/ToastProvider.tsx";
import { useSessionsStore } from "../sessions/store.ts";
import { useWorkspaceStore, wsRunning } from "../../core/store/workspace.ts";
import { scheduleUpdate } from "./api.ts";
import type { Session } from "../../types/session.ts";
import { scheduleTitle, type ScheduleDTO } from "./read.ts";
import { successorBlocked } from "./target.ts";

/** The session list as the Agent has it now, or null when the read failed or answered something else
 * (api() resolves an error body instead of throwing). A list that could not be read is not "unchanged":
 * the caller refuses rather than judge from the one it had. */
async function freshSessions(): Promise<Session[] | null> {
  try {
    const d = (await api("api/sessions")) as { sessions?: unknown; error?: unknown } | null;
    if (!d || typeof d !== "object" || d.error || !Array.isArray(d.sessions)) return null;
    return d.sessions as Session[];
  } catch {
    return null;
  }
}

/** Points a pinned reuse schedule at `to` after the member confirms, with a PATCH of reuse_target
 * alone. Resolves the schedule the Control Plane returned, or null when the member declined or the
 * write failed (the failure has been toasted). The CP starts the new target's reuse ledger afresh;
 * a member's own PATCH is not put on hold, only a token write is. */
export function useRetarget(): (s: ScheduleDTO, to: string) => Promise<ScheduleDTO | null> {
  const askConfirm = useConfirm();
  const toast = useToast();
  return async (s, to) => {
    const ok = await askConfirm({
      title: t("sched.retarget_title"),
      body: t("sched.retarget_confirm", { spec: scheduleTitle(s), name: to, old: s.reuse_session || s.reuse_target || "" }),
      confirmLabel: t("sched.retarget", { name: to }),
      danger: false,
    });
    if (!ok) return null;
    // The lists as they are after the member decided: the successor may have been archived or moved
    // on, or the original session resumed, while the dialog was open. Judged from a list read now and
    // published to the store; a read that fails writes nothing.
    const fresh = await freshSessions();
    if (!fresh) {
      toast(t("sched.retarget_recheck_failed"), { kind: "warn" });
      return null;
    }
    useSessionsStore.getState().applyList(fresh);
    const blocked = successorBlocked(s, to, fresh, wsRunning(useWorkspaceStore.getState().state));
    if (blocked) {
      toast(blocked, { kind: "warn" });
      return null;
    }
    try {
      const res = await scheduleUpdate(s.id, { reuse_target: to });
      if (res && typeof res === "object" && "id" in res) {
        toast(t("sched.retargeted", { name: to }), { kind: "success" });
        return res as ScheduleDTO;
      }
      toast(errText((res as { error?: unknown })?.error as never) || t("sched.action_failed"), { kind: "warn" });
    } catch {
      toast(t("sched.action_failed"), { kind: "warn" });
    }
    return null;
  };
}
