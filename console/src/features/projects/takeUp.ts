// takeUp hands a session what has waited for it since a pause of its project (ADR 0158 decision 15).
import { errText } from "../../core/api/client.ts";
import { foldScopeKey } from "../../lib/foldStore.ts";
import { t } from "../../lib/i18n/index.ts";
import { toast } from "../../ui/toast.ts";
import { currentSessions, useSessionsStore } from "../sessions/store.ts";
import { takeUpHeld } from "./api.ts";

export async function takeUp(session: string): Promise<void> {
  if (!currentSessions().some((s) => s.name === session)) return;
  const scope = foldScopeKey();
  const res = await takeUpHeld(session);
  if (scope !== foldScopeKey()) return;
  if (res.error) toast(res.error === "unclear" ? t("pjx.pause_unclear") : errText(res.error), { kind: "error" });
  await useSessionsStore.getState().refresh();
}
