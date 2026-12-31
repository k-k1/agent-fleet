// The deployment's own pages (super_admin): the rail order, and what each page draws. A tenant opened
// from the list shows that tenant's pages instead (tenant/tenantScope.tsx), and useAdminPages.tsx
// decides which of the two is shown.
import type { Tenant } from "../parts/adminShared.ts";
import { AllSessionsView, AuditView, UsageView } from "../tenant/tenantOps.tsx";
import { CloudCostAdminView } from "../../cost/CloudCostView.tsx";
import { McpAdminView } from "../mcp/mcpAdmin.tsx";
import { PoolView } from "../tenant/ec2Pool.tsx";
import { SignInMethodRegister } from "../tenant/tenantSignInMethods.tsx";
import type { ScopeGroup } from "../tenant/tenantScope.tsx";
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

/** Which of the pages that only some deployments have are there. */
export interface AdminOffers {
  pool: boolean;
  cost: boolean;
  engines: boolean;
}

export function adminRootGroups(opts: AdminOffers): ScopeGroup[] {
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
        // (control-plane/version_info.go).
        ["release-notice", "admin.mode_release_notice"],
        // The deployment's credential policy (ADR 0138 D16): the ceiling, the deployment rule and
        // the tenant caps.
        ["model-access", "admin.mode_model_access"],
        // Offered where this Control Plane serves the panel, not only where it runs an engine: with
        // zero engines the panel still shows what there is to run (ADR 0072 decision 11), which is
        // what somebody deciding whether to stand 60-engines up needs.
        // "engines" alone here, not a second "engine-models" item beside it: this rail is the
        // OPERATOR's (a granted tenant_admin reaches the catalogue through the tenant's own
        // "engines" item instead, tenantScope.tsx), so the machine screen and the model catalogue
        // are one visit: the catalogue opens as its own pane from a button on the machine's row.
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

/** One of those pages. The caller has established that the member is a super_admin. */
export function AdminRootBody({
  section,
  tenants,
  offers,
  onReload,
  onOpenTenant,
}: {
  section: string;
  tenants: Tenant[];
  offers: AdminOffers;
  onReload: () => void;
  /** Opens a tenant, at one of its pages or at the first. */
  onOpenTenant: (slug: string, section?: string) => void;
}) {
  if (section === "register") return <SignInMethodRegister />;
  if (section === "egress") return <EgressView />;
  if (section === "mcp-trusted") return <McpTrustedHostsView />;
  if (section === "tts") return <TtsAdminView />;
  if (section === "brand") return <BrandAdminView />;
  if (section === "dev-idp") return <DevIdpAdminView />;
  if (section === "release-notice") return <ReleaseNoticeAdminView />;
  // A tenant's row opens that tenant's own Model access, where its cap and grant are edited
  // (ADR 0138 D16, note of 2026-11-17).
  if (section === "model-access") return <AdminModelAccessView tenants={tenants} onOpenTenant={(slug) => onOpenTenant(slug, "model-access")} />;
  if (section === "engines" && offers.engines) return <EnginesAdminView />;
  if (section === "engine-tokens" && offers.engines) return <EngineTokensAdminView />;
  if (section === "pool" && offers.pool) return <PoolView />;
  if (section === "sessions") return <AllSessionsView tenants={tenants} isSuper />;
  if (section === "usage") return <UsageView tenants={tenants} isSuper />;
  if (section === "cost" && offers.cost) return <CloudCostAdminView tenants={tenants} isSuper />;
  if (section === "audit") return <AuditView tenants={tenants} isSuper />;
  if (section === "mcp") return <McpAdminView tenants={tenants} />;
  return <TenantsList tenants={tenants} isSuper onReload={onReload} onOpen={(slug) => onOpenTenant(slug)} />;
}
