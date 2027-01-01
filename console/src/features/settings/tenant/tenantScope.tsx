// tenantScope — the view of a single tenant (rail order plus body).
//
// The same tenant is reached from two entry points: a tenant admin sees their own tenant in
// the Tenant scope, a deployment admin sees any tenant in the Deployment scope. If the
// information architecture differed per entry point, both the documentation and the operation
// would have to exist twice, so the rail order and the body switch live here once and are
// used from both (the only switch is the isSuper prop; server gates are untouched).
//
// Permission is the server's. Both the limits PUT and "approve and enable" for a sign-in
// method are fixed at withSuperAdmin / super_admin (ADR0043 decision 19 / decision 30); what
// is switched here is presentation only.
import { FieldLabel } from "../../../ui/FieldLabel.tsx";
import { NO_AUTOFILL } from "../../../ui/noAutofill.ts";
import { useEffect, useRef, useState } from "react";
import { errText } from "../../../core/api/client.ts";
import { isOk } from "../api.ts";
import { deleteTenant, putTenantLimits } from "./tenantApi.ts";
import { useT } from "../../../lib/i18n/index.ts";
import { Icon } from "../../../ui/Icon.tsx";
import { ConfirmDialog } from "../../../ui/ConfirmDialog.tsx";
import { useToast } from "../../../ui/ToastProvider.tsx";
import { fmtGbHint } from "../parts/adminShared.ts";
import { useReportEdited } from "../parts/dirtyScope.tsx";
import type { Member, Tenant } from "../parts/adminShared.ts";
import { TenantLoginRules, TenantLoginRulesView } from "./tenantLoginRules.tsx";
import { TenantSignInMethods } from "./tenantSignInMethods.tsx";
import { PoolBudgetHint, type PoolBudget } from "./ec2Pool.tsx";
import { TenantExternalMemoryView } from "./tenantExternalMemory.tsx";
import { TenantWatchSourcesView } from "./tenantWatchSources.tsx";
import { TenantAssistantSourcesView } from "./tenantAssistantSources.tsx";
import { TenantMemoQueuesView } from "./tenantMemoQueues.tsx";
import { TenantNetworkView } from "./tenantNetwork.tsx";
import { TenantMCPOAuthView } from "./tenantMCPOAuth.tsx";
import { TenantSSHView } from "./tenantSSH.tsx";
import { TenantLimitBoardView } from "../../limits/TenantLimitBoardView.tsx";
import { TenantBranchRulesView } from "./tenantBranchRules.tsx";
import { TenantMemberDefaultsPanel } from "./tenantMemberDefaults.tsx";
import { TenantGitOAuthView } from "./tenantGitOAuth.tsx";
import { TenantPushView } from "./tenantPush.tsx";
import { TenantMachineView } from "./tenantMachine.tsx";
import { TenantBoostView } from "./tenantBoost.tsx";
import { TenantEngineAccessView } from "./tenantEngineAccess.tsx";
import { TenantModelAccessView } from "./tenantModelAccess.tsx";
import { MembersPanel } from "./tenantMembers.tsx";
import { MemberView } from "./tenantMemberDetail.tsx";
import { AllSessionsView, AuditView, UsageView } from "./tenantOps.tsx";
import { CloudCostAdminView } from "../../cost/CloudCostView.tsx";
import { McpAdminView } from "../mcp/mcpAdmin.tsx";
import { TenantMcpCallsView } from "../../usage/McpCallsView.tsx";
import { EngineCatalogLauncher } from "../admin/adminEngineCatalogLauncher.tsx";

export interface ScopeGroup {
  key: string;
  label: string;
  items: [string, string][];
}

// The rail order. An item is [section key, i18n key]; this order is the display order.
//
// The five under "manage" are the views where the CP returns a tenant admin their own tenant's
// rows (GET /api/admin/{sessions,usage,audit} and /api/admin/mcp-servers).
export function tenantScopeGroups(opts: { cost: boolean; engines?: boolean }): ScopeGroup[] {
  const manage: [string, string][] = [
    ["members", "tenant.tab_members"],
    // Who may use the self-hosted engines (#1215). The tenant admin's own setting, under the
    // deployment admin's tenant-wide switch on the limits screen.
    ["engine-access", "tenant.tab_engine_access"],
    // Which model routes members may use (ADR 0138 D16): the tenant's own credential-policy rule
    // under the deployment's. The CP answers it to tenant_admin and super_admin only.
    ["model-access", "tenant.tab_model_access"],
    ["sessions", "tenant.tab_sessions"],
    ["usage", "tenant.tab_usage"],
    // Cloud cost only exists on a deployment with AWS billing: the item is not created at all
    // rather than being created and then hidden from the rail (docs/log/67 §67.8).
    ...(opts.cost ? ([["cost", "tenant.tab_cost"]] as [string, string][]) : []),
    // The distributed MCP servers' tool-call counts by member (ADR 0149 decision 5): beside running
    // time and cost, as counts, never money.
    ["mcp-calls", "tenant.tab_mcp_calls"],
    ["audit", "tenant.tab_audit"],
    ["mcp", "tenant.tab_mcp"],
    // Branch naming rules (ADR 0103 decision 10): like the MCP distribution above, a list the
    // tenant admin keeps in the CP that every member's Agent pulls.
    ["branch-rules", "tenant.tab_branch_rules"],
    // Defaults for members' Console (ADR 0114 decision 8): the agent the first-run card names.
    ["member-defaults", "tenant.tab_member_defaults"],
    // Whether members may use Agent Fleet memory from outside Agent Fleet (#2318).
    ["external-memory", "tenant.tab_external_memory"],
    // Whether members may register their own MCP servers as watch sources (ADR 0133 §8).
    ["watch-sources", "tenant.tab_watch_sources"],
    // Whether the Assistant may read members' MCP servers as sources (ADR 0159 decision 7).
    ["assistant-sources", "tenant.tab_assistant_sources"],
    // Whether members may give a memo category auto-run settings (ADR 0137 §3).
    ["memo-queues", "tenant.tab_memo_queues"],
    // The reduced engine panel (ADR 0072 open question 11). Created only where the operator
    // granted this tenant `allow_engine_ingest` — like the cost item above, the item does not
    // exist rather than existing and being hidden, because the CP answers 403 without the
    // grant and a rail entry that leads to a refusal is worse than no entry.
    //
    // It lives here as well as in the Deployment scope, where the operator's version is: that
    // scope is shown to super_admin only, so tenant settings is the only surface a tenant
    // administrator reaches.
    ...(opts.engines ? ([["engines", "tenant.tab_engines"]] as [string, string][]) : []),
  ];
  return [
    {
      key: "tenant",
      label: "tenant.group_tenant",
      // Limits are about the tenant itself, so they belong to neither login nor manage. The
      // deployment admin decides them, but a tenant admin can read them in the same place.
      // The limit board switch (ADR 0111 addendum item 4) is the tenant admin's, like the
      // machine class: it decides whether the tenant's members can publish at all.
      items: [
        ["limits", "tenant.tab_limits"],
        ["limit-board", "limits.tenant_tab"],
      ],
    },
    {
      key: "login",
      label: "tenant.group_login",
      items: [
        ["signin", "tenant.tab_signin"],
        ["rules", "tenant.tab_rules"],
        // Source-address restriction (docs/log/66). This is the one view here a tenant admin
        // can write; the two above are read-only / super_admin-approved and have another owner.
        ["network", "tenant.tab_network"],
      ],
    },
    // Integrations = registering credentials the tenant created on an external service. That is
    // neither login nor manage, so it is its own group (docs/log/71 §71.4). Today it holds only
    // the git provider OAuth app, but this is the group that grows.
    {
      key: "integrations",
      label: "tenant.group_integrations",
      items: [["git-oauth", "tenant.tab_git_oauth"]],
    },
    { key: "manage", label: "tenant.group_manage", items: manage },
  ];
}

export const TENANT_SCOPE_SECTIONS = tenantScopeGroups({ cost: true, engines: true }).flatMap((g) =>
  g.items.map(([k]) => k),
);

// TenantSummary — the tenant's own numbers (members, running workspaces, tenant-wide limits),
// read-only. The deployment admin decides them (PUT .../limits is fixed at withSuperAdmin), so
// this is what a tenant admin is shown instead of the editor.
function TenantSummary({ tenant }: { tenant: Tenant | null }) {
  const tr = useT();
  if (!tenant) return <p className="muted pad">{tr("tenant.none")}</p>;
  return (
    <section className="admin-panel tenant-summary">
      <h4>
        {tenant.name || tenant.slug}
        <span className="af-note">{tr("tenant.summary_note")}</span>
      </h4>
      <div className="tc-stats">
        <span>
          <Icon name="person" /> {tr("admin.person_count", { n: tenant.users ?? 0 })}
        </span>
        <span className={(tenant.running || 0) > 0 ? "tc-run tc-run--on" : "tc-run"}>
          <Icon name="vm-running" /> {tr("admin.running_ws", { n: tenant.running ?? 0 })}
        </span>
      </div>
      <p className="admin-hint">
        {tr("admin.tenant_limits", { ws: tenant.max_workspaces || "∞", ss: tenant.max_sessions || "∞" })}
      </p>
      {tenant.memo_run_limit !== undefined && <p className="admin-hint">{tr("admin.memo_run_limit_effective", { n: tenant.memo_run_limit })}</p>}
    </section>
  );
}

/** The fields of TenantLimits as the Control Plane has them. */
const storedLimits = (tenant: Tenant | null | undefined) => ({
  maxWs: (tenant?.max_workspaces || 0) as number | string,
  maxSs: (tenant?.max_sessions || 0) as number | string,
  memoRunLimit: (tenant?.memo_run_limit ?? "") as number | string,
  maxRepos: (tenant?.max_git_repos || 0) as number | string,
  maxLfsMb: (Math.round((tenant?.max_lfs_bytes || 0) / 1048576)) as number | string,
  maxWsMemMb: (Math.round((tenant?.max_workspace_mem || 0) / 1048576)) as number | string,
  sessIdle: tenant?.session_idle_timeout || "",
  wsIdle: tenant?.ws_idle_timeout || "",
  refreshQuiet: tenant?.image_refresh_quiet || "",
  interIdle: tenant?.interaction_idle_timeout || "",
  bgHold: tenant?.background_hold_max || "",
  homeHib: tenant?.home_hibernate_after || "",
  homeBackup: tenant?.home_backup_every || "",
  allowUpd: !!tenant?.allow_agent_self_update,
  signinStart: !!tenant?.autostart_on_signin,
  allowIngest: !!tenant?.allow_engine_ingest,
  allowLlm: tenant?.allow_engine_llm !== false,
  allowImage: tenant?.allow_engine_image !== false,
  termRetention: tenant?.terminal_history_retention_days || 0,
  patMaxDays: (tenant?.pat_max_days || 0) as number | string,
});

/** A number as a save sends it. Blank stays blank although a save makes it zero: it is also what a
 *  number field reads as while it holds something unfinished ("1e"), which is unsaved input. */
const sentNumber = (v: number | string) => (v === "" ? "" : +v || 0);
const sentWhole = (v: number | string) => (v === "" ? "" : Math.round(+v || 0));

/** Those fields the way a save sends them. What is unsaved is judged on this too: a space or a
 *  leading zero that a save drops is no change. */
const sentLimits = (f: ReturnType<typeof storedLimits>): ReturnType<typeof storedLimits> => ({
  ...f,
  maxWs: sentNumber(f.maxWs),
  maxSs: sentNumber(f.maxSs),
  memoRunLimit: sentNumber(f.memoRunLimit),
  maxRepos: sentNumber(f.maxRepos),
  maxLfsMb: sentWhole(f.maxLfsMb),
  maxWsMemMb: sentWhole(f.maxWsMemMb),
  sessIdle: f.sessIdle.trim(),
  wsIdle: f.wsIdle.trim(),
  refreshQuiet: f.refreshQuiet.trim(),
  interIdle: f.interIdle.trim(),
  bgHold: f.bgHold.trim(),
  homeHib: f.homeHib.trim(),
  homeBackup: f.homeBackup.trim(),
  patMaxDays: sentWhole(f.patMaxDays),
});

// TenantLimits — the tenant-wide limits and idle auto-stop (super_admin only).
export function TenantLimits({
  slug,
  tenant,
  // Home hibernate / backup only exist on the EC2 slot-pool runtime; elsewhere the fields
  // would do nothing, so they are not rendered at all.
  hasPool,
  onChanged,
}: {
  slug: string;
  tenant: Tenant | null | undefined;
  hasPool: boolean;
  onChanged: () => void;
}) {
  const tr = useT();
  const toast = useToast();
  const stored = storedLimits(tenant);
  const [maxWs, setMaxWs] = useState<number | string>(stored.maxWs);
  const [maxSs, setMaxSs] = useState<number | string>(stored.maxSs);
  const [memoRunLimit, setMemoRunLimit] = useState<number | string>(stored.memoRunLimit);
  const runLimitRef = useRef<HTMLInputElement>(null);
  const [maxRepos, setMaxRepos] = useState<number | string>(stored.maxRepos);
  // LFS cap is stored in bytes but edited in MB for usability.
  const [maxLfsMb, setMaxLfsMb] = useState<number | string>(stored.maxLfsMb);
  // Per-workspace RAM cap: stored in bytes, edited in MB.
  const [maxWsMemMb, setMaxWsMemMb] = useState<number | string>(stored.maxWsMemMb);
  const [sessIdle, setSessIdle] = useState(stored.sessIdle);
  const [wsIdle, setWsIdle] = useState(stored.wsIdle);
  const [refreshQuiet, setRefreshQuiet] = useState(stored.refreshQuiet);
  // A clock used only while waiting on a human decision (question, plan approval, permission).
  // Empty means: follow the session-halt timeout above.
  const [interIdle, setInterIdle] = useState(stored.interIdle);
  // How long background work (a dev server, run_in_background) may hold the Workspace awake.
  const [bgHold, setBgHold] = useState(stored.bgHold);
  const [homeHib, setHomeHib] = useState(stored.homeHib);
  const [homeBackup, setHomeBackup] = useState(stored.homeBackup);
  const [allowUpd, setAllowUpd] = useState(stored.allowUpd);
  const [signinStart, setSigninStart] = useState(stored.signinStart);
  const [allowIngest, setAllowIngest] = useState(stored.allowIngest);
  // ADR 0084 decision 7: the server always resolves its stored nil to true before sending, so
  // `!== false` treats "not loaded yet" the same way — allowed, never a flash of "denied".
  const [allowLlm, setAllowLlm] = useState(stored.allowLlm);
  const [allowImage, setAllowImage] = useState(stored.allowImage);
  const [termRetention, setTermRetention] = useState(stored.termRetention);
  // Longest a personal access token issued in this tenant may live; 0 = only the deployment cap.
  const [patMaxDays, setPatMaxDays] = useState<number | string>(stored.patMaxDays);
  const [saved, setSaved] = useState(false);
  // Set only when the save response reports that the tenant limits no longer fit in the pool.
  const [budget, setBudget] = useState<PoolBudget | null>(null);

  useEffect(() => {
    setMaxWs(stored.maxWs);
    setMaxSs(stored.maxSs);
    setMemoRunLimit(stored.memoRunLimit);
    setMaxRepos(stored.maxRepos);
    setMaxLfsMb(stored.maxLfsMb);
    setMaxWsMemMb(stored.maxWsMemMb);
    setSessIdle(stored.sessIdle);
    setWsIdle(stored.wsIdle);
    setRefreshQuiet(stored.refreshQuiet);
    setInterIdle(stored.interIdle);
    setBgHold(stored.bgHold);
    setHomeHib(stored.homeHib);
    setHomeBackup(stored.homeBackup);
    setAllowUpd(stored.allowUpd);
    setSigninStart(stored.signinStart);
    setAllowIngest(stored.allowIngest);
    setAllowLlm(stored.allowLlm);
    setAllowImage(stored.allowImage);
    setTermRetention(stored.termRetention);
    setPatMaxDays(stored.patMaxDays);
    // eslint-disable-next-line react-hooks/exhaustive-deps -- `stored` is what `tenant` holds
  }, [slug, tenant]);
  const typed = sentLimits({ maxWs, maxSs, memoRunLimit, maxRepos, maxLfsMb, maxWsMemMb, sessIdle, wsIdle, refreshQuiet, interIdle, bgHold, homeHib, homeBackup, allowUpd, signinStart, allowIngest, allowLlm, allowImage, termRetention, patMaxDays });
  const markSaved = useReportEdited(typed, stored);

  const saveLimits = async () => {
    // The server always reports the effective default, so a blank field is an error (as 0 is).
    // Only when no value was ever reported is blank "not read yet": the field is left out and the
    // stored value is kept. A number input holding "1e" reads "" too, but is never intentional.
    const unread = tenant?.memo_run_limit === undefined && !runLimitRef.current?.validity.badInput;
    const runLimit = typed.memoRunLimit === "" && unread ? undefined : Number(typed.memoRunLimit);
    if (runLimit !== undefined && (!Number.isInteger(runLimit) || runLimit < 1 || runLimit > 10)) {
      toast(tr("admin.memo_run_limit_range"), { kind: "error" });
      return;
    }
    const res = await putTenantLimits(slug, {
      max_workspaces: +typed.maxWs,
      max_sessions: +typed.maxSs,
      memo_run_limit: runLimit,
      max_git_repos: +typed.maxRepos,
      max_lfs_bytes: +typed.maxLfsMb * 1048576,
      max_workspace_mem: +typed.maxWsMemMb * 1048576,
      session_idle_timeout: typed.sessIdle,
      ws_idle_timeout: typed.wsIdle,
      image_refresh_quiet: typed.refreshQuiet,
      interaction_idle_timeout: typed.interIdle,
      background_hold_max: typed.bgHold,
      home_hibernate_after: typed.homeHib,
      home_backup_every: typed.homeBackup,
      allow_agent_self_update: allowUpd,
      // Always sent: this PUT rewrites the whole limits blob, so omitting it would switch it off.
      autostart_on_signin: signinStart,
      allow_engine_ingest: allowIngest,
      // Always an explicit true/false (ADR 0084 decision 7): this PUT rewrites the whole
      // limits blob, and omitting the field would reset a prior denial back to nil/allowed.
      allow_engine_llm: allowLlm,
      allow_engine_image: allowImage,
      terminal_history_retention_days: termRetention,
      pat_max_days: +typed.patMaxDays,
    });
    if (res && !isOk(res)) {
      toast(errText(res.error));
      return;
    }
    // The save went through: exceeding the pool is a warning, not a rejection (see the reason
    // on the server side in setTenantLimits). Keep the note about the numbers just entered
    // alongside the saved indicator; a toast would disappear and simply go unread.
    setBudget((isOk(res) && res.pool_budget) || null);
    markSaved();
    setSaved(true);
    setTimeout(() => setSaved(false), 1500);
    onChanged();
  };

  return (
    <section className="admin-panel">
      <div className="admin-fgroup">
        <h4>{tr("admin.limits")}<span className="af-note">{tr("admin.zero_unlimited")}</span></h4>
        <div className="admin-fgrid">
          <label className="admin-fld" data-settings-item="tenant.limits.workspaces">
            <span className="af-cap">{tr("admin.max_workspace")}</span>
            <input {...NO_AUTOFILL} type="number" min="0" value={maxWs} onChange={(e) => setMaxWs(e.target.value)} />
            {/* State next to the field what the limit counts. On a slot-pool deployment,
                reading it as "how many instances this tenant occupies" is always wrong: a
                stopped workspace still holds its instance but is not counted here. */}
            <span className="af-note">{tr("admin.max_workspace_note")}</span>
          </label>
          <label className="admin-fld" data-settings-item="tenant.limits.sessions">
            <span className="af-cap">{tr("admin.max_session")}</span>
            <input {...NO_AUTOFILL} type="number" min="0" value={maxSs} onChange={(e) => setMaxSs(e.target.value)} />
          </label>
          <label className="admin-fld" data-settings-item="tenant.limits.repositories">
            <span className="af-cap">{tr("admin.max_repos")}</span>
            <input {...NO_AUTOFILL} type="number" min="0" value={maxRepos} onChange={(e) => setMaxRepos(e.target.value)} />
          </label>
          <label className="admin-fld" data-settings-item="tenant.limits.lfs">
            <span className="af-cap">{tr("admin.max_lfs")}</span>
            <span className="af-inputwrap">
              <input {...NO_AUTOFILL} type="number" min="0" value={maxLfsMb} onChange={(e) => setMaxLfsMb(e.target.value)} />
              <span className="af-suffix">MB</span>
            </span>
          </label>
          <div className="admin-fld" data-settings-item="tenant.limits.workspace-memory">
            <FieldLabel htmlFor="ts-max-ws-mem" plain className="af-cap" info={<>{tr("admin.ws_mem_hint_1")}<code>WS_MEMORY</code>{tr("admin.ws_mem_hint_2")}<code>AF_MAX_WORKSPACE_MEM</code>{tr("admin.ws_mem_hint_3")}<b>{tr("admin.ws_mem_hint_bold")}</b>{tr("admin.ws_mem_hint_4")}</>}>{tr("admin.max_ws_mem")}</FieldLabel>
            <span className="af-inputwrap">
              <input {...NO_AUTOFILL} id="ts-max-ws-mem" type="number" min="0" step="256" value={maxWsMemMb} onChange={(e) => setMaxWsMemMb(e.target.value)} />
              <span className="af-suffix">MB</span>
            </span>
            <span className="af-unit">{+maxWsMemMb > 0 ? tr("admin.per_container", { hint: fmtGbHint(+maxWsMemMb) }) : tr("admin.zero_no_tenant_cap")}</span>
          </div>
          <label className="admin-fld" data-settings-item="tenant.limits.token-days">
            <span className="af-cap">{tr("admin.pat_max_days")}</span>
            <span className="af-inputwrap">
              <input {...NO_AUTOFILL} type="number" min="0" max="3650" value={patMaxDays} onChange={(e) => setPatMaxDays(e.target.value)} />
              <span className="af-suffix">{tr("admin.pat_max_days_unit")}</span>
            </span>
            <span className="af-unit">{+patMaxDays > 0 ? tr("admin.pat_max_days_set") : tr("admin.zero_no_tenant_cap")}</span>
          </label>
        </div>
        <p className="admin-hint">{tr("admin.pat_max_days_hint")}</p>
      </div>

      {/* Its own group: unlike the limits above, 0 is not "unlimited" here. */}
      <div className="admin-fgroup">
        <h4>{tr("admin.memo_run_group")}</h4>
        <div className="admin-fgrid">
          <label className="admin-fld" data-settings-item="tenant.limits.memo-runs">
            <span className="af-cap">{tr("admin.memo_run_limit_default")}</span>
            <input {...NO_AUTOFILL} ref={runLimitRef} type="number" min="1" max="10" value={memoRunLimit} onChange={(e) => setMemoRunLimit(e.target.value)} />
            <span className="af-note">{tr("admin.memo_run_limit_range")}</span>
          </label>
        </div>
      </div>

      <div className="admin-fgroup">
        <h4>{tr("admin.idle_autostop")}<span className="af-note">{tr("admin.empty_deploy_default")}</span></h4>
        <div className="admin-fgrid">
          <label className="admin-fld" data-settings-item="tenant.limits.session-halt">
            <span className="af-cap">{tr("admin.session_halt")}</span>
            <input {...NO_AUTOFILL} type="text" placeholder={tr("admin.idle_ph_30m")} value={sessIdle} onChange={(e) => setSessIdle(e.target.value)} />
          </label>
          <div className="admin-fld" data-settings-item="tenant.limits.decision-halt">
            <FieldLabel htmlFor="ts-interaction-halt" plain className="af-cap" info={tr("admin.interaction_hint")}>{tr("admin.interaction_halt")}</FieldLabel>
            <input id="ts-interaction-halt" {...NO_AUTOFILL} type="text" placeholder={tr("admin.interaction_ph")} value={interIdle} onChange={(e) => setInterIdle(e.target.value)} />
          </div>
          <label className="admin-fld" data-settings-item="tenant.limits.background-hold">
            <span className="af-cap">{tr("admin.background_hold")}</span>
            <input {...NO_AUTOFILL} type="text" placeholder={tr("admin.background_hold_ph")} value={bgHold} onChange={(e) => setBgHold(e.target.value)} />
          </label>
          <label className="admin-fld" data-settings-item="tenant.limits.workspace-stop">
            <span className="af-cap">{tr("admin.ws_stop")}</span>
            <input {...NO_AUTOFILL} type="text" placeholder={tr("admin.idle_ph_60m")} value={wsIdle} onChange={(e) => setWsIdle(e.target.value)} />
          </label>
          <div className="admin-fld" data-settings-item="tenant.limits.image-refresh">
            <FieldLabel htmlFor="ts-image-refresh-quiet" plain className="af-cap" info={tr("admin.image_refresh_hint")}>{tr("admin.image_refresh_quiet")}</FieldLabel>
            <input id="ts-image-refresh-quiet" {...NO_AUTOFILL} type="text" placeholder={tr("admin.image_refresh_quiet_ph")} value={refreshQuiet} onChange={(e) => setRefreshQuiet(e.target.value)} />
          </div>
        </div>
        <p className="admin-hint">
          {tr("admin.idle_hint_1")}<code>30m</code> / <code>2h</code> / <code>90s</code>{tr("admin.idle_hint_2")}<code>0</code>{tr("admin.idle_hint_3")}
        </p>
      </div>

      {/* Only the EC2 slot pool has somewhere cheaper to put a home; on the other
          runtimes this field would be a control that does nothing. */}
      {hasPool && (
        <div className="admin-fgroup">
          <h4>{tr("admin.hibernate_title")}<span className="af-note">{tr("admin.empty_deploy_default")}</span></h4>
          <div className="admin-fgrid">
            <label className="admin-fld" data-settings-item="tenant.limits.home-hibernate">
              <span className="af-cap">{tr("admin.hibernate_after")}</span>
              <input {...NO_AUTOFILL} type="text" placeholder={tr("admin.hibernate_ph")} value={homeHib} onChange={(e) => setHomeHib(e.target.value)} />
            </label>
          </div>
          <p className="admin-hint">{tr("admin.hibernate_hint")}</p>
          <p className="admin-hint">{tr("admin.hibernate_warn")}</p>
        </div>
      )}

      {/* Only on this runtime is home pinned to a single AZ, so losing a whole AZ is a concern
          only here; elsewhere home is not bound to one AZ at all. */}
      {hasPool && (
        <div className="admin-fgroup">
          <h4>{tr("admin.backup_title")}<span className="af-note">{tr("admin.empty_deploy_default")}</span></h4>
          <div className="admin-fgrid">
            <div className="admin-fld" data-settings-item="tenant.limits.home-backup">
              <FieldLabel htmlFor="ts-backup-every" plain className="af-cap" info={tr("admin.backup_hint")}>{tr("admin.backup_every")}</FieldLabel>
              <input id="ts-backup-every" {...NO_AUTOFILL} type="text" placeholder={tr("admin.backup_ph")} value={homeBackup} onChange={(e) => setHomeBackup(e.target.value)} />
            </div>
          </div>
          <p className="admin-hint">{tr("admin.backup_warn")}</p>
        </div>
      )}

      <div className="admin-fgroup">
        <h4>{tr("admin.term_log_title")}</h4>
        <label className="admin-fld" data-settings-item="tenant.limits.terminal-log">
          <span className="af-cap">{tr("admin.retention")}</span>
          <select value={termRetention} onChange={(e) => setTermRetention(Number(e.target.value))}>
            <option value={0}>{tr("admin.retention_off")}</option>
            <option value={1}>{tr("admin.days_1")}</option>
            <option value={7}>{tr("admin.days_7")}</option>
            <option value={30}>{tr("admin.days_30")}</option>
          </select>
        </label>
        <p className="admin-hint">{tr("admin.term_log_hint")}</p>
      </div>

      <div className="admin-fgroup">
        <h4>{tr("admin.signin_start_title")}</h4>
        <label className="admin-check" data-settings-item="tenant.limits.sign-in-start">
          <input type="checkbox" checked={signinStart} onChange={(e) => setSigninStart(e.target.checked)} />
          <span>{tr("admin.signin_start")}</span>
        </label>
        <p className="admin-hint">{tr("admin.signin_start_hint")}</p>
      </div>

      <div className="admin-fgroup">
        <h4>{tr("admin.agent_cli_update")}</h4>
        <label className="admin-check" data-settings-item="tenant.limits.agent-update">
          <input type="checkbox" checked={allowUpd} onChange={(e) => setAllowUpd(e.target.checked)} />
          <span>{tr("admin.allow_self_update")}</span>
        </label>
        <p className="admin-hint">{tr("admin.allow_self_update_hint")}</p>
      </div>

      {/* The one tenant axis the engine model catalogue has (ADR 0072 open question 11). The
          catalogue is deployment-wide and stays that way, so this grants the right to ADD to it
          and nothing else — the hint says so, because reading it as isolation is the mistake
          that is expensive to discover later. */}
      <div className="admin-fgroup">
        <h4>{tr("admin.engine_ingest_title")}</h4>
        <label className="admin-check" data-settings-item="tenant.limits.engine-ingest">
          <input type="checkbox" checked={allowIngest} onChange={(e) => setAllowIngest(e.target.checked)} />
          <span>{tr("admin.allow_engine_ingest")}</span>
        </label>
        <p className="admin-hint">{tr("admin.allow_engine_ingest_hint")}</p>
      </div>

      {/* ADR 0084 decision 7: whether this tenant may USE the deployment's self-hosted
          engines at all — a cost decision (a GPU box is billed per hour), separate from the
          ingest grant above (who may add to the catalogue). Role-grained, not model-grained:
          the catalogue itself has no tenant axis (ADR 0072). */}
      <div className="admin-fgroup">
        <h4>{tr("admin.engine_use_title")}</h4>
        <label className="admin-check" data-settings-item="tenant.limits.engine-chat">
          <input type="checkbox" checked={allowLlm} onChange={(e) => setAllowLlm(e.target.checked)} />
          <span>{tr("admin.allow_engine_llm")}</span>
        </label>
        <label className="admin-check" data-settings-item="tenant.limits.engine-image">
          <input type="checkbox" checked={allowImage} onChange={(e) => setAllowImage(e.target.checked)} />
          <span>{tr("admin.allow_engine_image")}</span>
        </label>
        <p className="admin-hint">{tr("admin.engine_use_hint")}</p>
      </div>

      <div className="admin-actions">
        <button onClick={saveLimits} className="primary">{tr("common.save")}</button>
        {saved && <span className="saved-note"><Icon name="check" /> {tr("admin.saved")}</span>}
      </div>
      {/* The save already happened. Placed below the save button so it reads as "saved, but it
          does not fit this deployment's slots" rather than "the save failed". */}
      {budget && <PoolBudgetHint budget={budget} />}
    </section>
  );
}

// TenantDeletePanel — delete a tenant (docs/log/61 §61.18, super_admin only).
//
// Placed at the end of the limits section, which is the "tenant itself" section rather than
// members, login or manage. Only reachable from Admin (the settings screen
// passes no onDelete): a tenant's own settings screen has no business offering to delete it.
//
// The refusal reason is shown verbatim from the server. Each one is a variation of "what is
// not empty cannot be deleted", phrased as "do X first".
function TenantDeletePanel({ slug, onDeleted }: { slug: string; onDeleted: () => void }) {
  const tr = useT();
  const toast = useToast();
  const [confirm, setConfirm] = useState(false);
  const [busy, setBusy] = useState(false);
  const del = async () => {
    setBusy(true);
    try {
      const res = await deleteTenant(slug);
      if (res && !isOk(res)) {
        toast(errText(res.error));
        return;
      }
      setConfirm(false);
      onDeleted();
    } finally {
      setBusy(false);
    }
  };
  return (
    <section className="admin-panel">
      <div className="admin-fgroup" data-settings-item="tenant.limits.delete">
        <h4>{tr("admin.delete_tenant_title")}</h4>
        <p className="admin-hint">{tr("admin.delete_tenant_hint")}</p>
        <p className="admin-hint">{tr("admin.delete_tenant_repo_hint")}</p>
        <div className="admin-actions">
          <button className="danger-btn" disabled={busy} onClick={() => setConfirm(true)}>
            <Icon name="trash" /> {tr("admin.delete_tenant")}
          </button>
        </div>
      </div>
      {confirm && (
        <ConfirmDialog
          title={tr("admin.delete_tenant_confirm_title", { slug })}
          confirmLabel={tr("admin.delete_tenant_confirm")}
          busy={busy}
          onCancel={() => setConfirm(false)}
          onConfirm={del}
        >
          <p>{tr("admin.delete_tenant_body")}</p>
          <p className="muted">{tr("admin.delete_tenant_kept")}</p>
        </ConfirmDialog>
      )}
    </section>
  );
}

// TenantScopeBody — the body of the selected section. Members is two stages, list then detail,
// and the stage state (member) is owned by the caller because the back stack differs per entry
// point (tenant settings goes detail -> rail; admin goes on back to the tenant list).
export function TenantScopeBody({
  slug,
  tenant,
  section,
  isSuper,
  hasPool = false,
  member,
  onOpenMember,
  onCloseMember,
  onMemberGone = onCloseMember,
  onChanged,
  onDeleted,
}: {
  slug: string;
  tenant: Tenant | null;
  section: string;
  /** super_admin as returned by the server. Switches editing limits and rules, and approving
   *  a sign-in method. */
  isSuper: boolean;
  hasPool?: boolean;
  member: Member | null;
  onOpenMember: (m: Member) => void;
  onCloseMember: () => void;
  /** Closes the member after a removal, with nothing left to ask about. */
  onMemberGone?: () => void;
  onChanged: () => void;
  /** Delete tenant is shown only when this is passed (Deployment scope only, docs/log/61 §61.18). */
  onDeleted?: () => void;
}) {
  const tr = useT();
  // Every view that holds state is keyed by the tenant: without it a commit under the next
  // tenant's name still has this one's values, drafts and open confirmations (deleting a tenant).
  // The machine class belongs to the tenant admin, so unlike the limits themselves it is not
  // switched on isSuper (docs/log/70 §70.4.3; the PUT is gated by tenantAdminFor). On a
  // deployment with a single class the component renders nothing, so no condition is needed.
  if (section === "limits") {
    return (
      <>
        {isSuper ? (
          <TenantLimits key={"limits-" + slug} slug={slug} tenant={tenant} hasPool={hasPool} onChanged={onChanged} />
        ) : (
          <TenantSummary tenant={tenant} />
        )}
        <TenantMachineView key={slug} slug={slug} />
        <TenantBoostView key={"boost-" + slug} slug={slug} />
        <TenantPushView key={"push-" + slug} slug={slug} />
        {/* Delete goes last: a destructive action never sits above the two everyday views. */}
        {isSuper && onDeleted && <TenantDeletePanel key={"delete-" + slug} slug={slug} onDeleted={onDeleted} />}
      </>
    );
  }
  // The rules are read-only for a tenant admin (the PUT is fixed at withSuperAdmin), but making
  // them read-only for a super_admin too would leave the deployment admin staring at a screen
  // that says only the deployment admin can change this.
  if (section === "rules") {
    return isSuper ? (
      <TenantLoginRules key={slug} slug={slug} tenant={tenant} onChanged={onChanged} />
    ) : (
      <TenantLoginRulesView slug={slug} tenant={tenant} />
    );
  }
  if (section === "network") {
    return (
      <>
        <TenantNetworkView key={slug} slug={slug} />
        <TenantMCPOAuthView key={`oauth-${slug}`} slug={slug} />
        <TenantSSHView key={`ssh-${slug}`} slug={slug} />
      </>
    );
  }
  if (section === "limit-board") return <TenantLimitBoardView key={slug} slug={slug} />;
  if (section === "engine-access") return <TenantEngineAccessView key={slug} slug={slug} />;
  if (section === "model-access") return <TenantModelAccessView key={slug} slug={slug} isSuper={isSuper} />;
  // The reduced engine panel, which since the panel was split in two is the MODELS screen and
  // only that — the other half buys and stops a GPU, which a tenant admin may never do. Still
  // the same component the operator sees: it draws itself from the `super_admin` flag in its
  // own answer (ADR 0072 open question 11), so there is one screen to keep working rather than
  // a copy that drifts. The rail's own label has always said "models" (tenant.tab_engines).
  if (section === "engines") return <EngineCatalogLauncher key={slug} />;
  // Not switched on isSuper: the git provider OAuth app belongs to the tenant admin, and its
  // PUT is gated by tenantAdminFor (ADR 0052 decision 3).
  if (section === "git-oauth") return <TenantGitOAuthView key={slug} slug={slug} />;
  if (section === "members") {
    if (member) {
      return (
        <>
          <div className="admin-nav tenant-drill">
            <button type="button" className="admin-back" onClick={onCloseMember}>
              <Icon name="arrow-left" /> {tr("common.back")}
            </button>
            <nav className="admin-crumbs">
              <button type="button" className="crumb" onClick={onCloseMember}>
                {tr("tenant.tab_members")}
              </button>
              <Icon name="chevron-right" className="crumb-sep" />
              <span className="crumb here">{member.user_key}</span>
            </nav>
          </div>
          <MemberView
            slug={slug}
            member={member}
            isSuper={isSuper}
            onChanged={onChanged}
            // Never leave a removed member's detail open: go back to the list and reload.
            onRemoved={() => {
              onMemberGone();
              onChanged();
            }}
          />
        </>
      );
    }
    return <MembersPanel key={slug} slug={slug} isSuper={isSuper} onOpenMember={onOpenMember} />;
  }
  // The manage views get only the single tenant this screen is looking at. isSuper={false} here
  // does not mean "you are not a deployment admin"; it means "this view does not cross tenants"
  // and suppresses the tenant selector (the server still decides whose rows come back). slug is
  // the key so switching tenants re-establishes the polling as well.
  const one = tenant ? [tenant] : [];
  if (section === "sessions") return <AllSessionsView key={slug} tenants={one} isSuper={false} />;
  if (section === "usage") return <UsageView key={slug} tenants={one} isSuper={false} />;
  if (section === "cost") return <CloudCostAdminView key={slug} tenants={one} isSuper={false} />;
  if (section === "audit") return <AuditView key={slug} tenants={one} isSuper={false} />;
  if (section === "mcp") return <McpAdminView key={slug} tenants={one} />;
  if (section === "mcp-calls") return <TenantMcpCallsView key={slug} slug={slug} />;
  if (section === "branch-rules") return <TenantBranchRulesView key={slug} slug={slug} />;
  if (section === "member-defaults") return <TenantMemberDefaultsPanel key={slug} slug={slug} />;
  if (section === "external-memory") return <TenantExternalMemoryView key={slug} slug={slug} />;
  if (section === "watch-sources") return <TenantWatchSourcesView key={slug} slug={slug} />;
  if (section === "assistant-sources") return <TenantAssistantSourcesView key={slug} slug={slug} />;
  if (section === "memo-queues") return <TenantMemoQueuesView key={slug} slug={slug} />;
  // tenant is passed because this view carries two toggles, "accept" and "show as a button"
  // (docs/log/61 §61.17.5). Only a super_admin can flip them, and the rules PUT stays fixed at
  // withSuperAdmin (decision 19). onChanged reloads the four columns.
  // Keyed so that a half-filled form is never saved to the tenant switched to.
  return <TenantSignInMethods key={slug} slug={slug} isSuper={isSuper} tenant={tenant} onChanged={onChanged} />;
}
