// "End" on an open run: the person's own close, which frees the slot without recording the run as
// aborted and stops its sessions. Shared by the inline run list and the full run history, the
// one that lists the runs holding the slots when a category is full.
import type { MsgKey } from "../../lib/i18n/index.ts";
import { errText } from "../../core/api/client.ts";
import type { ConfirmOptions } from "../../ui/ConfirmProvider.tsx";
import type { useToast } from "../../ui/ToastProvider.tsx";
import type { MemoDelivery } from "../../types/memo.ts";
import { memoQueueDeliveryEnd } from "./api.ts";

type Tr = (k: MsgKey, p?: Record<string, string | number>) => string;
type Toast = ReturnType<typeof useToast>;

/** Whether a run can be ended: it is open and has a session. A run still starting settles by itself. */
export const canEndRun = (d: Pick<MemoDelivery, "state" | "session">): boolean => d.state === "open" && !!d.session;

/** Asks, then ends the run. The server is idempotent, so a second press or a run the tick already
 *  closed answers the same. Resolves true when the run was ended. */
export async function confirmEndRun(opts: {
  categoryId: string;
  d: Pick<MemoDelivery, "id" | "session">;
  askConfirm: (o: ConfirmOptions) => Promise<boolean>;
  toast: Toast;
  tr: Tr;
}): Promise<boolean> {
  const { categoryId, d, askConfirm, toast, tr } = opts;
  const ok = await askConfirm({
    title: tr("memo.d_end_title"),
    body: tr("memo.d_end_body", { name: d.session }),
    confirmLabel: tr("memo.d_end_confirm"),
    danger: true,
  });
  if (!ok) return false;
  try {
    const res = await memoQueueDeliveryEnd(categoryId, d.id);
    if (res?.error) {
      toast(errText(res.error) || tr("memo.d_end_failed"), { kind: "warn" });
      return false;
    }
    toast(tr("memo.d_end_done"), { kind: "success" });
    return true;
  } catch {
    toast(tr("memo.d_end_failed"), { kind: "warn" });
    return false;
  }
}

/** Where focus goes after a run was ended, when it was on the End button that the refreshed row
 *  no longer has (the run closed, or left the list): the row's first focusable left, else
 *  `fallback`. Focus the person moved elsewhere meanwhile is left alone. */
export function refocusAfterEnd(root: HTMLElement | null, runId: string, rowFocus: string, fallback: string): void {
  const at = document.activeElement;
  if (!root || (at && at !== document.body && at.isConnected)) return;
  const row = root.querySelector<HTMLElement>(`[data-run-id="${CSS.escape(runId)}"]`);
  const target = (row && (row.matches(rowFocus) ? row : row.querySelector<HTMLElement>(rowFocus))) ?? root.querySelector<HTMLElement>(fallback);
  target?.focus();
}
