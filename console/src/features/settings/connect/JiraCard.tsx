import { NO_AUTOFILL } from "../../../ui/noAutofill.ts";
import { useState } from "react";
import { useToast } from "../../../ui/ToastProvider.tsx";
import { deleteJira, getConnections, putJiraSite, putJiraToken, startJiraOAuth, type JiraConn } from "./connectApi.ts";
import { usePolling } from "../parts/usePolling.ts";
import { Hint, DisconnectButton } from "../parts/providerCard.tsx";
import { isOk } from "../api.ts";
import { useT } from "../../../lib/i18n/index.ts";
import { useReportDirty } from "../parts/dirtyScope.tsx";
import { ConnectBox, ConnectSection } from "./ConnectFrame.tsx";
import { jiraLacks } from "./connectState.ts";

// JiraCard (docs/log/80 P1 / §80.17). Two ways in:
//
//   - OAuth (Atlassian 3LO) — one button, scoped access, nothing to paste. Needs the
//     tenant administrator to have registered an app, which is why the button is gated
//     on /api/git-oauth rather than discovered by pressing it.
//   - An API token — three fields, because Jira's REST v3 is HTTP Basic over
//     "<account email>:<API token>", so the email is a credential too.
//
// The token path is kept, not replaced: a tenant with no registered app has no other
// way in, and that is the state every deployment starts in.
//
// Either way the credentials stay container-side; the CP only ever passes them through.
export function JiraCard({ st, reload, onSignIn, oauthAvailable }: { st: JiraConn | undefined; reload: () => void; onSignIn: () => void; oauthAvailable: boolean }) {
  const tr = useT();
  const toast = useToast();
  const poll = usePolling();
  const [mode, setMode] = useState<"idle" | "waiting" | "token">("idle");
  const [status, setStatus] = useState("");
  const [site, setSite] = useState("");
  const [email, setEmail] = useState("");
  const [token, setToken] = useState("");
  useReportDirty(mode === "token" && (site !== "" || email !== "" || token !== ""));
  const [busy, setBusy] = useState(false);
  const ready = !!site.trim() && !!email.trim() && !!token.trim();

  const startOAuth = async () => {
    const res = await startJiraOAuth();
    if (!isOk(res) || !res.authorize_url) {
      const err = res && !isOk(res) ? res.error : undefined;
      if (err?.code === "not_configured") toast(tr("tracker.jira_oauth_unconfigured"), { kind: "warn" });
      else toast(tr("git.oauth_start_failed", { msg: err?.message || "" }));
      return;
    }
    window.open(res.authorize_url, "_blank", "noopener");
    onSignIn();
    setMode("waiting");
    setStatus(tr("tracker.jira_waiting"));
    // Authorization happens in another browser tab and the save happens CP -> Agent, so all
    // this side can do is poll for the connection turning connected (as Bitbucket does).
    poll({
      deadlineMs: 5 * 60 * 1000,
      firstDelayMs: 2500,
      onExpire: () => setStatus(tr("tracker.jira_timeout")),
      step: async () => {
        let d;
        try {
          d = await getConnections();
        } catch {
          d = null;
        }
        if (isOk(d) && d.jira && d.jira.connected) {
          setMode("idle");
          reload();
          return { stop: true };
        }
        return { stop: false, nextMs: 2000 };
      },
    });
  };

  const saveToken = async () => {
    if (!ready) return;
    setBusy(true);
    try {
      const res = await putJiraToken({
        site: site.trim(),
        email: email.trim(),
        token: token.trim(),
      });
      if (res && !isOk(res)) {
        toast(tr("conn.connect_failed", { msg: String(res.error.message || res.error) }));
        return;
      }
      setSite("");
      setEmail("");
      setToken("");
      setMode("idle");
      reload();
    } finally {
      setBusy(false);
    }
  };

  const pickSite = async (cloudId: string) => {
    const res = await putJiraSite(cloudId);
    if (res && !isOk(res)) {
      toast(tr("conn.connect_failed", { msg: String(res.error.message || res.error) }));
      return;
    }
    reload();
  };

  const disconnect = async () => {
    await deleteJira();
    reload();
  };

  const sites = st?.sites || [];
  const lacks = st?.connected ? jiraLacks(st) : [];

  return (
    <>
      {st?.connected && (
        <ConnectBox>
          <div className="p-who">
            <span className="p-em">{st.account || st.email}</span>
            <span className="p-pl">{st.authKind === "oauth" ? tr("tracker.jira_via_oauth") : tr("tracker.jira_via_token")}</span>
            {st.site && <span className="p-pl">{String(st.site).replace(/^https:\/\//, "")}</span>}
            <DisconnectButton onClick={disconnect} />
          </div>
          {lacks.includes("software") && <Hint>{tr("tracker.jira_software_missing")}</Hint>}
          {lacks.includes("confluence") && <Hint>{tr("tracker.confluence_missing")}</Hint>}
          {lacks.includes("confluence-outdated") && <Hint>{tr("tracker.confluence_outdated")}</Hint>}
        </ConnectBox>
      )}
      {!st?.connected && (
        <ConnectSection title="connpage.ways">
          <ConnectBox>
            {mode === "waiting" ? (
              <div className="p-body">
                <p className="muted">{status}</p>
                <button onClick={() => setMode("idle")}>{tr("common.cancel")}</button>
              </div>
            ) : (
              <div className="p-body">
                {mode !== "token" && (
                  <div className="flow">
                    <button disabled={!oauthAvailable} onClick={() => void startOAuth()}>
                      {tr("tracker.jira_connect_oauth")}
                    </button>
                    <button onClick={() => setMode("token")}>{tr("tracker.jira_use_token")}</button>
                  </div>
                )}
                {!oauthAvailable && mode !== "token" && <Hint>{tr("tracker.jira_oauth_unconfigured")}</Hint>}
                {mode === "token" && (
                  <>
                    <div className="flow">
                      <input {...NO_AUTOFILL} className="cinput" type="url" placeholder={tr("ops.jira_site_placeholder")} value={site} onChange={(e) => setSite(e.target.value)} />
                    </div>
                    <div className="flow">
                      <input className="cinput" type="email" autoComplete="email" placeholder={tr("ops.jira_email_placeholder")} value={email} onChange={(e) => setEmail(e.target.value)} />
                    </div>
                    <div className="flow">
                      <input {...NO_AUTOFILL} className="cinput" type="password" placeholder={tr("ops.jira_token_placeholder")} value={token} onChange={(e) => setToken(e.target.value)} />
                      <button disabled={busy || !ready} onClick={() => void saveToken()}>
                        {busy ? tr("admin.checking") : tr("conn.connect")}
                      </button>
                    </div>
                    <Hint>{tr("ops.jira_hint")}</Hint>
                  </>
                )}
              </div>
            )}
          </ConnectBox>
        </ConnectSection>
      )}
      {/* One authorization can cover several sites, and only the user knows which one
          holds their work — so do not silently settle on the first (docs/log/80 §80.17). */}
      {st?.connected && sites.length > 1 && (
        <ConnectSection title="connpage.settings">
          <ConnectBox>
            <div className="p-settings">
              <label className="ps-row">
                <span className="ps-label">{tr("tracker.jira_site")}</span>
                <select value={st.cloudId || ""} onChange={(e) => void pickSite(e.target.value)}>
                  {sites.map((s) => (
                    <option key={s.cloudId} value={s.cloudId}>
                      {s.name || s.url.replace(/^https:\/\//, "")}
                    </option>
                  ))}
                </select>
              </label>
            </div>
          </ConnectBox>
        </ConnectSection>
      )}
    </>
  );
}
