import { useCallback, useEffect, useState } from "react";
import { errText } from "../../../core/api/client.ts";
import { isOk } from "../api.ts";
import type { ConnectLists } from "./connectLists.ts";
import { listMcpOAuthGrants, revokeMcpOAuthGrant, wholeGrants, type McpOAuthGrant as Grant } from "./connectApi.ts";
import { usePageReads } from "./useAnswer.ts";
import { useConfirm } from "../../../ui/ConfirmProvider.tsx";
import { useToast } from "../../../ui/ToastProvider.tsx";
import { useT } from "../../../lib/i18n/index.ts";
import { fmtDate } from "./tokenDate.ts";
import { RecentCalls } from "./RecentCalls.tsx";
import { endpointLabel } from "./tokenEndpoint.ts";

/** `lists` and `fresh` as in TokensTab.tsx. */
export function ConnectedApps({ lists, fresh }: { lists?: Pick<ConnectLists, "apps">; fresh?: string } = {}) {
  const tr = useT();
  const confirm = useConfirm();
  const toast = useToast();
  const [view, setView] = useState<{ enabled: boolean; grants: Grant[] } | null>(null);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState<string | null>(null);
  const report = lists?.apps.set;
  const begin = usePageReads(lists?.apps.lost);
  const load = useCallback(async (wrote = false) => {
    const read = begin(wrote);
    try {
      const res = await listMcpOAuthGrants();
      if (res && !isOk(res)) {
        if (read.failed()) setError(errText(res.error));
        return;
      }
      if (!res) {
        read.failed();
        return;
      }
      const whole = wholeGrants(res);
      if (!whole) throw new Error("no list");
      if (!read.answered()) return;
      setView(whole);
      report?.(whole);
      setError("");
    } catch {
      if (read.failed()) setError(tr("tokens.apps_load_failed"));
    }
  }, [tr, report, begin]);
  useEffect(() => {
    void load();
  }, [load, fresh]);
  const revoke = async (g: Grant) => {
    const ok = await confirm({
      title: tr("tokens.apps_revoke_title"),
      body: tr("tokens.apps_revoke_body", { name: g.client_name || tr("tokens.unnamed") }),
      confirmLabel: tr("tokens.revoke"),
      danger: true,
    });
    if (!ok) return;
    setBusy(g.id);
    try {
      const res = await revokeMcpOAuthGrant(g.id);
      if (!res.ok && res.status !== 404) {
        toast(tr("tokens.apps_revoke_failed"));
        return;
      }
      await load(true);
    } catch {
      toast(tr("tokens.apps_revoke_failed"));
    } finally {
      setBusy(null);
    }
  };
  if (view && !view.enabled) return null;
  if (!view) return error ? <p role="alert" className="muted">{error}</p> : null;
  const date = (ts: number) => ts ? fmtDate(new Date(ts * 1000).toISOString()) : tr("tokens.apps_never_used");
  return (
    <section data-settings-item="tokens.apps">
      {error && <p role="alert">{error}</p>}
      {view.grants.length === 0 ? <p className="muted">{tr("tokens.apps_empty")}</p> : (
        <div className="conn-table">
          <table className="pat-table">
            <thead><tr>
              <th>{tr("tokens.apps_client")}</th><th>{tr("tokens.apps_redirect")}</th>
              <th>{tr("tokens.apps_tenant")}</th><th>{tr("tokens.endpoint")}</th><th>{tr("tokens.scope")}</th>
              <th>{tr("tokens.apps_created")}</th><th>{tr("tokens.th_last_used")}</th><th />
            </tr></thead>
            {view.grants.map((g) => <tbody key={g.id}><tr>
              <td>{g.client_name || tr("tokens.unnamed")}<small className="muted" style={{ display: "block" }}>{tr("tokens.apps_self_declared")}</small></td>
              <td>{g.redirect_host}</td><td>{g.tenant}</td><td>{endpointLabel(tr, g.endpoint)}</td><td>{g.scope}</td>
              <td>{date(g.created_at)}</td><td>{date(g.last_used_at)}</td>
              <td><button type="button" className="btn-ghost" disabled={busy !== null} onClick={() => revoke(g)}>{tr("tokens.revoke")}</button></td>
            </tr><tr><td colSpan={8}><RecentCalls url={`api/mcp-oauth/grants/${encodeURIComponent(g.id)}/calls`} /></td></tr></tbody>)}
          </table>
        </div>
      )}
    </section>
  );
}
