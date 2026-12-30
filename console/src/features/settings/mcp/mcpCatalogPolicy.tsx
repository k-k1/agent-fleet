// The tenant's MCP catalog policy (ADR 0150 decision 6): which badges its members may add from the
// catalog. An admin card on the tenant's MCP section. The policy steers the catalog and is no
// boundary (a member can still add any server by its URL; the egress allowlist stops requests), and
// the card says so. It can be set while the deployment has the catalog off, for when it is on.
import { useEffect, useState } from "react";
import { errText } from "../../../core/api/client.ts";
import { useT } from "../../../lib/i18n/index.ts";
import type { MsgKey } from "../../../lib/i18n/index.ts";
import { isOk } from "../api.ts";
import type { ErrorReply } from "../api.ts";
import { Choice } from "../parts/controls.tsx";
import { getCatalogPolicy, putCatalogPolicy } from "./mcpCatalogApi.ts";
import { CATALOG_POLICIES } from "./mcpCatalogWire.ts";
import type { CatalogPolicy, CatalogPolicyWire } from "./mcpCatalogWire.ts";
import { POLICY_LABEL } from "./mcpCatalogBadge.tsx";

const DESC: Record<CatalogPolicy, MsgKey> = {
  official: "mcp.catalog_policy_official_desc",
  "own-domain": "mcp.catalog_policy_own-domain_desc",
  "not-warning": "mcp.catalog_policy_not-warning_desc",
};

export function CatalogPolicyCard({ slug }: { slug: string }) {
  const tr = useT();
  const [wire, setWire] = useState<CatalogPolicyWire | null>(null);
  const [err, setErr] = useState("");
  // What the last change came to, said in the card (it also sits in admin screens without toasts).
  const [said, setSaid] = useState<{ ok: boolean; text: string } | null>(null);
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    let live = true;
    setWire(null);
    setErr("");
    void getCatalogPolicy(slug)
      .then((r) => {
        if (!live) return;
        if (isOk(r)) setWire(r);
        else setErr(tr("mcp.catalog_policy_load_failed", { msg: errText(r?.error) }));
      })
      .catch((e: unknown) => live && setErr(tr("mcp.catalog_policy_load_failed", { msg: errText(e instanceof Error ? e.message : String(e)) })));
    return () => {
      live = false;
    };
  }, [slug, tr]);

  const choose = async (p: CatalogPolicy) => {
    if (busy || !wire || (p === wire.policy && !wire.isDefault)) return;
    setBusy(true);
    setSaid(null);
    try {
      const r = await putCatalogPolicy(slug, p).catch(
        (e: unknown): ErrorReply => ({ error: { message: e instanceof Error ? e.message : String(e) } }),
      );
      if (!isOk(r)) {
        setSaid({ ok: false, text: tr("mcp.catalog_policy_failed", { msg: errText(r?.error) }) });
        return;
      }
      setWire(r);
      setSaid({ ok: true, text: tr("mcp.catalog_policy_saved") });
    } finally {
      setBusy(false);
    }
  };

  return (
    <section className="admin-panel mcp-catalog-policy-card" data-settings-item="tenant.mcp.catalog-policy" data-testid="mcp-catalog-policy-card">
      <h4>{tr("mcp.catalog_policy_title")}</h4>
      <p className="muted">{tr("mcp.catalog_policy_intro")}</p>
      {err && <p className="form-err">{err}</p>}
      {wire && (
        <>
          <Choice<CatalogPolicy>
            value={wire.policy}
            options={CATALOG_POLICIES.map((p) => [p, tr(POLICY_LABEL[p])] as const)}
            onChange={(p) => void choose(p)}
          />
          <p className="muted">{tr(DESC[wire.policy] ?? DESC.official)}</p>
          {wire.isDefault && <p className="ps-note">{tr("mcp.catalog_policy_default")}</p>}
          {!wire.served && <p className="ps-note">{tr("mcp.catalog_policy_not_served")}</p>}
          {said && (
            <p className={said.ok ? "muted" : "form-err"} role="status">
              {said.text}
            </p>
          )}
        </>
      )}
    </section>
  );
}
