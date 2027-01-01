import { Icon } from "../../../ui/Icon.tsx";
import { useConfirm } from "../../../ui/ConfirmProvider.tsx";
import { agentOf } from "../../../agents/registry.ts";
import { tMaybe, useT } from "../../../lib/i18n/index.ts";
import { isOAuthRequired, needsMemberSecrets, probeErrText } from "./mcpWire.ts";
import type { McpServer, OAuthReport, ProbeResult } from "./mcpWire.ts";
import { Meta } from "../parts/mcpForm.tsx";
import { EgressNote } from "./EgressNote.tsx";
import { ScopeList } from "./mcpScopeList.tsx";
import { OAuthPanel, OAuthRowDiff, RefusalNote, refusalText, useOAuthFlow } from "./mcpOAuthPanel.tsx";
import { stepUpHidden } from "./mcpOAuth.ts";
import type { OAuthReturn, Refusal } from "./mcpOAuth.ts";
import type { EgressCheck } from "./egressCheck.ts";
import { CatalogRowNotes } from "./mcpCatalogRow.tsx";
import type { CatalogRefStatus } from "./mcpCatalogWire.ts";

export function OriginBadge({ origin }: { origin: string }) {
  const tr = useT();
  const label =
    origin === "tenant" ? tr("mcp.origin_tenant") : origin === "builtin" ? tr("mcp.origin_builtin") : tr("mcp.origin_user");
  return <span className={"mcp-origin mcp-origin-" + origin}>{label}</span>;
}

// builtinNote names the place where a built-in server is set up. "af" needs no setup, and Teams is
// connected on the chat tab: the general note would send the member to a tab without its card.
const builtinNote = (id: string) =>
  id === "af" ? "mcp.builtin_af_note" : id === "teams" ? "mcp.builtin_teams_note" : "mcp.builtin_note";

export function ServerRow({
  s,
  probe,
  egress,
  onProposed,
  onEdit,
  onTest,
  onToggle,
  onDelete,
  onEnterSecrets,
  failedReturn,
  grouped,
  catalog,
  onChanged,
}: {
  s: McpServer;
  probe?: ProbeResult;
  egress: EgressCheck | null;
  onProposed: () => void;
  onEdit: () => void;
  onTest: () => void;
  onToggle: (on: boolean) => void;
  onDelete: () => void;
  onEnterSecrets: () => void;
  // The failed sign-in the browser just came back from, for the DCR retry offer.
  failedReturn?: OAuthReturn | null;
  // The server's sign-in is one shared with other rows and shown once, in the group panel above
  // them: the row keeps only how it differs.
  grouped?: boolean;
  // The catalog's daily check of this definition, when it was added from the catalog.
  catalog?: CatalogRefStatus;
  // The definition changed from this row (a confirmed catalog issuer): the list is read again.
  onChanged?: () => void;
}) {
  const tr = useT();
  const askConfirm = useConfirm();
  const oauth = useOAuthFlow(s, failedReturn, !!grouped, onChanged);
  // Added from the catalog without OAuth: a test that now finds OAuth starts a sign-in, which the
  // Agent stops with catalog_issuer_changed so the member confirms the new issuer first.
  const catalogNoOAuth = s.transport === "http" && s.auth !== "oauth" && !!s.catalogRef?.noOAuth && !grouped;
  const del = async () => {
    const ok = await askConfirm({
      title: tr("mcp.del_title"),
      body: tr("mcp.del_body", { name: s.name }),
      confirmLabel: tr("common.delete_confirm"),
      danger: true,
    });
    if (ok) onDelete();
  };
  const kinds = s.kinds && s.kinds.length > 0 ? s.kinds.map((k) => agentOf(k).label).join(" / ") : tr("mcp.kinds_all");

  return (
    <li data-settings-target={"mcp:" + s.id} className={"ssm-item mcp-item" + (s.enabled ? "" : " mcp-item--off") + (grouped ? " mcp-item--grouped" : "")}>
      <div className="ssm-item-head">
        <span className={"ssm-alias mcp-title" + (s.label ? "" : " mcp-name")} title={s.label ? s.name : undefined}>
          {s.label || s.name}
        </span>
        {s.label && <span className="mcp-id">{s.name}</span>}
        <OriginBadge origin={s.origin} />
        <span className="mcp-transport">{s.transport === "stdio" ? tr("mcp.tp_stdio") : tr("mcp.tp_http")}</span>
        <span className="mcp-actions">
          <button className="ghost mcp-btn" onClick={onTest}>
            {tr("mcp.test")}
          </button>
          {s.editable && (
            <button className="ghost mcp-btn" onClick={onEdit}>
              {tr("mcp.edit")}
            </button>
          )}
          {/* A tenant user_secret row is not editable, but its VALUES are the member's
              to supply — the one write a member has into a distributed definition. */}
          {s.origin === "tenant" && s.userSecret && (
            <button className="ghost mcp-btn" onClick={onEnterSecrets}>
              {tr("mcp.enter_secrets")}
            </button>
          )}
          {/* The Agent refuses a toggle on a built-in row (mcpreg.SetEnabled); only user and
              tenant rows have a local on/off. */}
          {s.origin !== "builtin" && (
            <button
              className={"ghost mcp-btn" + (s.enabled ? "" : " on")}
              onClick={() => onToggle(!s.enabled)}
              title={s.enabled ? tr("mcp.disable") : tr("mcp.enable")}
            >
              {s.enabled ? tr("mcp.disable") : tr("mcp.enable")}
            </button>
          )}
          {s.editable && (
            <button className="ghost danger ssm-del" onClick={del}>
              {tr("common.delete")}
            </button>
          )}
        </span>
      </div>
      <div className="ssm-meta">
        {s.transport === "stdio" ? (
          <Meta k={tr("mcp.f_command")} v={[s.command, ...(s.args || [])].filter(Boolean).join(" ")} wide />
        ) : (
          <Meta k="URL" v={s.url} wide />
        )}
        <Meta k={tr("mcp.f_targets")} v={targetsText(s.targets, tr)} mono={false} />
        <Meta k={tr("mcp.f_kinds")} v={kinds} mono={false} />
        {s.transport === "stdio" && Object.keys(s.env || {}).length > 0 && (
          <Meta k={tr("mcp.f_env")} v={Object.keys(s.env || {}).join(", ")} />
        )}
        {s.transport === "http" && s.auth === "oauth" && <Meta k={tr("mcp.f_auth")} v={tr("mcp.auth_oauth")} mono={false} />}
        {s.transport === "http" && Object.keys(s.headers || {}).length > 0 && (
          <Meta k={tr("mcp.f_headers")} v={Object.keys(s.headers || {}).join(", ")} />
        )}
      </div>
      <CatalogRowNotes catalogRef={s.catalogRef} status={catalog} />
      {/* A row that is on but not "ready" would start and fail — say why rather than
          leaving the user to discover it from a broken session. */}
      {s.enabled && !s.ready && (
        <p className="ps-note ps-note-warn">
          {needsMemberSecrets(s) ? tr("mcp.needs_member_secrets") : tr("mcp.not_ready")}
        </p>
      )}
      {s.clashes && s.clashes.length > 0 && (
        <p className="ps-note ps-note-warn">
          {tr("mcp.name_clash", { name: s.name, kinds: s.clashes.map((k) => agentOf(k).label).join(" / ") })}
        </p>
      )}
      <EgressNote
        url={s.url}
        check={egress}
        defaultReason={tr("mcp.egress_reason_for", { name: s.name })}
        onProposed={onProposed}
        distributed={s.origin === "tenant"}
      />
      {/* The builtin "af" server has no connection details (it is the session-side server of the
          self-reporting fast path, docs/log/51 Phase 3), so showing it the same "configure this
          under Connections" note as the operational integrations would be a lie. */}
      {s.origin === "builtin" && (
        <p className="ps-note">{tr(builtinNote(s.id))}</p>
      )}
      {s.origin === "tenant" && (
        <p className="ps-note">{s.userSecret ? tr("mcp.tenant_user_secret_note") : tr("mcp.tenant_note")}</p>
      )}
      {grouped ? <OAuthRowDiff flow={oauth} enabled={s.enabled} /> : <OAuthPanel flow={oauth} />}
      {/* Straight to the start the Agent guards: it stops with catalog_issuer_changed, and the member
          confirms the new sign-in server before anything is recorded or opened. */}
      {catalogNoOAuth && (
        <div className="ps-note mcp-catalog-signin" data-testid="mcp-catalog-signin">
          {tr("mcp.catalog_no_oauth_note")}{" "}
          <button className="ghost mcp-btn" disabled={oauth.busy} onClick={() => void oauth.signIn()}>
            {tr("mcp.oauth_probe_signin")}
          </button>
        </div>
      )}
      {/* A row on its own shows its refusal inside its sign-in card (OAuthPanel); a member of a shared
          sign-in has no card of its own, so its refusal stays here. */}
      {oauth.active && grouped && <RefusalNote refusal={oauth.status?.lastRefusal} />}
      {/* A member of a shared sign-in does not sign in from its test result: that would start one from a
          switched-off server or past the group's panel. The result stays; the panel (or this row's
          fix) is where signing in happens. */}
      {/* An earlier test result that said "sign-in required" is not a reason to offer a sign-in once the
          latest refusal says what is missing is a permission the tenant does not distribute. */}
      <ProbeView
        probe={probe}
        onSignIn={(oauth.active && !grouped && !stepUpHidden(oauth.status)) || catalogNoOAuth ? () => void oauth.signIn() : undefined}
        hideSignInHint={grouped || stepUpHidden(oauth.status)}
      />
    </li>
  );
}

export function targetsText(tg: { assistant: boolean; session: boolean; watch?: boolean } | undefined, tr: ReturnType<typeof useT>): string {
  const on: string[] = [];
  if (tg?.assistant) on.push(tr("mcp.target_assistant"));
  if (tg?.session) on.push(tr("mcp.target_session"));
  if (tg?.watch) on.push(tr("mcp.target_watch"));
  return on.length > 0 ? on.join(" / ") : tr("mcp.target_none");
}

// Meta comes from the shared primitives in mcpForm.tsx (it was identical to the AWS profiles' one).

// ProbeView renders one connection-test outcome (docs/log/48 §10). On failure the server's
// own stderr / body tail is shown verbatim — a broken command almost always explains
// itself there, and paraphrasing it would only hide the cause.
export function ProbeView({ probe, onSignIn, hideSignInHint }: { probe?: ProbeResult; onSignIn?: () => void; hideSignInHint?: boolean }) {
  const tr = useT();
  if (!probe) return null;
  if (isOAuthRequired(probe) && probe.oauth) {
    // A refusal of the member's own authenticated call is the more specific news: a sign-in is not
    // what is missing, so it comes first.
    return (
      <>
        {probe.refusal && <RefusalProbe refusal={probe.refusal} />}
        <OAuthProbeView report={probe.oauth} onSignIn={probe.refusal ? undefined : onSignIn} hideSignInHint={hideSignInHint || !!probe.refusal} />
      </>
    );
  }
  if (!probe.ok) {
    return (
      <div className="mcp-probe mcp-probe--bad">
        <Icon name="error" />
        <div>
          <div>{probeErrText(probe) || tr("mcp.test_failed")}</div>
          {probe.detail && <pre className="mcp-probe-detail">{probe.detail}</pre>}
        </div>
      </div>
    );
  }
  return (
    <>
      <div className="mcp-probe mcp-probe--ok">
        <Icon name="pass" />
        <div>
          <div>
            {tr("mcp.test_ok", {
              name: probe.serverName || "?",
              version: probe.serverVersion || "?",
              count: probe.toolCount,
              ms: probe.elapsedMs,
            })}
          </div>
          {probe.revision && <div className="muted mcp-probe-muted">{tr("mcp.test_revision", { rev: probe.revision })}</div>}
          {probe.tools && probe.tools.length > 0 && <div className="muted mono mcp-probe-muted mcp-probe-mono">{probe.tools.join(", ")}</div>}
        </div>
      </div>
      {probe.oauth && <OAuthProbeView report={probe.oauth} publicTools />}
      {probe.refusal && <RefusalProbe refusal={probe.refusal} />}
    </>
  );
}

function RefusalProbe({ refusal }: { refusal: Refusal }) {
  const tr = useT();
  return (
    <div className="mcp-probe mcp-probe--bad" data-testid="mcp-probe-refusal">
      <Icon name="error" />
      <div>{refusalText(tr, refusal)}</div>
    </div>
  );
}

// OAuthProbeView is the test result of a server that wants an OAuth sign-in: what it offers,
// and anything the Agent refused to trust. The Sign in button appears for a saved server whose
// authentication is OAuth (onSignIn); otherwise the note says how to get there.
function OAuthProbeView({ report, onSignIn, hideSignInHint, publicTools }: {
  report: OAuthReport;
  onSignIn?: () => void;
  hideSignInHint?: boolean;
  publicTools?: boolean;
}) {
  const tr = useT();
  const problems = report.problems || [];
  const regLabel = (reg: string[]) =>
    reg.length === 0
      ? tr("mcp.oauth_reg_none")
      : reg.map((r) => (r === "cimd" ? tr("mcp.oauth_reg_cimd") : r === "dcr" ? tr("mcp.oauth_reg_dcr") : r)).join(" / ");
  const problemText = (p: { code: string; issuer?: string }) => {
    return (
      tMaybe(`mcp.oauth_problem_${p.code}`, { issuer: p.issuer || "?" }) ??
      tr("mcp.oauth_problem_unknown", { code: p.code })
    );
  };
  return (
    <div className="mcp-probe info" data-testid="mcp-oauth-probe">
      <Icon name="info" />
      <div>
        <div>{tr(publicTools ? "mcp.oauth_metadata_found" : "mcp.oauth_required")}</div>
        {onSignIn ? (
          <button className="primary mcp-btn" onClick={onSignIn}>
            {tr("mcp.oauth_probe_signin")}
          </button>
        ) : !hideSignInHint && !publicTools && (
          <div className="muted mcp-probe-muted">{tr("mcp.oauth_soon")}</div>
        )}
        {report.challengedScope && <div className="muted mono mcp-probe-muted mcp-probe-mono">{tr("mcp.oauth_scope", { scope: report.challengedScope })}</div>}
        {report.scopesSupported && report.scopesSupported.length > 0 && (
          <ScopeList scopes={report.scopesSupported} inlineKey="mcp.oauth_scopes" summaryKey="mcp.oauth_scopes_summary" className="muted mcp-probe-muted" monoClassName="mcp-probe-mono" />
        )}
        {(report.servers || []).map((s) => (
          <div className="mcp-probe-as" key={s.issuer}>
            <div className="mono mcp-probe-mono">
              {tr("mcp.oauth_as", { issuer: s.issuer })}
              {report.selected === s.issuer && <> {tr("mcp.oauth_as_selected")}</>}
            </div>
            <div className="muted mcp-probe-muted">{tr("mcp.oauth_reg", { paths: regLabel(s.registration || []) })}</div>
            <div className="muted mcp-probe-muted">{tr(s.s256 ? "mcp.oauth_s256_yes" : "mcp.oauth_s256_no")}</div>
            <div className="muted mcp-probe-muted">{tr(s.issParam ? "mcp.oauth_iss_yes" : "mcp.oauth_iss_no")}</div>
          </div>
        ))}
        {problems.length > 0 && (
          <div className="mcp-probe-problems">
            <div>{tr("mcp.oauth_problems")}</div>
            <ul>
              {problems.map((p, i) => (
                <li key={i}>{problemText(p)}</li>
              ))}
            </ul>
          </div>
        )}
      </div>
    </div>
  );
}

// --- member secrets for a tenant user_secret definition (docs/log/48 §5.2) -------------
//
// The tenant distributed WHICH headers this server needs; the values are the member's.
// So the header names are fixed (read-only) and only the values are editable — adding a
// header here would be a value nothing ever reads, since the agent fills in only the
// names the tenant sent.
