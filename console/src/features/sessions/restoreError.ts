import { errDetail } from "../../core/api/client.ts";
import { t } from "../../lib/i18n/index.ts";

// The toast line for a refused restore. A refusal that names its code (restore_busy: the session's
// lifecycle gate was held, so a retry succeeds) says why through the catalogue; an answer without
// one (a proxy's plain-text 502, a dropped connection) keeps the generic line.
export const restoreFailText = async (res: Response | null): Promise<string> => {
  const generic = t("arch.restore_failed");
  if (!res) return generic;
  const body = await res.json().catch(() => null);
  return body?.error ? errDetail(body.error) : generic;
};
