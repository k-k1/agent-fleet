// Says whose page this is when a write was refused for it. Many callers report a failed write in
// their own general words ("could not save") or, for a background write, not at all, and none of
// those tells the member that this browser changed users.
import { subscribeWriteRefused } from "../../core/auth/writeRefused.ts";
import { t } from "../../lib/i18n/index.ts";
import { toast } from "../../ui/toast.ts";

/** Error toasts are also kept in the notification center, which background writes that keep being
 *  refused would otherwise fill. */
const REPEAT_MS = 60_000;

export function wireWriteRefusedToast(): () => void {
  let last = { user: "", at: -Infinity };
  return subscribeWriteRefused((user) => {
    const now = Date.now();
    if (last.user === user && now - last.at < REPEAT_MS) return;
    if (toast(t("err.signed_in_as_other", { user }), { kind: "error", key: "signed-in-as-other" })) last = { user, at: now };
  });
}
