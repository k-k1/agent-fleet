// What both bulk archive dialogs share: the request to POST /sessions/archive-stopped and the words
// for its skip codes.
import { raw } from "../../core/api/client.ts";
import { useT } from "../../lib/i18n/index.ts";

/** The words for a skip or failure code. A code the Console does not know reads as itself. */
export function useArchiveReason(): (code: string | undefined) => string {
  const tr = useT();
  return (code) => {
    switch (code) {
      case "live": return tr("active.arch_reason_live");
      case "locked": return tr("active.arch_reason_locked");
      case "terminal": return tr("active.arch_reason_terminal");
      case "needs_member": return tr("active.arch_reason_needs_member");
      case "moving": return tr("active.arch_reason_moving");
      case "unverified": return tr("active.arch_reason_unverified");
      case "archived": return tr("active.arch_reason_archived");
      case "not_found": return tr("active.arch_reason_not_found");
      case "busy": return tr("active.arch_reason_busy");
      case "timeout": return tr("active.arch_reason_timeout");
      case "no_answer": return tr("active.arch_reason_no_answer");
      default: return code || tr("active.arch_reason_unknown");
    }
  };
}

/** One request, bounded on the client too: the Agent's own budget does not help when the answer
 *  never arrives (a connection that stays open, a body that stalls). An unanswered request reads
 *  as no answer for every name in it. */
const REQUEST_MS = 30_000;

export async function postArchiveStopped(names: string[]): Promise<unknown> {
  const ctl = new AbortController();
  let timer = 0;
  const limit = new Promise<null>((resolve) => {
    timer = window.setTimeout(() => {
      ctl.abort();
      resolve(null);
    }, REQUEST_MS);
  });
  const ask = (async () => {
    try {
      const res = await raw("api/sessions/archive-stopped", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ names }),
        signal: ctl.signal,
      });
      return res.ok ? ((await res.json()) as unknown) : null;
    } catch {
      return null;
    }
  })();
  try {
    return await Promise.race([ask, limit]);
  } finally {
    window.clearTimeout(timer);
  }
}

