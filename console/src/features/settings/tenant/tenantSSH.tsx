import { useEffect, useState } from "react";
import { errText } from "../../../core/api/client.ts";
import { isOk } from "../api.ts";
import { assertBody, getTenantSsh, putTenantSsh, type SshView } from "./tenantApi.ts";
import { useT } from "../../../lib/i18n/index.ts";
import { useConfirm } from "../../../ui/ConfirmProvider.tsx";
import { useToast } from "../../../ui/ToastProvider.tsx";
import { useReportDirty } from "../parts/dirtyScope.tsx";

export function TenantSSHView({ slug }: { slug: string }) {
  const tr = useT();
  const confirm = useConfirm();
  const toast = useToast();
  const [view, setView] = useState<SshView | null>(null);
  const [enabled, setEnabled] = useState(false);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  useEffect(() => {
    let current = true;
    getTenantSsh(slug).then((res) => {
      if (!current) return;
      if (res && !isOk(res)) {
        setError(errText(res.error));
        return;
      }
      setView(res);
      assertBody(res);
      setEnabled(res.enabled);
    }).catch(() => {
      if (current) setError(tr("tenant.ssh_load_failed"));
    });
    return () => { current = false; };
  }, [slug, tr]);
  useReportDirty(!!view && enabled !== view.enabled);
  const save = async () => {
    if (!enabled) {
      const ok = await confirm({
        title: tr("tenant.ssh_disable_title"),
        body: tr("tenant.ssh_disable_body"),
        confirmLabel: tr("common.save"),
        danger: true,
      });
      if (!ok) return;
    }
    setBusy(true);
    try {
      const res = await putTenantSsh(slug, enabled);
      if (res && !isOk(res)) {
        toast(errText(res.error));
        return;
      }
      // A reply with no body is a failed save: it must not replace the state the panel shows.
      assertBody(res);
      setView(res);
      setEnabled(res.enabled);
      toast(tr("admin.saved"), { kind: "success" });
    } catch {
      toast(tr("tenant.ssh_save_failed"));
    } finally {
      setBusy(false);
    }
  };
  if (error) return <p role="alert" className="muted pad">{error}</p>;
  if (!view || !view.served) return null;
  return (
    <section className="admin-panel" style={{ marginTop: 12 }}>
      <div className="admin-fgroup" data-settings-item="tenant.network.ssh">
        <h4>{tr("tenant.ssh_title")}</h4>
        <label className="admin-check">
          <input type="checkbox" checked={enabled} disabled={busy} onChange={(e) => setEnabled(e.target.checked)} />
          <span>{tr("tenant.ssh_allow")}</span>
        </label>
        <p className="admin-hint">{tr("tenant.ssh_hint")}</p>
        <div className="le-actions">
          <button className="primary" disabled={busy || enabled === view.enabled} onClick={save}>
            {tr("common.save")}
          </button>
        </div>
      </div>
    </section>
  );
}
