// Asks what orgGates.ts goes by: the member's role, and what the deployment has, with the GETs of the
// pages themselves and only for an administrator.
import { useEffect, useState } from "react";
import { useTenantStore } from "../../../core/store/tenant.ts";
import { getAdminTenants, getEc2Pool, getEngines } from "../admin/adminApi.ts";
import { isOk } from "../api.ts";
import { isOff } from "../tenant/providedRoutes.ts";
import { getProvided, getTenantBoost, getTenantMachine, getTenantMcpOAuth, getTenantSsh } from "../tenant/tenantApi.ts";
import type { OrgFacts, OrgOfferedBy } from "./orgGates.ts";

/** Asks each fact once; `note` gets the ones that answered. */
export function loadOrgFacts(superAdmin: boolean, note: (f: OrgFacts) => void): void {
  const ignore = () => {};
  if (superAdmin) {
    getEc2Pool().then((d) => isOk(d) && note({ pool: d.runtime === "ecs-ec2" }), ignore);
    getEngines().then((d) => isOk(d) && note({ engines: Array.isArray(d.engines) }), ignore);
  }
  getAdminTenants().then((d) => {
    if (!isOk(d) || !Array.isArray(d.tenants)) return;
    note({ tenant: d.tenants.length > 0, ingest: d.tenants.filter((t) => t.allow_engine_ingest).map((t) => t.slug) });
    // What is taken from these is the same for every tenant of a deployment, but only a tenant's page
    // tells it. The machine classes are not: each tenant is allowed its own. With several tenants,
    // none for one of them is no "no", and the page of a tenant without any says that it has none.
    const only = d.tenants.length === 1;
    const slug = d.tenants[0]?.slug;
    if (!slug) return;
    getTenantMachine(slug).then((m) => isOk(m) && note({ machine: !!m.editable && (!only || !!m.classes?.length) }), ignore);
    getTenantBoost(slug).then((b) => isOk(b) && note({ boost: !!b.editable }), ignore);
    getTenantSsh(slug).then((s) => isOk(s) && note({ ssh: !!s.served }), ignore);
    getTenantMcpOAuth(slug).then((m) => isOk(m) && note({ mcpOAuth: !!m.served }), ignore);
    getProvided(`api/admin/tenants/${encodeURIComponent(slug)}/provided-routes/deployment`).then((p) => p && note({ provided: !isOff(p) }), ignore);
  }, ignore);
}

/** `wanted` turns true when the search is first used; a member who administers nothing asks nothing. */
export function useOrgOffered(wanted: boolean, cost: boolean | undefined, push: boolean | undefined): OrgOfferedBy {
  const [facts, setFacts] = useState<OrgFacts>({});
  const identity = useTenantStore((s) => `${s.tenant}|${s.identityRev}`);
  const superAdmin = useTenantStore((s) => s.superAdmin);
  const tenantAdmin = useTenantStore((s) => s.tenants.some((t) => t.role === "tenant_admin"));
  const asks = wanted && (superAdmin || tenantAdmin);
  useEffect(() => {
    if (!asks) return;
    let live = true;
    setFacts({});
    loadOrgFacts(superAdmin, (f) => live && setFacts((cur) => ({ ...cur, ...f })));
    return () => {
      live = false;
    };
  }, [asks, superAdmin, identity]);
  return { facts: { ...facts, push }, superAdmin, tenantAdmin, cost };
}
