// "Reset conversation" of a project's coordinator (ADR 0158): the session stays, its conversation
// starts over. The Agent says whether it can and why not; only then is the member asked.
import { useState } from "react";
import { errText } from "../../core/api/client.ts";
import { foldScopeKey } from "../../lib/foldStore.ts";
import { t, useT } from "../../lib/i18n/index.ts";
import type { MsgKey } from "../../lib/i18n/index.ts";
import { Button } from "../../ui/Button.tsx";
import { askConfirm } from "../../ui/confirmBridge.ts";
import { toast } from "../../ui/toast.ts";
import { useSessionsStore } from "../sessions/store.ts";
import { resetConversation } from "./api.ts";

const REFUSED: Record<string, MsgKey> = {
  stopped: "pjx.reset_stopped",
  busy: "pjx.reset_busy",
  asking: "pjx.reset_asking",
  draft: "pjx.reset_draft",
  outdated: "pjx.reset_outdated",
  not_coordinator: "pjx.reset_not_coordinator",
  changed: "pjx.reset_changed",
  use_managed: "pjx.reset_use_managed",
};

type Answer = Awaited<ReturnType<typeof resetConversation>>;

/** Says what an answer other than "ready" means. */
function tell(res: Answer) {
  if (res.error !== undefined) {
    toast(res.error === "unclear" ? t("pjx.reset_unconfirmed") : errText(res.error), { kind: "error" });
    return;
  }
  if (res.outcome === "done") toast(t("pjx.reset_done"), { kind: "success" });
  else if (res.outcome === "unsupported") toast(t("pjx.reset_unsupported"), { kind: "error" });
  else if (res.outcome === "refused") toast(t(REFUSED[res.reason ?? ""] ?? "pjx.reset_not_ready"), { kind: "error" });
  else toast(t("pjx.reset_unconfirmed"), { kind: "error" });
}

export async function resetFlow(session: string): Promise<void> {
  const scope = foldScopeKey();
  const check = await resetConversation(session, true);
  if (scope !== foldScopeKey()) return;
  if (check.error !== undefined || check.outcome !== "ready") {
    tell(check);
    return;
  }
  const waiting = check.queued ? " " + t("pjx.reset_queued", { n: check.queued }) : "";
  const ok = await askConfirm({ title: t("pjx.reset_title"), body: t("pjx.reset_body") + waiting, confirmLabel: t("pjx.reset"), danger: false });
  if (!ok || scope !== foldScopeKey()) return;
  const res = await resetConversation(session, false, check.conversation);
  if (scope !== foldScopeKey()) return;
  tell(res);
  await useSessionsStore.getState().refresh();
}

export function ResetConversationButton({ session }: { session: string }) {
  const tr = useT();
  const [busy, setBusy] = useState(false);
  return (
    <Button
      small
      variant="ghost"
      icon="clear-all"
      disabled={busy}
      onClick={() => {
        setBusy(true);
        void resetFlow(session).finally(() => setBusy(false));
      }}
    >
      {tr("pjx.reset")}
    </Button>
  );
}
