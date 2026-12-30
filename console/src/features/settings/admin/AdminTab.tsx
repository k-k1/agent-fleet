import { useCallback, useEffect, useRef, useState } from "react";
import { isOk } from "../api.ts";
import { getAdminTenants, getEc2Pool, getEngines } from "./adminApi.ts";
import { mobileMatches } from "../../../lib/device.ts";
import { useBackClose } from "../../../lib/backClose.ts";
import { Icon } from "../../../ui/Icon.tsx";
import { useT } from "../../../lib/i18n/index.ts";
import type { Member, Tenant } from "../parts/adminShared.ts";
import { SectionBoundary } from "../parts/SectionBoundary.tsx";
import { SettingsLinkMiss } from "../parts/SettingsLinkMiss.tsx";
import { useRevealActiveRailItem } from "../parts/useRevealActiveRailItem.ts";
import { orgItemOf } from "../items/link.ts";
import { useOrgItemLink, type PageOffer } from "../parts/useSettingsItemLink.ts";
import { AllSessionsView, AuditView, UsageView } from "../tenant/tenantOps.tsx";
import { CloudCostAdminView, useCostProfile } from "../../cost/CloudCostView.tsx";
import { McpAdminView } from "../mcp/mcpAdmin.tsx";
import { PoolView } from "../tenant/ec2Pool.tsx";
import { SignInMethodRegister } from "../tenant/tenantSignInMethods.tsx";
// The per-tenant surface (both the rail order and the body) is shared with the tenant settings
// modal: the same tenant seen from a different entry point must not get a different IA.
import { TenantScopeBody, tenantScopeGroups } from "../tenant/tenantScope.tsx";
import { BrandAdminView } from "./adminBrand.tsx";
import { EgressView } from "./adminEgress.tsx";
import { McpTrustedHostsView } from "./adminMcpTrusted.tsx";
import { DevIdpAdminView } from "./adminDevIdp.tsx";
import { ReleaseNoticeAdminView } from "./adminReleaseNotice.tsx";
import { AdminModelAccessView } from "./adminModelAccess.tsx";
import { TtsAdminView } from "./adminTts.tsx";
import { EnginesAdminView } from "./adminEngines.tsx";
import { EngineTokensAdminView } from "./adminEngineTokens.tsx";
import { TenantsList } from "./adminTenants.tsx";
import { lastAdminPlace, lastTenantSlug, rememberAdminPlace, useSettingsUI } from "../store.ts";

// AdminTab (the super_admin surface) — the same left rail + body two-pane shell as personal and
// tenant settings.
//
// The rail has two levels:
//   root   … tenant list / sign-in registry, deployment-wide (egress, TTS, slots), and
//            cross-cutting views (sessions, uptime, cost, audit, MCP distribution)
//   tenant … opening a tenant from the list swaps the whole rail for that tenant's quota /
//            login / operations sections, in the same order as the tenant settings modal.
//            Members drill one more level inside the body.
//
// A rail rather than a row of segmented tabs: a single row does not survive past ~6 tabs, and
// the old shape needed horizontal scrolling plus a swipe workaround on phones. Device/browser
// back goes through the same useBackClose layers as ui/Modal — no private history entries.

interface RailGroup {
  key: string;
  label: string;
  items: [string, string][];
}

function rootGroups(opts: { pool: boolean; cost: boolean; engines: boolean; isSuper: boolean }): RailGroup[] {
  return [
    {
      key: "tenants",
      label: "admin.group_tenants",
      items: [
        ["tenants", "admin.tenants_list"],
        // Registry of the sign-in methods tenants defined (docs/log/61 §61.11.6). Only a
        // deployment administrator can approve them, so the surface exists only for them.
        ["register", "admin.tab_register"],
      ],
    },
    {
      key: "deployment",
      label: "admin.group_deployment",
      items: [
        ["egress", "admin.mode_egress"],
        // Which client hosts the MCP OAuth server trusts (ADR 0118): deployment-wide, super admin only.
        ["mcp-trusted", "admin.mode_mcp_trusted"],
        ["tts", "admin.mode_tts"],
        // Which deployment this is (favicon colour + app-name label). Unconditional: it
        // works the same on every runtime, and it is the one item here that is about
        // telling this deployment from the next one.
        ["brand", "admin.mode_brand"],
        // Whether members can use the development OIDC IdP (ADR 0116): deployment-wide, on by
        // default, so it is listed unconditionally like the appearance item.
        ["dev-idp", "admin.mode_dev_idp"],
        // Whether the Console tells deployment administrators that a newer release is out
        // (control-plane/version_info.go). The item is super_admin-only on the CP, and this
        // rail is the operator's, so it is listed unconditionally like the appearance item.
        ["release-notice", "admin.mode_release_notice"],
        // The deployment's credential policy (ADR 0138 D16): the ceiling, the deployment rule and
        // the tenant caps. Every write there is super_admin-only on the CP, so the item exists
        // for a super_admin alone.
        ...(opts.isSuper ? ([["model-access", "admin.mode_model_access"]] as [string, string][]) : []),
        // Self-hosted inference (ADR 0071) is opt-in, and this item used to be hidden unless
        // the deployment actually ran an engine — an empty one would have read as "my engines
        // disappeared". 🔴 Since ADR 0072 decision 11 the panel has something to say with zero
        // engines: what there is to run, browsed straight from Hugging Face / Civitai, which is
        // exactly what somebody deciding whether to stand 60-engines up needs. So the condition
        // is now "this Control Plane serves the panel", not "it has engines".
        // "engines" alone here, not a second "engine-models" item beside it: this whole rail is
        // the OPERATOR's (a granted tenant_admin reaches the catalogue through the tenant
        // settings modal's own "engines" item instead — tenantScope.tsx — and never sees this
        // one), so the machine screen and the model catalogue are one visit, not two: the model
        // catalogue opens as its own pane from a button on the machine's row rather than as a
        // sibling rail entry.
        ...(opts.engines
          ? ([
              ["engines", "admin.mode_engines"],
              ["engine-tokens", "admin.mode_engine_tokens"],
            ] as [string, string][])
          : []),
        // The slot pool exists on one runtime only. An empty "slots" item on a Fargate
        // deployment reads as "my slots disappeared".
        ...(opts.pool ? ([["pool", "admin.mode_pool"]] as [string, string][]) : []),
      ],
    },
    {
      key: "across",
      label: "admin.group_across",
      items: [
        ["sessions", "admin.mode_sessions"],
        ["usage", "admin.mode_usage"],
        // docker / native have no AWS bill, and a cost surface full of zeros reads as "free",
        // so the item is not created at all (docs/log/67 §67.8, ADR 0048 decision 9).
        ...(opts.cost ? ([["cost", "admin.mode_cost"]] as [string, string][]) : []),
        ["audit", "admin.mode_audit"],
        ["mcp", "admin.mode_mcp"],
      ],
    },
  ];
}

export function AdminTab() {
  const tr = useT();
  const [tenants, setTenants] = useState<Tenant[] | null>(null);
  const [forbidden, setForbidden] = useState(false);
  const [isSuper, setIsSuper] = useState(false); // super_admin: unlocks deployment-wide controls
  // Deployment-level problems only the operator can fix (CP environment), as codes. Shown on
  // every section rather than one of them: a deployment storing credentials in plaintext is not
  // something an administrator should have to go looking for (#1080).
  const [warnings, setWarnings] = useState<string[]>([]);
  // Whether this deployment HAS a slot pool. One cheap probe at mount; the endpoint
  // answers {"runtime":"other"} everywhere else.
  // "unread" and null (not answered yet) matter to a link alone; the rail offers it on true.
  const [pool, setPool] = useState<PageOffer>(null);
  const hasPool = pool === true;
  // Whether this Control Plane serves the engines panel — NOT whether the deployment runs an
  // engine. An answer carrying an `engines` array is the evidence, empty or not (ADR 0072
  // decision 11: browsing what there is to run needs no engine, no token and no bucket). Still
  // never the absence of an error: a CP from before the routes moved out of the engine
  // registry's guard answers 404 here, and there the panel would be an empty room.
  const [enginesPanel, setEnginesPanel] = useState<PageOffer>(null);
  const hasEngines = enginesPanel === true;
  // Whether this deployment HAS an AWS bill. Runtime-declared, not configured.
  const costProfile = useCostProfile();

  // scope = the slug of the open tenant (null = root). section is the rail position, remembered
  // separately for root and tenant so closing a tenant just returns to the list. All three are
  // restored from where the modal was last left (#1100); the member level is not.
  const [scope, setScope] = useState<string | null>(() => lastAdminPlace().scope);
  const [rootSection, setRootSection] = useState(() => lastAdminPlace().root);
  const [scopeSection, setScopeSection] = useState(() => lastAdminPlace().scopeSection);
  const [member, setMember] = useState<Member | null>(null);
  // Phones use the same drill-down as personal settings: rail → body, back returns to the rail.
  const [entered, setEntered] = useState(false);

  // A link to an item of Admin, or of a tenant that only Admin shows.
  const asked = useSettingsUI((s) => (s.orgItem?.dialog === "admin" ? s.orgItem : null));
  const dropLink = useCallback(() => {
    if (asked) useSettingsUI.getState().clearOrgItem();
  }, [asked]);
  // Every way back drops what a link asked for, as going on to another page does.
  function closeMember() {
    dropLink();
    setMember(null);
  }
  function backToRail() {
    dropLink();
    setEntered(false);
  }
  // The menu offers Admin to a deployment administrator only; a link is open to anyone.
  const [byLink, setByLink] = useState(!!asked);
  // Taken while rendering, not in an effect: an effect leaves one commit of the page and tenant
  // shown before, where the same item would be found, scrolled to and flashed.
  const [taken, setTaken] = useState<typeof asked>(null);
  if (asked && asked !== taken) {
    setTaken(asked);
    setByLink(true);
    setMember(null);
    setEntered(true);
    if (asked.scope === "deployment") {
      setScope(null);
      if (asked.section) setRootSection(asked.section);
    } else {
      if (asked.section) setScopeSection(asked.section);
      // The tenant last used here comes before the one last used in tenant settings.
      setScope((cur) => asked.slug || cur || lastTenantSlug() || null);
    }
  }

  const contentRef = useRef<HTMLDivElement>(null);
  const railRef = useRevealActiveRailItem();

  // Back layers pop in the order they were pushed (useBackClose's shared stack). Declaration
  // order is rail ↓ tenant ↓ member, so device back steps back one level at a time: member →
  // tenant → rail → close the modal. The modal pushes its own after the first commit of this child,
  // so what is open from the start (a restored tenant, a link's page) joins one commit later.
  const [mounted, setMounted] = useState(false);
  useEffect(() => setMounted(true), []);
  useBackClose(() => backToRail(), mounted && mobileMatches() && entered);
  const leaveScope = useCallback(() => {
    dropLink();
    setScope(null);
    setMember(null);
    // On a phone return to the tenant list in the body; returning to the rail loses which
    // tenant was just left.
    if (mobileMatches()) setEntered(true);
  }, [dropLink]);
  useBackClose(leaveScope, mounted && !!scope);
  useBackClose(closeMember, !!member);

  const loadTenants = useCallback(async () => {
    try {
      const d = await getAdminTenants();
      if (!isOk(d)) {
        setForbidden(true);
        return;
      }
      setTenants(d.tenants || []);
      setIsSuper(!!d.super_admin);
      setWarnings(Array.isArray(d.deployment_warnings) ? d.deployment_warnings : []);
    } catch {
      setForbidden(true);
    }
  }, []);
  useEffect(() => {
    loadTenants();
  }, [loadTenants]);
  useEffect(() => {
    rememberAdminPlace({ root: rootSection, scope, scopeSection });
  }, [rootSection, scope, scopeSection]);
  const scopeTenant = tenants?.find((t) => t.slug === scope) || null;
  // A restored tenant that has since been deleted (or is no longer listed) has nothing to stay
  // inside — back to the root rail. A link that names no tenant takes the first instead.
  const anyTenant = asked?.scope === "tenant" && !asked.slug;
  useEffect(() => {
    if (!tenants || scopeTenant || (!scope && !anyTenant)) return;
    const first = anyTenant ? (tenants[0]?.slug ?? null) : null;
    setScope((cur) => (tenants.some((t) => t.slug === cur) ? cur : first));
    setMember(null);
  }, [tenants, scope, scopeTenant, anyTenant]);
  useEffect(() => {
    // super_admin only, so a tenant_admin simply never sees the tab (the endpoint 403s
    // and this stays false).
    getEc2Pool()
      .then((d) => setPool(isOk(d) ? d.runtime === "ecs-ec2" : "unread"))
      .catch(() => setPool("unread"));
    getEngines()
      .then((d) => setEnginesPanel(isOk(d) ? Array.isArray(d.engines) : "unread"))
      .catch(() => setEnginesPanel("unread"));
  }, []);

  const noTenant = !!tenants && asked?.scope === "tenant" && !!asked.slug && !tenants.some((t) => t.slug === asked.slug);
  const costOffer: PageOffer = costProfile?.unread ? "unread" : (costProfile?.available ?? null);
  const conditional: Record<string, PageOffer> = { pool, engines: enginesPanel, "engine-tokens": enginesPanel, cost: costOffer };
  const pageOffer = scope ? (scopeTenant ? true : null) : (conditional[rootSection] ?? (rootSection in conditional ? null : true));
  const offer = tenants && isSuper ? pageOffer : null;
  const linkMiss = useOrgItemLink(
    asked,
    contentRef,
    scope ? `tenant.${scopeSection}` : `deployment.${rootSection}`,
    offer,
    isSuper,
    !!member,
  );
  // For a link to a page that is not here, the page stays empty under the reason.
  const held = !!asked && (noTenant || (!scope && offer !== true));

  if (byLink && tenants && !isSuper) return <p className="muted pad">{tr("admin.forbidden")}</p>;
  if (forbidden) return <p className="muted pad">{tr("admin.forbidden")}</p>;
  if (tenants === null) return <p className="muted pad">{tr("common.loading")}</p>;

  const cost = !!costProfile?.available;
  const groups = scope ? tenantScopeGroups({ cost }) : rootGroups({ pool: hasPool, cost, engines: hasEngines, isSuper });
  // A remembered item this rail does not offer (a conditional item whose probe says no, or a key
  // from an older build) shows the level's entrance instead. The stored value is left alone, so
  // an item whose probe is still in flight comes back once it answers.
  const offered = (key: string) => groups.some((g) => g.items.some(([k]) => k === key));
  const shownScopeSection = offered(scopeSection) ? scopeSection : "limits";
  const shownRootSection = offered(rootSection) || held ? rootSection : "tenants";
  const section = scope ? shownScopeSection : shownRootSection;
  const currentLabel = tr(
    (groups.flatMap((g) => g.items).find(([k]) => k === section)?.[1] ??
      "admin.title") as Parameters<typeof tr>[0],
  );

  const openTenant = (slug: string, at = "limits") => {
    dropLink();
    setScope(slug);
    setScopeSection(at);
    setMember(null);
    // Phone: opening a tenant shows that tenant's rail, since a section is picked next.
    if (mobileMatches()) setEntered(false);
  };

  const pick = (key: string) => {
    dropLink();
    if (scope) setScopeSection(key);
    else setRootSection(key);
    setMember(null);
    setEntered(true);
  };

  // A link to an item every member has on a page of their own is still waiting for this choice.
  const openMember = (m: Member) => {
    if (asked && !orgItemOf(asked.id)?.ofMember) dropLink();
    setMember(m);
  };

  const body = () => {
    if (held) return null;
    if (scope) {
      return (
        <TenantScopeBody
          slug={scope}
          tenant={scopeTenant}
          section={shownScopeSection}
          isSuper={isSuper}
          hasPool={hasPool}
          member={member}
          onOpenMember={openMember}
          onCloseMember={closeMember}
          onChanged={loadTenants}
          // Once the tenant is gone there is nothing to stay inside — return to the list
          // and reload.
          onDeleted={() => {
            leaveScope();
            loadTenants();
          }}
        />
      );
    }
    if (shownRootSection === "register") return <SignInMethodRegister />;
    if (shownRootSection === "egress") return <EgressView />;
    if (shownRootSection === "mcp-trusted") return <McpTrustedHostsView />;
    if (shownRootSection === "tts") return <TtsAdminView />;
    if (shownRootSection === "brand") return <BrandAdminView />;
    if (shownRootSection === "dev-idp") return <DevIdpAdminView />;
    if (shownRootSection === "release-notice") return <ReleaseNoticeAdminView />;
    // A tenant's row opens Admin › Tenants › [tenant] › Model access, where its cap and grant are
    // edited (ADR 0138 D16, note of 2026-11-17).
    if (shownRootSection === "model-access" && isSuper)
      return <AdminModelAccessView tenants={tenants} onOpenTenant={(slug) => openTenant(slug, "model-access")} />;
    if (shownRootSection === "engines" && hasEngines) return <EnginesAdminView />;
    if (shownRootSection === "engine-tokens" && hasEngines) return <EngineTokensAdminView />;
    if (shownRootSection === "pool" && hasPool) return <PoolView />;
    if (shownRootSection === "sessions") return <AllSessionsView tenants={tenants} isSuper={isSuper} />;
    if (shownRootSection === "usage") return <UsageView tenants={tenants} isSuper={isSuper} />;
    if (shownRootSection === "cost" && cost) return <CloudCostAdminView tenants={tenants} isSuper={isSuper} />;
    if (shownRootSection === "audit") return <AuditView tenants={tenants} isSuper={isSuper} />;
    if (shownRootSection === "mcp") return <McpAdminView tenants={tenants} />;
    return <TenantsList tenants={tenants} isSuper={isSuper} onReload={loadTenants} onOpen={openTenant} />;
  };

  return (
    <div className={"settings-layout" + (entered ? " entered" : "")}>
      <nav className="settings-rail" ref={railRef} aria-label={tr("admin.title")}>
        {/* While a tenant is open the whole rail is replaced by that tenant's sections. The
            heading says where you are (the tenant name); above it is the exit. */}
        {scope && (
          <div className="settings-rail-group admin-scope-head">
            <button type="button" className="admin-rail-back" onClick={leaveScope}>
              <Icon name="arrow-left" /> {tr("admin.all_tenants_back")}
            </button>
            <div className="admin-scope-name">
              <Icon name="organization" /> {scopeTenant?.name || scope}
            </div>
          </div>
        )}
        {groups.map((g) => (
          <div key={g.key} className="settings-rail-group">
            <div className="settings-rail-head">{tr(g.label as Parameters<typeof tr>[0])}</div>
            {g.items.map(([key, label]) => (
              <button
                key={key}
                type="button"
                className={"settings-rail-item" + (section === key ? " settings-rail-item--active" : "")}
                aria-current={section === key ? "page" : undefined}
                onClick={() => pick(key)}
              >
                {tr(label as Parameters<typeof tr>[0])}
              </button>
            ))}
          </div>
        ))}
      </nav>
      <div className="settings-content" ref={contentRef}>
        <div className="settings-crumb">
          <button type="button" className="settings-back" onClick={backToRail}>
            ‹ {scope ? scopeTenant?.name || scope : tr("admin.title")}
          </button>
          <span className="settings-current" aria-current="page">
            {currentLabel}
          </span>
        </div>
        {warnings.includes("plaintext_secrets") && (
          <p className="admin-hint admin-hint--warn" role="alert">
            {tr("admin.deploy_warn_plaintext_secrets")}
          </p>
        )}
        {warnings.includes("plaintext_sealed") && (
          <p className="admin-hint admin-hint--warn" role="alert">
            {tr("admin.deploy_warn_plaintext_sealed")}
          </p>
        )}
        {warnings.includes("auth_dev") && (
          <p className="admin-hint admin-hint--warn" role="alert">
            {tr("admin.deploy_warn_auth_dev")}
          </p>
        )}
        {warnings.includes("efs_backup_missing") && (
          <p className="admin-hint admin-hint--warn" role="alert">
            {tr("admin.deploy_warn_efs_backup_missing")}
          </p>
        )}
        {warnings.includes("mcp_oauth_reg_cap") && (
          <p className="admin-hint admin-hint--warn" role="alert">
            {tr("admin.deploy_warn_mcp_oauth_reg_cap")}
          </p>
        )}
        <SettingsLinkMiss miss={noTenant ? { why: "tenant" } : linkMiss} />
        <div className="admin">
          <SectionBoundary resetKey={`${scope ?? ""}/${section}/${member?.user_key ?? ""}`}>{body()}</SectionBoundary>
        </div>
      </div>
    </div>
  );
}

// --- Egress: allowlist + mode + observations (docs/log/20 M2/M3) -----------------
// Deployment-wide egress control (super_admin). Manages the versioned allowlist
// (approve agent-proposed entries, add/retire), toggles log-only vs enforce, and
// shows destination stats from the forward proxy (would-allow / would-block).
