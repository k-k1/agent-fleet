import { errDetail, errText } from "../../core/api/client.ts";
import { t } from "../../lib/i18n/index.ts";

// The toast line for a refused restore. A refusal that names its code (restore_busy: the session's
// lifecycle gate was held, so a retry succeeds) says why through the catalogue; an answer without
// one (a proxy's plain-text 502, a dropped connection), or with a body that cannot be turned into
// text, keeps the generic line. restore_busy's server message only repeats the catalogue line in
// English, so it is not appended.
export const restoreFailText = async (res: Response | null): Promise<string> => {
  const generic = t("arch.restore_failed");
  if (!res) return generic;
  const body = await res.json().catch(() => null);
  const error = body?.error;
  if (!error || typeof error !== "object") return generic;
  try {
    const text = error.code === "restore_busy" ? errText(error) : errDetail(error);
    return text.trim() ? text : generic;
  } catch {
    return generic;
  }
};
