import { NO_AUTOFILL } from "../../../ui/noAutofill.ts";
import { useEffect, useState } from "react";
import { usePolling } from "../parts/usePolling.ts";
import { Icon } from "../../../ui/Icon.tsx";
import { useToast } from "../../../ui/ToastProvider.tsx";
import { DeviceSteps, DisconnectButton, IssueLink, Hint } from "../parts/providerCard.tsx";
import { useT } from "../../../lib/i18n/index.ts";
import { isOk } from "../api.ts";
import { IdentityFields } from "./IdentityFields.tsx";
import { ConnectBox, ConnectSection } from "./ConnectFrame.tsx";
import {
  connectBitbucketToken,
  connectGithubToken,
  deleteSvnServer,
  disconnectBitbucket,
  disconnectGithub,
  getConnections,
  pollGithubOAuth,
  putGlobalGitIdentity,
  putSvnServer,
  replyError,
  startBitbucketOAuth,
  startGithubOAuth,
  type GitHostConn,
  type GitIdentity,
  type SvnServer,
} from "./connectApi.ts";
import { useReportDirty, useReportEdited } from "../parts/dirtyScope.tsx";

interface CardProps {
  st: GitHostConn | undefined;
  reload: () => void;
  /** Whether "connect with OAuth" may be offered: the tenant has registered an app for this provider, or
   *  whether it has is not known. */
  oauthAvailable: boolean;
}

// SvnCard — saved Subversion credentials (docs/log/41 amendment).
//
// SVN has no OAuth and no device flow: a server is a URL and a password, so this card is
// a small table rather than a connect button. It exists because until now the ONLY place a
// credential could be entered was the checkout dialog, and declining its "save" opt-in
// left no way back — the per-working-copy "re-authenticate" action covers a copy that
// exists, and this covers the rest (adding one before the checkout, or fixing a password
// that was rotated on the server).
export function SvnCard({ servers, reload }: { servers: SvnServer[]; reload: () => void }) {
  const tr = useT();
  const toast = useToast();
  const [prefix, setPrefix] = useState("");
  const [user, setUser] = useState("");
  const [pass, setPass] = useState("");
  const [trust, setTrust] = useState(false);
  useReportDirty(prefix !== "" || user !== "" || pass !== "" || trust);
  const [busy, setBusy] = useState(false);

  const save = async () => {
    const p = prefix.trim();
    if (!p || busy) return;
    setBusy(true);
    try {
      const res = await putSvnServer({
        urlPrefix: p,
        username: user.trim(),
        password: pass,
        trustCert: trust,
      });
      if (res && !isOk(res)) {
        toast(tr("common.save_failed_msg", { msg: String(res.error.message || res.error) }));
        return;
      }
      setPrefix("");
      setUser("");
      setPass("");
      setTrust(false);
      reload();
    } finally {
      setBusy(false);
    }
  };
  const forget = async (p: string) => {
    await deleteSvnServer(p);
    reload();
  };

  return (
    <>
      {servers.length > 0 ? (
        <ConnectBox>
          {servers.map((s) => (
            <div className="p-who" key={s.urlPrefix}>
              <span className="p-em">{s.urlPrefix}</span>
              {/* A trust-only entry (cert trusted, no account) is a real and confusing state —
                  updates work against a self-signed server yet nothing authenticates — so it is
                  named rather than shown as a blank column. */}
              <span className="p-pl">{s.username || tr("git.svn_no_user")}</span>
              {s.trustCert && <span className="p-pl">{tr("git.svn_trusted_cert")}</span>}
              <DisconnectButton onClick={() => void forget(s.urlPrefix)} />
            </div>
          ))}
        </ConnectBox>
      ) : (
        <p className="muted ds-note">{tr("connpage.no_entries")}</p>
      )}
      <ConnectSection title="git.forge_add_status">
        <ConnectBox>
          <div className="p-body">
            <div className="gi-row">
              <input {...NO_AUTOFILL}
                className="cinput"
                placeholder={tr("git.svn_prefix_ph")}
                value={prefix}
                onChange={(e) => setPrefix(e.target.value)}
              />
              <input autoComplete="username" className="cinput" placeholder={tr("git.svn_user_ph")} value={user} onChange={(e) => setUser(e.target.value)} />
              <input
                className="cinput"
                type="password"
                placeholder={tr("git.svn_pass_ph")}
                value={pass}
                onChange={(e) => setPass(e.target.value)}
                {...NO_AUTOFILL}
              />
              <button disabled={busy || !prefix.trim()} onClick={save}>
                {tr("common.save")}
              </button>
            </div>
            <label className="pmcp-secrets-toggle">
              <input type="checkbox" checked={trust} onChange={(e) => setTrust(e.target.checked)} />
              {tr("git.svn_trust")}
            </label>
          </div>
        </ConnectBox>
      </ConnectSection>
    </>
  );
}

// GlobalIdentity edits the ~/.gitconfig default identity — used for repos that match no
// connected provider (no remote / direct-dir sessions).
export function GlobalIdentity({ identity, onSaved }: { identity: GitIdentity; onSaved: (id: GitIdentity) => void }) {
  const tr = useT();
  const toast = useToast();
  const [name, setName] = useState(identity.name);
  const [email, setEmail] = useState(identity.email);
  const [busy, setBusy] = useState(false);
  const [saved, setSaved] = useState([identity.name, identity.email]);
  useReportEdited([name.trim(), email.trim()], saved);
  // A later answer changes the fields only where nothing was typed into them.
  useEffect(() => {
    setName((cur) => (cur === saved[0] ? identity.name : cur));
    setEmail((cur) => (cur === saved[1] ? identity.email : cur));
    setSaved([identity.name, identity.email]);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [identity.name, identity.email]);
  const save = async () => {
    setBusy(true);
    try {
      const next = { name: name.trim(), email: email.trim() };
      const res = await putGlobalGitIdentity(next);
      if (res && !isOk(res)) {
        toast(tr("common.save_failed_msg", { msg: String(res.error.message || res.error) }));
        return;
      }
      setSaved([next.name, next.email]);
      onSaved(next);
      toast(tr("git.global_identity_saved"), { kind: "success" });
    } finally {
      setBusy(false);
    }
  };
  return (
    <ConnectBox>
      <div className="git-identity git-identity-solo">
        <div className="gi-row">
          <input autoComplete="name" className="cinput" placeholder="name" value={name} onChange={(e) => setName(e.target.value)} />
          <input autoComplete="email" className="cinput" placeholder="email" value={email} onChange={(e) => setEmail(e.target.value)} />
          <button disabled={busy} onClick={save}>
            {tr("common.save")}
          </button>
        </div>
      </div>
    </ConnectBox>
  );
}

// installURL is set (possibly "") when the tenant's app is a GitHub App, which reaches only
// the repositories it is installed on — so the member is told before connecting, not after a
// clone fails.
export function GithubCard({ st, reload, oauthAvailable, installURL }: CardProps & { installURL?: string }) {
  const tr = useT();
  const toast = useToast();
  const poll = usePolling();
  const [mode, setMode] = useState("idle"); // idle | oauth | token
  const [oauth, setOauth] = useState<{ user_code: string; verification_uri: string; status: string } | null>(null);
  const [token, setToken] = useState("");
  useReportDirty(mode === "token" && token !== "");
  // What the last OAuth grant reported. It outlives the toast because the card it concerns
  // switches to the connected view, which is where the member has to act on it.
  const [grant, setGrant] = useState<{ notInstalled?: boolean; installURL?: string; expires?: boolean } | null>(
    null,
  );

  const startOAuth = async () => {
    setGrant(null);
    const res = await startGithubOAuth();
    if (!isOk(res)) {
      const err = replyError(res);
      if (err?.code === "not_configured") toast(tr("git.github_oauth_unconfigured"), { kind: "warn" });
      else toast(tr("git.oauth_start_failed", { msg: err?.message || "" }));
      return;
    }
    setMode("oauth");
    setOauth({ user_code: res.user_code, verification_uri: res.verification_uri, status: tr("git.oauth_waiting") });
    let iv = (res.interval || 5) * 1000;
    poll({
      deadlineMs: (res.expires_in || 900) * 1000,
      firstDelayMs: iv,
      onExpire: () => setOauth((o) => (o ? { ...o, status: tr("git.oauth_expired") } : o)),
      step: async () => {
        let p: Awaited<ReturnType<typeof pollGithubOAuth>> | null;
        try {
          p = await pollGithubOAuth(res.flow_id);
        } catch {
          p = null;
        }
        if (isOk(p) && p.connected) {
          setMode("idle");
          reload();
          // The token is stored either way; these say what still stands between the member and
          // a working clone. The card keeps them, with the link, after the toasts are gone.
          setGrant({ notInstalled: !!p.not_installed, installURL: p.install_url, expires: !!p.token_expires });
          if (p.not_installed) toast(tr("git.github_app_not_installed"), { kind: "warn" });
          if (p.token_expires) toast(tr("git.github_token_expires"), { kind: "warn" });
          return { stop: true };
        }
        if (p && !isOk(p)) {
          setOauth((o) =>
            o ? { ...o, status: tr("git.oauth_failed", { msg: p.error.message || p.error.code || "" }) } : o,
          );
          return { stop: true };
        }
        if (isOk(p) && p.interval) iv = p.interval * 1000;
        return { stop: false, nextMs: iv };
      },
    });
  };

  const saveToken = async () => {
    if (!token.trim()) return;
    const res = await connectGithubToken(token.trim());
    if (res && !isOk(res)) {
      toast(tr("conn.connect_failed", { msg: String(res.error.message || res.error) }));
      return;
    }
    setToken("");
    setMode("idle");
    setGrant(null); // the last grant's findings were about a token that is gone now
    reload();
  };
  const disconnect = async () => {
    await disconnectGithub();
    setGrant(null);
    reload();
  };

  return (
    <>
      {st?.connected && (
        <ConnectBox>
          <div className="p-who">
            <span className="p-em" title={st.email || st.username || ""}>
              {st.username || tr("conn.connected")}
            </span>
            {st.email && <span className="p-pl">{st.email}</span>}
            <DisconnectButton onClick={disconnect} />
          </div>
          {st.reconnect_needed && <Hint>{tr("git.github_reconnect_needed")}</Hint>}
          {grant?.notInstalled && <Hint>{tr("git.github_app_not_installed")}</Hint>}
          {grant?.expires && <Hint>{tr("git.github_token_expires")}</Hint>}
          {/* A GitHub App reaches only where it is installed, and adding a repository later is
              done on GitHub — so the way there stays on the connected card too. */}
          {(grant?.installURL || installURL) && (
            <Hint>
              {tr("git.github_app_connected_hint")}{" "}
              <a href={grant?.installURL || installURL} target="_blank" rel="noopener noreferrer">
                {tr("git.github_app_install_link")}
              </a>
            </Hint>
          )}
        </ConnectBox>
      )}
      {(!st?.connected || st.reconnect_needed) && (
        <ConnectSection title="connpage.ways">
          <ConnectBox>
            {mode === "oauth" && oauth ? (
              <div className="p-body">
                <DeviceSteps code={oauth.user_code} url={oauth.verification_uri} status={oauth.status} />
              </div>
            ) : mode === "token" ? (
              <div className="p-body">
                <div className="flow">
                  <input {...NO_AUTOFILL}
                    className="cinput"
                    type="password"
                    placeholder={tr("git.github_token_ph")}
                    value={token}
                    onChange={(e) => setToken(e.target.value)}
                    autoFocus
                  />
                  <button onClick={saveToken}>{tr("conn.connect")}</button>
                  <button className="ghost" onClick={() => setMode("idle")}>
                    {tr("common.back")}
                  </button>
                </div>
                <IssueLink url="https://github.com/settings/tokens" />
                <Hint>
                  {tr("git.github_token_hint")} <code>repo</code>
                  {tr("git.github_token_hint_read")} <code>public_repo</code>
                  {tr("git.github_token_hint_pub")} <code>Contents: Read and write</code>
                  {tr("git.github_token_hint_fg")}
                </Hint>
              </div>
            ) : (
              <div className="p-body">
                <p className="muted conn-ways">{tr("git.github_desc")}</p>
                <div className="p-opts">
                  {oauthAvailable && (
                    <button type="button" className="p-opt" onClick={startOAuth}>
                      <span className="p-opt-t">
                        {tr("git.connect_oauth")} <span className="p-rec">{tr("git.recommended")}</span>
                      </span>
                      <span className="p-opt-s">{tr("git.github_oauth_sub")}</span>
                    </button>
                  )}
                  <button type="button" className="p-opt" onClick={() => setMode("token")}>
                    <span className="p-opt-t">{tr("git.connect_token")}</span>
                    <span className="p-opt-s">{tr("git.github_token_sub")}</span>
                  </button>
                </div>
                {!oauthAvailable && <Hint>{tr("git.oauth_unregistered")}</Hint>}
                {oauthAvailable && installURL !== undefined && (
                  <Hint>
                    {tr("git.github_app_install_hint")}{" "}
                    {installURL && (
                      <a href={installURL} target="_blank" rel="noopener noreferrer">
                        {tr("git.github_app_install_link")}
                      </a>
                    )}
                  </Hint>
                )}
              </div>
            )}
          </ConnectBox>
        </ConnectSection>
      )}
      {st?.connected && (
        <ConnectSection title="connpage.settings">
          <ConnectBox>
            <IdentityFields host="github.com" name0={st.commitName} email0={st.commitEmail} />
          </ConnectBox>
        </ConnectSection>
      )}
    </>
  );
}

export function BitbucketCard({ st, reload, onSignIn, oauthAvailable }: CardProps & { onSignIn: () => void }) {
  const tr = useT();
  const toast = useToast();
  const poll = usePolling();
  const [mode, setMode] = useState("idle"); // idle | oauth | token
  const [status, setStatus] = useState("");
  const [username, setUsername] = useState("");
  const [token, setToken] = useState("");
  useReportDirty(mode === "token" && (username !== "" || token !== ""));

  const startOAuth = async () => {
    const res = await startBitbucketOAuth();
    if (!isOk(res) || !res.authorize_url) {
      const err = replyError(res);
      if (err?.code === "not_configured") toast(tr("git.bitbucket_oauth_unconfigured"), { kind: "warn" });
      else toast(tr("git.oauth_start_failed", { msg: err?.message || "" }));
      return;
    }
    window.open(res.authorize_url, "_blank", "noopener");
    onSignIn();
    setMode("oauth");
    setStatus(tr("git.bb_waiting"));
    poll({
      deadlineMs: 5 * 60 * 1000,
      firstDelayMs: 2500,
      onExpire: () => setStatus(tr("git.bb_timeout")),
      step: async () => {
        let d: Awaited<ReturnType<typeof getConnections>> | null;
        try {
          d = await getConnections();
        } catch {
          d = null;
        }
        if (isOk(d) && d.bitbucket?.connected) {
          setMode("idle");
          reload();
          return { stop: true };
        }
        return { stop: false, nextMs: 2000 };
      },
    });
  };

  const saveToken = async () => {
    if (!token.trim()) return;
    const res = await connectBitbucketToken(username.trim(), token.trim());
    if (res && !isOk(res)) {
      // Connect-time scope check (backend): map the actionable codes to guidance,
      // fall back to the raw message for anything else.
      const code = res.error.code;
      const msg =
        code === "bb_scopeless"
          ? tr("git.bb_err_scopeless")
          : code === "bb_no_repo_read"
            ? tr("git.bb_err_no_repo_read")
            : tr("conn.connect_failed", { msg: String(res.error.message || res.error) });
      toast(msg, { kind: "warn" });
      return;
    }
    // Connected, but the token can't push (no write scope) — surface it, don't block.
    if (res?.warn === "no_write") toast(tr("git.bb_warn_no_write"), { kind: "warn" });
    setToken("");
    setUsername("");
    setMode("idle");
    reload();
  };
  const disconnect = async () => {
    await disconnectBitbucket();
    reload();
  };

  return (
    <>
      {st?.connected && (
        <ConnectBox>
          <div className="p-who">
            <span className="p-em" title={st.email || st.username || ""}>
              {st.username || tr("conn.connected")}
            </span>
            {st.email && <span className="p-pl">{st.email}</span>}
            <DisconnectButton onClick={disconnect} />
          </div>
        </ConnectBox>
      )}
      {!st?.connected && (
        <ConnectSection title="connpage.ways">
          <ConnectBox>
            {mode === "oauth" ? (
              <div className="p-body">
                <span className="p-waiting">
                  <Icon name="loading" spin /> {status}
                </span>
              </div>
            ) : mode === "token" ? (
              <div className="p-body">
                <div className="flow">
                  <input autoComplete="email"
                    className="cinput"
                    placeholder={tr("git.bb_email_ph")}
                    value={username}
                    onChange={(e) => setUsername(e.target.value)}
                  />
                  <input {...NO_AUTOFILL}
                    className="cinput"
                    type="password"
                    placeholder={tr("git.bb_token_ph")}
                    value={token}
                    onChange={(e) => setToken(e.target.value)}
                  />
                  <button onClick={saveToken}>{tr("conn.connect")}</button>
                  <button className="ghost" onClick={() => setMode("idle")}>
                    {tr("common.back")}
                  </button>
                </div>
                <IssueLink url="https://id.atlassian.com/manage-profile/security/api-tokens" />
                <Hint>
                  {tr("git.bb_token_hint")}
                  <br />
                  <code>read:account</code> <code>read:workspace:bitbucket</code> <code>read:repository:bitbucket</code>
                  {tr("git.bb_token_hint_read")} <code>write:repository:bitbucket</code>
                  {tr("git.bb_token_hint_write")}
                  {/* Not added to the required set: the PR and pipeline scopes serve bkt and the
                      work-item rail, so calling a clone-only user's connection "incomplete" would be a
                      lie (docs/log/80 §80.19.3). */}
                  <br />
                  <code>read:pullrequest:bitbucket</code> <code>write:pullrequest:bitbucket</code>{" "}
                  <code>read:pipeline:bitbucket</code>
                  {tr("git.bb_token_hint_pr")}
                  <code>write:pipeline:bitbucket</code>
                  {tr("git.bb_token_hint_pr_end")}
                  <br />
                  <code>read:webhook:bitbucket</code> <code>write:webhook:bitbucket</code> <code>delete:webhook:bitbucket</code>
                  {tr("git.bb_token_hint_webhook")}
                </Hint>
              </div>
            ) : (
              <div className="p-body">
                <p className="muted conn-ways">{tr("git.bitbucket_desc")}</p>
                <div className="p-opts">
                  {oauthAvailable && (
                    <button type="button" className="p-opt" onClick={startOAuth}>
                      <span className="p-opt-t">
                        {tr("git.connect_oauth")} <span className="p-rec">{tr("git.recommended")}</span>
                      </span>
                      <span className="p-opt-s">{tr("git.bb_oauth_sub")}</span>
                    </button>
                  )}
                  <button type="button" className="p-opt" onClick={() => setMode("token")}>
                    <span className="p-opt-t">{tr("git.connect_apptoken")}</span>
                    <span className="p-opt-s">{tr("git.bb_token_sub")}</span>
                  </button>
                </div>
                {!oauthAvailable && <Hint>{tr("git.oauth_unregistered")}</Hint>}
              </div>
            )}
          </ConnectBox>
        </ConnectSection>
      )}
      {st?.connected && (
        <ConnectSection title="connpage.settings">
          <ConnectBox>
            <IdentityFields host="bitbucket.org" name0={st.commitName} email0={st.commitEmail} />
          </ConnectBox>
        </ConnectSection>
      )}
    </>
  );
}
