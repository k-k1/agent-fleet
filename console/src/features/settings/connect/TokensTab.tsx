import { NO_AUTOFILL } from "../../../ui/noAutofill.ts";
import { useCallback, useEffect, useRef, useState } from "react";
import { rel } from "../../../core/api/client.ts";
import { useConfirm } from "../../../ui/ConfirmProvider.tsx";
import { useToast } from "../../../ui/ToastProvider.tsx";
import { useT } from "../../../lib/i18n/index.ts";
import { isOk } from "../api.ts";
import { usePageReads } from "./useAnswer.ts";
import { Row } from "../parts/controls.tsx";
import { fmtDate } from "./tokenDate.ts";
import { endpointLabel } from "./tokenEndpoint.ts";
import { ConnectSection } from "./ConnectFrame.tsx";
import type { ConnectLists } from "./connectLists.ts";
import { createPat, deletePat, listPats, type PatIssued, type PatToken } from "./connectApi.ts";
import { RecentCalls } from "./RecentCalls.tsx";
import { TokenCapabilities } from "./TokenCapabilities.tsx";
import { useReportEdited } from "../parts/dirtyScope.tsx";

// TokensTab issues and revokes Personal Access Tokens for the MCP endpoint
// (docs/decisions/0006, P3-6). A token carries the issuer's identity+membership;
// role is resolved live at call time, scope is fixed here and capped at the
// issuer's ceiling. The secret is shown exactly once.

/** `lists` is what the list of connections knows: the page tells it what it reads. It reads again when
 *  `fresh` changes. */
export function TokensTab({ lists, fresh }: { lists?: Pick<ConnectLists, "tokens">; fresh?: string } = {}) {
  const askConfirm = useConfirm();
  const toast = useToast();
  const tr = useT();
  const [tokens, setTokens] = useState<PatToken[] | null>(null);
  const [ceiling, setCeiling] = useState("write");
  // The deployment's longest token lifetime (AF_PAT_MAX_DAYS); there is no "never".
  const [maxTtl, setMaxTtl] = useState(365);
  const [err, setErr] = useState("");
  const [name, setName] = useState("");
  const [scope, setScope] = useState("write");
  const [ttl, setTtl] = useState("90");
  const [endpoint, setEndpoint] = useState("mcp");
  // Issuing a token clears the name and leaves the choices as they are for the next one.
  const [issuedWith, setIssuedWith] = useState({ scope, ttl, endpoint });
  const [issued, setIssued] = useState<PatIssued | null>(null); // the once-shown secret
  const [busy, setBusy] = useState(false);

  // Offered lifetimes: the usual three that fit under the deployment cap, plus the cap itself when
  // it is none of them. The selection falls back to 90 days, or to the cap when 90 is not offered.
  const ttlOptions = [90, 30, 365].filter((d) => d <= maxTtl);
  if (!ttlOptions.includes(maxTtl)) ttlOptions.push(maxTtl);
  const offeredTtl = (v: string) => (ttlOptions.includes(parseInt(v, 10)) ? v : String(ttlOptions.includes(90) ? 90 : maxTtl));
  const ttlValue = offeredTtl(ttl);
  useReportEdited([name, scope, ttlValue, endpoint], ["", issuedWith.scope, offeredTtl(issuedWith.ttl), issuedWith.endpoint]);
  const ttlLabel = (d: number) =>
    d === 90 ? tr("tokens.ttl_90") : d === 30 ? tr("tokens.ttl_30") : d === 365 ? tr("tokens.ttl_365") : tr("tokens.ttl_n", { n: d });

  const report = lists?.tokens.set;
  const held = useRef<PatToken[]>([]);
  held.current = tokens ?? lists?.tokens.value ?? [];
  const begin = usePageReads(lists?.tokens.lost);
  const load = useCallback((wrote = false) => {
    const read = begin(wrote);
    setErr("");
    listPats()
      .then((res) => {
        if (res && !isOk(res)) {
          if (read.failed()) setErr(res.error.message || tr("tokens.fetch_failed"));
          return;
        }
        // A reply with no list must not read as "no tokens".
        if (!Array.isArray(res?.tokens)) throw new Error("no list");
        if (!read.answered()) return;
        setTokens(res.tokens);
        report?.(res.tokens);
        if (res.ceiling) setCeiling(res.ceiling);
        if (res.max_ttl_days && res.max_ttl_days > 0) setMaxTtl(res.max_ttl_days);
      })
      .catch(() => {
        if (read.failed()) setErr(tr("tokens.load_failed"));
      });
  }, [tr, report, begin]);
  useEffect(() => load(), [load, fresh]);

  const create = async () => {
    setBusy(true);
    const res = await createPat({
      name: name.trim(),
      scope,
      ttl_days: parseInt(ttlValue, 10),
      endpoint,
    });
    setBusy(false);
    if (res && !isOk(res)) {
      toast(tr("tokens.issue_failed", { msg: res.error.message || "" }));
      return;
    }
    setIssued(res);
    setName("");
    setIssuedWith({ scope, ttl, endpoint });
    // The new token is known without the read below. Were that to fail, the list would be in doubt while it is
    // empty, and the page hidden with the value that is shown only once.
    const { token: _secret, id, ...rest } = res ?? { token: "" };
    if (id) {
      const now = [...held.current.filter((x) => x.id !== id), { id, ...rest }];
      setTokens(now);
      report?.(now);
    }
    load(true);
  };

  const revoke = async (id: string) => {
    const ok = await askConfirm({
      title: tr("tokens.revoke_title"),
      body: tr("tokens.revoke_body"),
      confirmLabel: tr("tokens.revoke_confirm"),
      danger: true,
    });
    if (!ok) return;
    await deletePat(id);
    load(true);
  };

  // The memory endpoint offers no admin tier, so leaving it selected would show one scope and
  // send another; the state itself is lowered, and stays lowered if the endpoint is switched back.
  const changeEndpoint = (next: string) => {
    setEndpoint(next);
    if (next === "memory" && scope === "admin:dangerous") setScope("write");
  };

  const scopeOptions = ["read", "write"];
  // The memory tools stop at write, so the memory endpoint never offers more.
  if (ceiling === "admin:dangerous" && endpoint !== "memory") scopeOptions.push("admin:dangerous");

  const mcpURL = rel("mcp");
  const memoryURL = rel("mcp/memory");
  const issuedMemory = issued?.endpoint === "memory";

  // A ready-to-paste .mcp.json for Claude Code (Streamable HTTP server). The PAT
  // already carries the issuer's identity+membership, so no tenant header is needed
  // — just the Bearer. Built only while the once-shown secret is in hand.
  const mcpJson = issued
    ? JSON.stringify(
        {
          mcpServers: {
            [issuedMemory ? "agent-fleet-memory" : "agent-fleet"]: {
              type: "http",
              url: issuedMemory ? memoryURL : mcpURL,
              headers: { Authorization: `Bearer ${issued.token}` },
            },
          },
        },
        null,
        2,
      )
    : "";

  return (
    <div className="display-settings">
      <p className="muted ds-note">{tr("tokens.intro")}</p>

      {issued && (
        <div className="pat-issued" data-settings-item="tokens.issue">
          <div className="pat-issued-head">✅ {tr("tokens.issued_head")}</div>
          <p className="muted ds-note">{tr("tokens.session_warning")}</p>
          <code className="pat-secret">{issued.token}</code>
          <div className="pat-issued-actions">
            <button
              type="button"
              onClick={() => navigator.clipboard?.writeText(issued.token)}
            >
              {tr("tokens.copy_token")}
            </button>
            <button type="button" className="btn-ghost" onClick={() => setIssued(null)}>
              {tr("common.close")}
            </button>
          </div>

          <div className="pat-tmpl-head">
            {tr("tokens.mcp_json_head_1")}
            <code>.mcp.json</code>
            {tr("tokens.mcp_json_head_2")}
            <code>{issuedMemory ? "agent-fleet-memory" : "agent-fleet"}</code>
            {tr("tokens.mcp_json_head_3")}
          </div>
          <pre className="pat-tmpl">{mcpJson}</pre>
          <div className="pat-issued-actions">
            <button type="button" onClick={() => navigator.clipboard?.writeText(mcpJson)}>
              {tr("tokens.copy_mcp_json")}
            </button>
          </div>
        </div>
      )}

      {err && <p className="muted pad">{err}</p>}
      {tokens?.length === 0 && <p className="muted ds-note">{tr("connpage.no_entries")}</p>}
      {tokens && tokens.length > 0 && (
        <div className="conn-table">
          <table className="pat-table" data-settings-item="tokens.list">
            <thead>
              <tr>
                <th>{tr("tokens.name")}</th>
                <th>{tr("tokens.endpoint")}</th>
                <th>{tr("tokens.scope")}</th>
                <th>{tr("tokens.th_expiry")}</th>
                <th>{tr("tokens.th_last_used")}</th>
                <th />
              </tr>
            </thead>
            {tokens.map((t) => (
              <tbody key={t.id}>
                <tr className={t.revoked ? "pat-revoked" : ""}>
                  <td>{t.name || tr("tokens.unnamed")}</td>
                  <td>{endpointLabel(tr, t.endpoint)}</td>
                  <td>{t.scope}</td>
                  <td>{fmtDate(t.expires_at) || tr("tokens.ttl_never")}</td>
                  <td>{fmtDate(t.last_used_at) || "—"}</td>
                  <td>
                    {t.revoked ? (
                      <span className="muted">{tr("tokens.revoked")}</span>
                    ) : (
                      <button type="button" className="btn-ghost" onClick={() => revoke(t.id)}>
                        {tr("tokens.revoke")}
                      </button>
                    )}
                  </td>
                </tr>
                {!t.revoked && (
                  <tr>
                    <td colSpan={6}><RecentCalls url={`api/pat/${encodeURIComponent(t.id)}/calls`} /></td>
                  </tr>
                )}
              </tbody>
            ))}
          </table>
        </div>
      )}

      <ConnectSection title="tokens.issue">
      <p className="muted ds-note">{tr("tokens.session_warning")}</p>

      <div className="pat-form" data-settings-item="tokens.issue">
        <Row label={tr("tokens.name")}>
          <input {...NO_AUTOFILL}
            type="text"
            value={name}
            placeholder={tr("tokens.name_placeholder")}
            onChange={(e) => setName(e.target.value)}
          />
        </Row>
        <Row label={tr("tokens.endpoint")}>
          <select value={endpoint} onChange={(e) => changeEndpoint(e.target.value)}>
            <option value="mcp">{tr("tokens.endpoint_mcp")}</option>
            <option value="memory">{tr("tokens.endpoint_memory")}</option>
          </select>
        </Row>
        <Row label={tr("tokens.scope")}>
          <select value={scope} onChange={(e) => setScope(e.target.value)}>
            {scopeOptions.map((s) => (
              <option key={s} value={s}>
                {s === "read"
                  ? tr("tokens.scope_read")
                  : s === "write"
                    ? tr("tokens.scope_write")
                    : tr("tokens.scope_admin")}
              </option>
            ))}
          </select>
        </Row>
        <Row label={tr("tokens.expiry")}>
          <select value={ttlValue} onChange={(e) => setTtl(e.target.value)}>
            {ttlOptions.map((d) => (
              <option key={d} value={String(d)}>
                {ttlLabel(d)}
              </option>
            ))}
          </select>
        </Row>
        <div className="ds-row">
          <span className="ds-label" />
          <button type="button" onClick={create} disabled={busy}>
            {busy ? tr("tokens.issuing") : tr("tokens.issue")}
          </button>
        </div>
      </div>

      <p className="muted ds-note">
        {tr("tokens.mcp_endpoint_pre")}
        <code>{mcpURL}</code>
        {tr("tokens.mcp_endpoint_mid1")}
        <code>Authorization: Bearer &lt;token&gt;</code>
        {tr("tokens.mcp_endpoint_mid2")}
      </p>
      <p className="muted ds-note">
        {tr("tokens.mcp_memory_endpoint_pre")}
        <code>{memoryURL}</code>
        {tr("tokens.mcp_memory_endpoint_post")}
      </p>
      </ConnectSection>

      <TokenCapabilities />
    </div>
  );
}

