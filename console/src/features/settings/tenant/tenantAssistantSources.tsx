// The tenant-wide switch for the MCP sources of the Assistant (ADR 0159 decision 7), apart from
// the watch sources'.
//
// Off by default. With it off no Workspace Agent in the tenant reads a source, whatever a member
// saved. The server owns the answer; this screen shows what it stores and never infers it.
import { useCallback, useEffect, useState } from "react";
import { errText } from "../../../core/api/client.ts";
import { isOk } from "../api.ts";
import { getTenantAssistantSources, putTenantAssistantSources } from "./tenantApi.ts";
import { useToast } from "../../../ui/ToastProvider.tsx";
import { useT } from "../../../lib/i18n/index.ts";

export function TenantAssistantSourcesView({ slug }: { slug: string }) {
  const tr = useT();
  const toast = useToast();
  const [enabled, setEnabled] = useState<boolean | null>(null);
  const [failed, setFailed] = useState(false);
  const [busy, setBusy] = useState(false);

  const load = useCallback(async () => {
    try {
      const d = await getTenantAssistantSources(slug);
      if (isOk(d) && typeof d.enabled === "boolean") {
        setEnabled(d.enabled);
        setFailed(false);
        return;
      }
    } catch {
      /* falls through to the failed note */
    }
    setFailed(true);
  }, [slug]);
  useEffect(() => {
    load();
  }, [load]);

  const put = async (next: boolean) => {
    if (next === enabled) return;
    setBusy(true);
    try {
      const res = await putTenantAssistantSources(slug, next);
      if (res && !isOk(res)) {
        toast(errText(res.error));
        return;
      }
      setEnabled(isOk(res) ? (res.enabled ?? next) : next);
    } catch {
      toast(tr("tenant.assistant_src_save_failed"));
    } finally {
      setBusy(false);
    }
  };

  return (
    <section className="admin-panel assistant-src">
      <h4>{tr("tenant.assistant_src_title")}</h4>
      <p className="admin-hint">{tr("tenant.assistant_src_note")}</p>
      {enabled === null ? (
        <p className={failed ? "admin-hint admin-hint--warn" : "muted"}>
          {failed ? tr("tenant.assistant_src_load_failed") : tr("common.loading")}
        </p>
      ) : (
        <>
          <span className="seg sm" data-settings-item="tenant.assistant-sources.use" role="radiogroup" aria-label={tr("tenant.assistant_src_title")}>
            <button
              type="button"
              role="radio"
              aria-checked={enabled}
              className={"seg-btn" + (enabled ? " seg-btn--active" : "")}
              disabled={busy}
              onClick={() => put(true)}
            >
              {tr("tenant.assistant_src_on")}
            </button>
            <button
              type="button"
              role="radio"
              aria-checked={!enabled}
              className={"seg-btn" + (!enabled ? " seg-btn--active" : "")}
              disabled={busy}
              onClick={() => put(false)}
            >
              {tr("tenant.assistant_src_off")}
            </button>
          </span>
          <p className="admin-hint">{enabled ? tr("tenant.assistant_src_on_hint") : tr("tenant.assistant_src_off_hint")}</p>
        </>
      )}
    </section>
  );
}
