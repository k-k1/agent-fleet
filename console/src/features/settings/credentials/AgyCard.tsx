import { useState } from "react";
import { errDetail, raw } from "../../../core/api/client.ts";
import { startAgyLogin, completeAgyLogin } from "./credentialsApi.ts";
import { useToast } from "../../../ui/ToastProvider.tsx";
import { useT } from "../../../lib/i18n/index.ts";
import { kindDisplayName } from "../../../lib/sessionkind.ts";
import { ProviderCard, StatusPill, Hint, DisconnectButton, ReauthButton } from "../parts/providerCard.tsx";
import { ConnPaused, type LoginFlow } from "../agents/AgentCardParts.tsx";
import type { ProviderConn } from "../../../types/session.ts";
import { NO_AUTOFILL } from "../../../ui/noAutofill.ts";
import { useReportDirty } from "../parts/dirtyScope.tsx";

// The errors the Agent answers once it has taken the flow, plus no_flow: a second attempt with the
// same flow_id can only fail. Any other error (a workspace still starting, a gateway's own page)
// may have come before that, so the form and the code stay.
const FLOW_SPENT = new Set(["login_failed", "install_failed", "write_failed", "login_change_unrecorded", "no_flow"]);

export function AgyCard({
  running,
  st,
  reload,
}: {
  running: boolean;
  st: ProviderConn | undefined;
  reload: () => void;
}) {
  const tr = useT();
  const toast = useToast();
  const [flow, setFlow] = useState<LoginFlow | null>(null);
  const [code, setCode] = useState("");
  useReportDirty(flow !== null && code !== "");
  const [busy, setBusy] = useState(false);
  // Fixed to "oauth" while M1; the selector ships disabled so the M2 wiring
  // (method: "gcp-project" + project_id) has its place already cut.
  const method = "oauth";

  const start = async () => {
    setBusy(true);
    try {
      const res = await startAgyLogin(method);
      if (!res || res.error || !res.url) {
        toast(tr("agents.agy_auth_failed", { msg: res?.error ? errDetail(res.error) : "" }));
        return;
      }
      window.open(res.url, "_blank", "noopener");
      setFlow({ url: res.url, flow_id: res.flow_id });
    } finally {
      setBusy(false);
    }
  };
  const complete = async () => {
    // Same autofill guard as ClaudeCard: cut anything from http(s):// on, in case
    // a password manager appended a URL to the pasted authorization code.
    let c = code.trim();
    const u = c.search(/https?:\/\//i);
    if (u > 0) c = c.slice(0, u).trim();
    if (!c) return;
    setBusy(true);
    try {
      const r = await completeAgyLogin(flow!.flow_id, c);
      if (r && r.error) {
        toast(tr("conn.connect_failed", { msg: errDetail(r.error) }));
        if (FLOW_SPENT.has(r.error.code ?? "")) {
          setFlow(null);
          setCode("");
        }
        return;
      }
      setFlow(null);
      setCode("");
      reload();
    } finally {
      setBusy(false);
    }
  };
  const disconnect = async () => {
    await raw("api/connections/agy", { method: "DELETE" });
    reload();
  };

  const unsupported = st?.supported === false;
  return (
    <ProviderCard
      id="agy"
      data-settings-item="credentials.agy"
      name={kindDisplayName("agy")}
      status={
        running ? (
          <StatusPill on={st?.connected}>{st?.connected ? tr("conn.connected") : tr("conn.disconnected")}</StatusPill>
        ) : undefined
      }
    >
      {/* agy runs here only because its FIPS build's hardware RNG was masked out
          (workspace/agent/internal/hostcaps). Legitimate, but not the shipped
          configuration — state it rather than leave it to a log nobody reads. */}
      {st?.rdrand_masked && <p className="ps-note p-card-note">{tr("agents.agy_rdrand_masked")}</p>}
      {!running ? (
        <ConnPaused />
      ) : unsupported ? (
        <div className="p-desc">{tr("agents.agy_unsupported", { reason: st?.reason || "" })}</div>
      ) : flow ? (
        // Before the connection state: re-auth opens the flow while the card is still connected.
        <>
          <div className="p-desc">{tr("agents.agy_desc_flow")}</div>
          <div className="p-body">
            <Hint>
              {tr("agents.claude_hint_1")}
              <a href={flow.url} target="_blank" rel="noopener" className="flow-link">
                {tr("agents.claude_signin_link")}
              </a>
              {tr("agents.claude_hint_2")}
            </Hint>
            <div className="flow">
              <input
                className="cinput"
                type="text"
                name="agy-oauth-code"
                placeholder={tr("agents.paste_code")}
                value={code}
                onChange={(e) => setCode(e.target.value)}
                {...NO_AUTOFILL}
                autoCorrect="off"
                autoCapitalize="off"
                spellCheck={false}
                data-1p-ignore
                data-lpignore="true"
                data-form-type="other"
                autoFocus
              />
              <button disabled={busy} onClick={complete}>
                {tr("agents.complete")}
              </button>
              <button
                className="ghost"
                onClick={() => {
                  setFlow(null);
                  setCode("");
                }}
              >
                {tr("common.cancel")}
              </button>
            </div>
          </div>
        </>
      ) : st?.connected ? (
        <div className="p-who">
          <span className="p-em" title={st.email || tr("conn.connected")}>
            {st.email || tr("conn.connected")}
          </span>
          {st.plan && <span className="p-pl">{st.plan}</span>}
          <ReauthButton disabled={busy} onClick={() => void start()} />
          <DisconnectButton disabled={busy} onClick={disconnect} />
        </div>
      ) : (
        <>
          <div className="p-desc">{tr("agents.agy_desc")}</div>
          <div className="p-body">
            <div className="flow">
              <select className="cinput" value={method} disabled title={tr("agents.agy_method_label")}>
                <option value="oauth">{tr("agents.agy_method_oauth")}</option>
                <option value="gcp-project" disabled>
                  {tr("agents.agy_method_gcp")}
                </option>
              </select>
              <button disabled={busy} onClick={start}>
                {tr("agents.oauth_connect")}
              </button>
            </div>
          </div>
        </>
      )}
    </ProviderCard>
  );
}
