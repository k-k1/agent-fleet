import { NO_AUTOFILL } from "../../../ui/noAutofill.ts";
import { useEffect, useState } from "react";
import { usePolling } from "../parts/usePolling.ts";
import { useWorkspaceStore, wsStartBusy } from "../../../core/store/workspace.ts";
import { Icon } from "../../../ui/Icon.tsx";
import { useToast } from "../../../ui/ToastProvider.tsx";
import { EmptyState } from "../../../ui/EmptyState.tsx";
import { Button } from "../../../ui/Button.tsx";
import { useConnections } from "../parts/useConnections.ts";
import { ProviderCard, StatusPill, DeviceSteps, DisconnectButton, IssueLink, Hint } from "../parts/providerCard.tsx";
import { useT } from "../../../lib/i18n/index.ts";
import { isOk } from "../api.ts";
import {
  connectBitbucketToken,
  connectGithubToken,
  deleteSvnServer,
  disconnectBitbucket,
  disconnectGithub,
  getConnections,
  getGitOAuthAvailability,
  getGlobalGitIdentity,
  pollGithubOAuth,
  putGitProviderIdentity,
  putGlobalGitIdentity,
  putSvnServer,
  replyError,
  startBitbucketOAuth,
  startGithubOAuth,
  type GitHostConn,
  type GitOAuthAvailability,
  type SvnServer,
} from "./connectApi.ts";

interface RowProps {
  st: GitHostConn | undefined;
  reload: () => void;
  /** Whether the tenant has registered an OAuth app for this provider (docs/log/71). */
  oauthAvailable: boolean;
}

// useGitOAuthAvailability — whether "connect with OAuth" may be offered.
//
// Never let the button be pressed only to return not_configured: the setting belongs to the
// tenant administrator and the person pressing it cannot fix it, so unless the screen can say
// "ask your tenant administrator to register the app" beforehand, they are stuck
// (docs/log/71 §71.4).
//
// Reads /api/git-oauth on the CP directly, not /api/connections (proxied to the Agent): the
// answer lives in the CP's DB, and this surface is opened while the workspace is stopped.
function useGitOAuthAvailability() {
  const [avail, setAvail] = useState<Record<string, GitOAuthAvailability> | null>(null);
  useEffect(() => {
    getGitOAuthAvailability()
      .then((d) => {
        if (isOk(d)) setAvail(d);
      })
      .catch(() => {});
  }, []);
  return avail;
}

// GitTab: git-hosting CONNECTIONS (GitHub / Bitbucket) used for clone / fetch / push,
// plus the commit identity. Lives in the connections group next to the other external-account
// connections. Auth is agent-proxied (proxyAgentREST → 502 while stopped), so the tab
// needs a running workspace — same as the agents tab. Self-hosted internal repos
// (CP-native, no Agent) moved to their own workspace › internal repositories tab
// (InternalReposTab), since they're workspace infra, not an external connection.
//
// TODO(gitconfig): per-provider commit identity (user.name / user.email) is planned
// here — each provider card will gain a settings group like the agent cards. It needs
// a new Agent endpoint (workspace/agent git identity), so it lands once that exists.
export function GitTab() {
  const tr = useT();
  const wsState = useWorkspaceStore((s) => s.state);
  const startWs = useWorkspaceStore((s) => s.start);
  const running = wsState === "running";
  const { conns, reload } = useConnections();
  const oauth = useGitOAuthAvailability();
  useEffect(() => {
    if (running) reload();
  }, [running, reload]);

  return (
    <div className="conns">
      {!running ? (
        <EmptyState
          icon="debug-disconnect"
          title={tr("git.ws_required_title")}
          hint={tr("git.ws_required_hint")}
        >
          <Button icon="play" disabled={wsStartBusy(wsState)} onClick={() => void startWs()}>
            {wsStartBusy(wsState) ? tr("common.starting") : tr("ops.start_ws")}
          </Button>
        </EmptyState>
      ) : !conns ? (
        <p className="muted pad">{tr("common.loading")}</p>
      ) : (
        <>
          <div className="ds-title">{tr("git.cat_hosting")}</div>
          {/* While the availability is still unknown (null), fall on the side of showing it.
              Hiding the control merely because the fetch failed produces an unfixable screen:
              the app is registered, yet there is no button. */}
          <GithubRow
            st={conns.github}
            reload={reload}
            oauthAvailable={oauth?.github?.configured !== false}
            installURL={oauth?.github?.app_type === "github_app" ? oauth.github.install_url || "" : undefined}
          />
          <BitbucketRow st={conns.bitbucket} reload={reload} oauthAvailable={oauth?.bitbucket?.configured !== false} />
          <div className="ds-title">{tr("git.cat_svn")}</div>
          <SvnCard servers={svnServers(conns)} reload={reload} />
          <GlobalIdentity />
        </>
      )}
    </div>
  );
}

/** SVN rides along on GET /connections as a LIST, which ConnectionsStatus's index
 *  signature (one ProviderConn per key) cannot express. Read through a cast here rather
 *  than widening that type for every other card. */
function svnServers(c: unknown): SvnServer[] {
  const list = (c as { svn?: SvnServer[] } | null)?.svn;
  return Array.isArray(list) ? list : [];
}

// SvnCard — saved Subversion credentials (docs/log/41 amendment).
//
// SVN has no OAuth and no device flow: a server is a URL and a password, so this card is
// a small table rather than a connect button. It exists because until now the ONLY place a
// credential could be entered was the checkout dialog, and declining its "save" opt-in
// left no way back — the per-working-copy "re-authenticate" action covers a copy that
// exists, and this covers the rest (adding one before the checkout, or fixing a password
// that was rotated on the server).
function SvnCard({ servers, reload }: { servers: SvnServer[]; reload: () => void }) {
  const tr = useT();
  const toast = useToast();
  const [prefix, setPrefix] = useState("");
  const [user, setUser] = useState("");
  const [pass, setPass] = useState("");
  const [trust, setTrust] = useState(false);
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
    <ProviderCard
      id="svn"
      name="Subversion"
      status={
        <StatusPill on={servers.length > 0}>
          {servers.length ? tr("git.svn_saved_n", { n: String(servers.length) }) : tr("conn.disconnected")}
        </StatusPill>
      }
    >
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
        <Hint>{tr("git.svn_hint")}</Hint>
      </div>
    </ProviderCard>
  );
}

// IdentityFields edits the commit user.name / user.email a provider uses. The Agent
// bakes it into each of that host's repo's local .git/config, so it applies to EVERY
// commit path (terminal / claude / Console), and each repo can still override it.
// Empty = use the connected account (auto-seeded).
function IdentityFields({ host, name0, email0 }: { host: string; name0?: string; email0?: string }) {
  const tr = useT();
  const toast = useToast();
  const [name, setName] = useState(name0 || "");
  const [email, setEmail] = useState(email0 || "");
  const [busy, setBusy] = useState(false);
  useEffect(() => {
    setName(name0 || "");
    setEmail(email0 || "");
  }, [name0, email0]);
  const save = async () => {
    setBusy(true);
    try {
      const res = await putGitProviderIdentity(host, {
        name: name.trim(),
        email: email.trim(),
      });
      if (res && !isOk(res)) {
        toast(tr("common.save_failed_msg", { msg: String(res.error.message || res.error) }));
        return;
      }
      toast(tr("git.identity_saved"));
    } finally {
      setBusy(false);
    }
  };
  return (
    <div className="git-identity">
      <div className="gi-title">{tr("git.identity_title")}</div>
      <div className="gi-row">
        <input autoComplete="name" className="cinput" placeholder={tr("git.name_placeholder_ex")} value={name} onChange={(e) => setName(e.target.value)} />
        <input autoComplete="email" className="cinput" placeholder="email" value={email} onChange={(e) => setEmail(e.target.value)} />
        <button disabled={busy} onClick={save}>
          {tr("common.save")}
        </button>
      </div>
      <div className="field-help">{tr("git.identity_help")}</div>
    </div>
  );
}

// GlobalIdentity edits the ~/.gitconfig default identity — used for repos that match no
// connected provider (no remote / direct-dir sessions).
function GlobalIdentity() {
  const tr = useT();
  const toast = useToast();
  const [name, setName] = useState("");
  const [email, setEmail] = useState("");
  const [busy, setBusy] = useState(false);
  useEffect(() => {
    getGlobalGitIdentity()
      .then((d) => {
        if (isOk(d)) {
          setName(d.name || "");
          setEmail(d.email || "");
        }
      })
      .catch(() => {});
  }, []);
  const save = async () => {
    setBusy(true);
    try {
      const res = await putGlobalGitIdentity({ name: name.trim(), email: email.trim() });
      if (res && !isOk(res)) {
        toast(tr("common.save_failed_msg", { msg: String(res.error.message || res.error) }));
        return;
      }
      toast(tr("git.global_identity_saved"));
    } finally {
      setBusy(false);
    }
  };
  return (
    <>
      <div className="ds-title">{tr("git.global_identity_cat")}</div>
      <div className="git-identity git-identity-solo">
        <div className="gi-row">
          <input autoComplete="name" className="cinput" placeholder="name" value={name} onChange={(e) => setName(e.target.value)} />
          <input autoComplete="email" className="cinput" placeholder="email" value={email} onChange={(e) => setEmail(e.target.value)} />
          <button disabled={busy} onClick={save}>
            {tr("common.save")}
          </button>
        </div>
        <div className="field-help">{tr("git.global_identity_help")}</div>
      </div>
    </>
  );
}

// installURL is set (possibly "") when the tenant's app is a GitHub App, which reaches only
// the repositories it is installed on — so the member is told before connecting, not after a
// clone fails.
function GithubRow({ st, reload, oauthAvailable, installURL }: RowProps & { installURL?: string }) {
  const tr = useT();
  const toast = useToast();
  const poll = usePolling();
  const [mode, setMode] = useState("idle"); // idle | oauth | token
  const [oauth, setOauth] = useState<{ user_code: string; verification_uri: string; status: string } | null>(null);
  const [token, setToken] = useState("");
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
    <ProviderCard
      id="github"
      name="GitHub"
      status={<StatusPill on={st?.connected}>{st?.connected ? tr("conn.connected") : tr("conn.disconnected")}</StatusPill>}
    >
      {st?.connected ? (
        <>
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
          <IdentityFields host="github.com" name0={st.commitName} email0={st.commitEmail} />
        </>
      ) : mode === "oauth" && oauth ? (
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
        <>
          <div className="p-desc">{tr("git.github_desc")}</div>
          <div className="p-body">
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
        </>
      )}
    </ProviderCard>
  );
}

function BitbucketRow({ st, reload, oauthAvailable }: RowProps) {
  const tr = useT();
  const toast = useToast();
  const poll = usePolling();
  const [mode, setMode] = useState("idle"); // idle | oauth | token
  const [status, setStatus] = useState("");
  const [username, setUsername] = useState("");
  const [token, setToken] = useState("");

  const startOAuth = async () => {
    const res = await startBitbucketOAuth();
    if (!isOk(res) || !res.authorize_url) {
      const err = replyError(res);
      if (err?.code === "not_configured") toast(tr("git.bitbucket_oauth_unconfigured"), { kind: "warn" });
      else toast(tr("git.oauth_start_failed", { msg: err?.message || "" }));
      return;
    }
    window.open(res.authorize_url, "_blank", "noopener");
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
    <ProviderCard
      id="bitbucket"
      name="Bitbucket"
      status={<StatusPill on={st?.connected}>{st?.connected ? tr("conn.connected") : tr("conn.disconnected")}</StatusPill>}
    >
      {st?.connected ? (
        <>
          <div className="p-who">
            <span className="p-em" title={st.email || st.username || ""}>
              {st.username || tr("conn.connected")}
            </span>
            {st.email && <span className="p-pl">{st.email}</span>}
            <DisconnectButton onClick={disconnect} />
          </div>
          <IdentityFields host="bitbucket.org" name0={st.commitName} email0={st.commitEmail} />
        </>
      ) : mode === "oauth" ? (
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
        <>
          <div className="p-desc">{tr("git.bitbucket_desc")}</div>
          <div className="p-body">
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
        </>
      )}
    </ProviderCard>
  );
}
