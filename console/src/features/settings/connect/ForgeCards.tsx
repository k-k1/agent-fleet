import { NO_AUTOFILL } from "../../../ui/noAutofill.ts";
import { useState } from "react";
import { Icon } from "../../../ui/Icon.tsx";
import { useToast } from "../../../ui/ToastProvider.tsx";
import { ProviderCard, StatusPill, DisconnectButton, IssueLink, Hint } from "../parts/providerCard.tsx";
import { useT } from "../../../lib/i18n/index.ts";
import { isOk } from "../api.ts";
import { IdentityFields } from "./IdentityFields.tsx";
import { connectionsProgress, connectionsResetSeq, useConnections } from "../parts/useConnections.ts";
import type { ProviderConn } from "../../../types/session.ts";
import {
  connectForge,
  disconnectForge,
  probeForge,
  type ForgeCertProbe,
  type ForgeConn,
  type ForgeKind,
} from "./connectApi.ts";
import { useReportDirty } from "../parts/dirtyScope.tsx";

// GitLab and Gitea / Forgejo connections (#5793). Unlike GitHub and Bitbucket these are
// identified by a base URL the member types, so there is one card per connected server and
// one card to add another. A server whose certificate the system does not trust is connected
// trust-on-first-use: the Agent reports the chain, the member compares the fingerprint with
// the one their server's administrator gives them, and the certificate is pinned for that
// server alone. Verification itself is never turned off, so an expired certificate or a name
// mismatch is refused even then.

export const GITLAB_COM = "https://gitlab.com";

export const forgeKindLabel = (k: string): string => (k === "gitlab" ? "GitLab" : "Gitea / Forgejo");

/** The card title: "GitLab" for gitlab.com, otherwise the kind and the server it names. */
export const forgeName = (f: Pick<ForgeConn, "kind" | "host">): string =>
  f.kind === "gitlab" && f.host === "gitlab.com" ? "GitLab" : `${forgeKindLabel(f.kind)} (${f.host})`;

/** `forges` rides on GET /connections as a LIST, which ConnectionsStatus's index signature (one
 *  ProviderConn per key) cannot express; an Agent from before #5793 sends none. */
export function forgeConns(c: unknown): ForgeConn[] {
  const list = (c as { forges?: ForgeConn[] } | null)?.forges;
  return Array.isArray(list) ? list : [];
}

// Forge writes out now, and all started so far, across every card.
let writesOut = 0;
let writesStarted = 0;

// A write answers with the list of forges as it left them. Shown at once: the reload that follows
// asks for every provider's status and may fail without a word, and until it answered the page
// would show the list from before the write under a toast that says "connected". The entry is never
// built here, because its commit identity, certificate and host spelling are the Agent's to say.
// The answer is used only when nothing newer can exist: no other write overlapped this one (the
// order they were stored in is not the order they started or answered in) and no GET was published
// meanwhile. Otherwise, and with an older Agent that sends no list, the caller's reload is the
// only update.
function useForgeWrite() {
  const { patch } = useConnections();
  return async <T,>(write: () => Promise<T>): Promise<T> => {
    const since = connectionsResetSeq();
    const { answered } = connectionsProgress();
    const alone = writesOut === 0;
    const mine = ++writesStarted;
    writesOut++;
    let res: T;
    try {
      res = await write();
    } finally {
      writesOut--;
    }
    const list = (res as { forges?: unknown } | null)?.forges;
    if (Array.isArray(list) && alone && mine === writesStarted && answered === connectionsProgress().answered) {
      // ConnectionsStatus's index signature cannot express a list, hence the cast (see forgeConns).
      patch("forges", list as unknown as ProviderConn, since);
    }
    return res;
  };
}

// The token page of the server the member typed, with GitLab's form prefilled. Only for an
// https URL that parses: a half-typed one would link somewhere meaningless.
//
// GitLab gets two links because a prefilled form reads as "everything the connection needs", and
// a token without `api` connects without a warning and then cannot comment or merge. `api` alone
// also covers git over HTTPS, so the first link needs no other scope; `narrow` is the choice to
// do without comment and merge. Gitea / Forgejo cannot prefill.
function tokenPage(kind: ForgeKind, base: string): { url: string; narrow?: string } | null {
  let u: URL;
  try {
    u = new URL(base.trim());
  } catch {
    return null;
  }
  if (u.protocol !== "https:" || !u.hostname.includes(".")) return null;
  const root = u.origin + u.pathname.replace(/\/+$/, "");
  if (kind !== "gitlab") return { url: `${root}/user/settings/applications` };
  const page = `${root}/-/user_settings/personal_access_tokens?name=Agent+Fleet&scopes=`;
  return { url: `${page}api`, narrow: `${page}read_api,read_repository,write_repository` };
}

export function ForgeSection({ conns, reload }: { conns: unknown; reload: () => void }) {
  const forges = forgeConns(conns);
  return (
    <>
      {forges.map((f) => (
        <ForgeCard key={f.host} f={f} reload={reload} />
      ))}
      <ForgeAddCard reload={reload} />
    </>
  );
}

function ForgeCard({ f, reload }: { f: ForgeConn; reload: () => void }) {
  const tr = useT();
  const forgeWrite = useForgeWrite();
  const disconnect = async () => {
    // An error body carries no list, so a failed disconnect leaves the card.
    await forgeWrite(async () => (await disconnectForge(f.host)).json().catch(() => null));
    reload();
  };
  return (
    <ProviderCard data-settings-item="git.forge" id={f.kind} name={forgeName(f)} status={<StatusPill on>{tr("conn.connected")}</StatusPill>}>
      <div className="p-who">
        <span className="p-em" title={f.email || f.username || ""}>
          {f.username || tr("conn.connected")}
        </span>
        <span className="p-pl">{f.base_url}</span>
        <DisconnectButton onClick={() => void disconnect()} />
      </div>
      {f.ca_sha256 && (
        <Hint>
          {tr("git.forge_pinned")} <code className="forge-fp">{f.ca_sha256}</code>
        </Hint>
      )}
      <IdentityFields host={f.host} name0={f.commitName} email0={f.commitEmail} />
    </ProviderCard>
  );
}

type Stage = { at: "idle" } | { at: "form" } | { at: "trust"; probe: ForgeCertProbe } | { at: "refused"; probe: ForgeCertProbe; msg: string };

/** The URL the form opens with. */
const blankBase = (kind: ForgeKind): string => (kind === "gitlab" ? GITLAB_COM : "");

function ForgeAddCard({ reload }: { reload: () => void }) {
  const tr = useT();
  const toast = useToast();
  const forgeWrite = useForgeWrite();
  const [stage, setStage] = useState<Stage>({ at: "idle" });
  const [kind, setKind] = useState<ForgeKind>("gitlab");
  const [base, setBase] = useState(GITLAB_COM);
  const [token, setToken] = useState("");
  useReportDirty(stage.at !== "idle" && (token !== "" || base !== blankBase(kind)));
  const [busy, setBusy] = useState(false);

  const open = (k: ForgeKind) => {
    setKind(k);
    setBase(blankBase(k));
    setToken("");
    setStage({ at: "form" });
  };
  const reset = () => {
    setToken("");
    setStage({ at: "idle" });
  };

  const save = async (host: string, caPEM?: string) => {
    const res = await forgeWrite(() =>
      connectForge(host, { kind, base_url: base.trim(), token: token.trim(), ...(caPEM ? { ca_pem: caPEM } : {}) }),
    );
    if (!isOk(res)) {
      const code = res.error.code;
      const msg =
        code === "forge_unauthorized"
          ? tr("git.forge_err_unauthorized")
          : code === "forge_cert_untrusted"
            ? tr("git.forge_err_untrusted")
            : tr("conn.connect_failed", { msg: String(res.error.message || code) });
      toast(msg, { kind: "warn" });
      return;
    }
    toast(tr("git.forge_connected", { name: forgeName(res), user: res.username }), { kind: "success" });
    reset();
    reload();
  };

  // The probe runs first on every connect: it is what tells a server the system trusts from one
  // whose certificate the member has to look at, and it costs nothing secret.
  const submit = async () => {
    if (busy || !base.trim() || !token.trim()) return;
    setBusy(true);
    try {
      const p = await probeForge(kind, base.trim());
      if ("error" in p) {
        if (p.error.code === "cert_unpinnable" && p.probe) {
          setStage({ at: "refused", probe: p.probe, msg: String(p.error.message || "") });
        } else {
          toast(tr("git.forge_probe_failed", { msg: String(p.error.message || p.error.code) }), { kind: "warn" });
        }
        return;
      }
      if (p.trusted) await save(p.host);
      else if (p.anchor_pem) setStage({ at: "trust", probe: p });
      else toast(tr("git.forge_probe_failed", { msg: "" }), { kind: "warn" });
    } finally {
      setBusy(false);
    }
  };

  const trust = async (p: ForgeCertProbe) => {
    if (busy) return;
    setBusy(true);
    try {
      await save(p.host, p.anchor_pem);
    } finally {
      setBusy(false);
    }
  };

  const link = tokenPage(kind, base);
  return (
    <ProviderCard data-settings-item="git.forge" id={stage.at === "idle" ? "forge" : kind} name={tr("git.forge_add_title")} status={<StatusPill>{tr("git.forge_add_status")}</StatusPill>}>
      {stage.at === "idle" ? (
        <>
          <div className="p-desc">{tr("git.forge_desc")}</div>
          <div className="p-body">
            <div className="p-opts">
              <button type="button" className="p-opt" onClick={() => open("gitlab")}>
                <span className="p-opt-t">
                  <Icon name="brand:gitlab" />
                  GitLab
                </span>
                <span className="p-opt-s">{tr("git.forge_gitlab_sub")}</span>
              </button>
              <button type="button" className="p-opt" onClick={() => open("gitea")}>
                <span className="p-opt-t">
                  <Icon name="brand:gitea" />
                  Gitea / Forgejo
                </span>
                <span className="p-opt-s">{tr("git.forge_gitea_sub")}</span>
              </button>
            </div>
          </div>
        </>
      ) : stage.at === "form" ? (
        <div className="p-body">
          <div className="flow">
            <input
              {...NO_AUTOFILL}
              className="cinput"
              aria-label={tr("git.forge_url_ph")}
              placeholder={kind === "gitlab" ? GITLAB_COM : "https://git.example.com"}
              value={base}
              onChange={(e) => setBase(e.target.value)}
            />
            <input
              {...NO_AUTOFILL}
              className="cinput"
              type="password"
              aria-label={tr("git.forge_token_ph")}
              placeholder={tr("git.forge_token_ph")}
              value={token}
              onChange={(e) => setToken(e.target.value)}
            />
            <button disabled={busy || !base.trim() || !token.trim()} onClick={() => void submit()}>
              {busy ? tr("git.forge_checking") : tr("conn.connect")}
            </button>
            <button className="ghost" onClick={reset}>
              {tr("common.back")}
            </button>
          </div>
          {link &&
            (link.narrow ? (
              <div className="forge-token-links">
                <IssueLink url={link.url} label={tr("git.forge_gitlab_link_api")} />
                <IssueLink url={link.narrow} label={tr("git.forge_gitlab_link_narrow")} />
              </div>
            ) : (
              <IssueLink url={link.url} />
            ))}
          <Hint>
            {kind === "gitlab" ? (
              <>
                {tr("git.forge_gitlab_scopes_note")}
                <br />
                {tr("git.forge_gitlab_scopes_api")} <code>api</code>
                <br />
                {tr("git.forge_gitlab_scopes_narrow")} <code>read_api</code> <code>read_repository</code>{" "}
                <code>write_repository</code>
              </>
            ) : (
              <>
                {tr("git.forge_gitea_scopes")} <code>read:user</code> <code>write:repository</code>
                <br />
                {tr("git.forge_gitea_comment_scope")} <code>write:issue</code>
                <br />
                {tr("git.forge_gitea_issue_scope")} <code>read:issue</code>
              </>
            )}
          </Hint>
          <Hint>{tr("git.forge_selfhosted_hint")}</Hint>
        </div>
      ) : (
        <div className="p-body">
          {stage.at === "trust" ? (
            <Hint>{tr("git.forge_trust_intro", { host: stage.probe.host })}</Hint>
          ) : (
            <Hint>{tr("git.forge_cert_refused", { host: stage.probe.host, msg: stage.msg })}</Hint>
          )}
          <ol className="forge-chain">
            {stage.probe.chain.map((c) => (
              <li key={c.sha256} className={c.sha256 === stage.probe.anchor_sha256 ? "forge-anchor" : ""}>
                <div>{c.subject || "—"}</div>
                <div className="muted">
                  {tr("git.forge_cert_issuer", { issuer: c.issuer || "—" })} · {tr("git.forge_cert_until", { at: c.not_after })}
                  {c.self_signed ? " · " + tr("git.forge_cert_self_signed") : ""}
                </div>
                <code className="forge-fp">SHA-256 {c.sha256}</code>
              </li>
            ))}
          </ol>
          <div className="flow">
            {stage.at === "trust" && (
              <button disabled={busy} onClick={() => void trust(stage.probe)}>
                {tr("git.forge_trust_connect")}
              </button>
            )}
            <button className="ghost" onClick={() => setStage({ at: "form" })}>
              {tr("common.back")}
            </button>
          </div>
        </div>
      )}
    </ProviderCard>
  );
}
