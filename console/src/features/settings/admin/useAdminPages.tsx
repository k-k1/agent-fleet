// useAdminPages — the pages of the deployment in the settings screen (super_admin): which one is
// shown, and what the screen draws of it.
//
// The rail has two levels:
//   root   … tenant list / sign-in registry, deployment-wide (egress, TTS, slots), and
//            cross-cutting views (sessions, uptime, cost, audit, MCP distribution)
//   tenant … opening a tenant from the list swaps the whole rail for that tenant's pages, in the same
//            order as the Tenant scope. Members drill one more level inside the body.
//
// Showing a page here grants nothing: the Control Plane answers super_admin only.
import { useCallback, useEffect, useRef, useState, type RefObject } from "react";
import { useT, type MsgKey } from "../../../lib/i18n/index.ts";
import { Icon } from "../../../ui/Icon.tsx";
import type { useCostProfile } from "../../cost/CloudCostView.tsx";
import { isOk } from "../api.ts";
import { orgItemOf } from "../items/link.ts";
import type { Member, Tenant } from "../parts/adminShared.ts";
import type { OrgPages } from "../parts/orgPages.ts";
import { useOrgItemLink, type PageOffer } from "../parts/useSettingsItemLink.ts";
import { lastAdminPlace, lastTenantSlug, leaveSettingsPage, rememberAdminPlace, useSettingsUI, type SettingsPlace } from "../store.ts";
import { TenantScopeBody, tenantScopeGroups } from "../tenant/tenantScope.tsx";
import { getAdminTenants, getEc2Pool, getEngines } from "./adminApi.ts";
import { AdminRootBody, adminRootGroups } from "./adminPages.tsx";

/** Deployment-level problems only the operator can fix (CP environment), by the code the Control Plane
 *  sends. */
const WARNINGS: [string, MsgKey][] = [
  ["plaintext_secrets", "admin.deploy_warn_plaintext_secrets"],
  ["plaintext_sealed", "admin.deploy_warn_plaintext_sealed"],
  ["auth_dev", "admin.deploy_warn_auth_dev"],
  ["efs_backup_missing", "admin.deploy_warn_efs_backup_missing"],
  ["mcp_oauth_reg_cap", "admin.deploy_warn_mcp_oauth_reg_cap"],
];

export interface AdminPages extends OrgPages {
  /** Whether a tenant is open, and the way back to the list: false = it stays for now. */
  inTenant: boolean;
  leaveTenant: () => boolean;
}

/** `active`: the screen shows the deployment's pages. Nothing is read before, and what was read is
 *  forgotten after. On a phone, `enter` shows the page and `toPages` the rail; `toPages` also ends a
 *  search, whose results stand where the pages do. */
export function useAdminPages(
  active: boolean,
  costProfile: ReturnType<typeof useCostProfile>,
  content: RefObject<HTMLElement | null>,
  { enter, toPages }: { enter: () => void; toPages: () => void },
): AdminPages {
  const tr = useT();
  const [tenants, setTenants] = useState<Tenant[] | null>(null);
  const [isSuper, setIsSuper] = useState(false);
  const [failed, setFailed] = useState(false);
  const [warnings, setWarnings] = useState<string[]>([]);
  // Whether this deployment has a slot pool; the endpoint answers {"runtime":"other"} everywhere else.
  // "unread" and null (not answered yet) matter to a link alone; the rail offers it on true.
  const [pool, setPool] = useState<PageOffer>(null);
  // Whether this Control Plane serves the engines panel, not whether it runs an engine: an answer
  // carrying an `engines` array says so, empty or not. Never the absence of an error: an older one
  // answers 404, and there the panel would be an empty room.
  const [enginesPanel, setEnginesPanel] = useState<PageOffer>(null);

  // scope = the slug of the open tenant (null = root). section is the rail position, remembered
  // separately for root and tenant so closing a tenant just returns to the list. All three are
  // restored from where they were last left (#1100); the member level is not.
  const [scope, setScope] = useState<string | null>(() => lastAdminPlace().scope);
  const [rootSection, setRootSection] = useState(() => lastAdminPlace().root);
  const [scopeSection, setScopeSection] = useState(() => lastAdminPlace().scopeSection);
  const [member, setMember] = useState<Member | null>(null);

  // A link to an item of the deployment, or of a tenant that only its administrator is shown.
  const link = useSettingsUI((s) => (s.orgItem?.area === "deployment" ? s.orgItem : null));
  // Taken while rendering, not in an effect: an effect leaves one commit of the page and tenant
  // shown before, where the same item would be found, scrolled to and flashed.
  const ask = useSettingsUI((s) => s.settingsAsk);
  const [taken, setTaken] = useState<number | null>(null);
  if (ask !== taken) {
    setTaken(ask);
    if (active) setMember(null);
    if (link?.scope === "deployment") {
      setScope(null);
      if (link.section) setRootSection(link.section);
    } else if (link) {
      if (link.section) setScopeSection(link.section);
      // The tenant last used here comes before the one last used in the Tenant scope.
      setScope((cur) => link.slug || cur || lastTenantSlug() || null);
    }
  }
  // What is offered is asked again on the next visit. An answer left from this one would show a page
  // there that the new answer can take away.
  if (!active && (tenants || member || failed || pool !== null || enginesPanel !== null)) {
    setTenants(null);
    setMember(null);
    setFailed(false);
    setPool(null);
    setEnginesPanel(null);
  }

  // Only the newest read counts: one begun before the scope was left would put its older tenants under
  // a form being filled in, which takes the stored values again.
  const reads = useRef(0);
  const load = useCallback(async () => {
    const read = ++reads.current;
    try {
      const d = await getAdminTenants();
      if (read !== reads.current) return;
      if (!isOk(d)) {
        setFailed(true);
        return;
      }
      setTenants(d.tenants || []);
      setIsSuper(!!d.super_admin);
      setWarnings(Array.isArray(d.deployment_warnings) ? d.deployment_warnings : []);
    } catch {
      if (read === reads.current) setFailed(true);
    }
  }, []);
  useEffect(() => {
    if (!active) return;
    let gone = false;
    load();
    getEc2Pool()
      .then((d) => !gone && setPool(isOk(d) ? d.runtime === "ecs-ec2" : "unread"))
      .catch(() => !gone && setPool("unread"));
    getEngines()
      .then((d) => !gone && setEnginesPanel(isOk(d) ? Array.isArray(d.engines) : "unread"))
      .catch(() => !gone && setEnginesPanel("unread"));
    return () => {
      gone = true;
      reads.current++;
    };
  }, [active, load]);
  useEffect(() => {
    if (active) rememberAdminPlace({ root: rootSection, scope, scopeSection });
  }, [active, rootSection, scope, scopeSection]);

  const tenant = tenants?.find((t) => t.slug === scope) || null;
  // A restored tenant that has since been deleted (or is no longer listed) has nothing to stay
  // inside — back to the root rail. A link that names no tenant takes the first instead.
  const anyTenant = link?.scope === "tenant" && !link.slug;
  useEffect(() => {
    if (!tenants || tenant || (!scope && !anyTenant)) return;
    const first = anyTenant ? (tenants[0]?.slug ?? null) : null;
    setScope((cur) => (tenants.some((t) => t.slug === cur) ? cur : first));
    setMember(null);
  }, [tenants, scope, tenant, anyTenant]);

  // The account menu and the bar of scopes offer these pages to a deployment administrator only; a
  // link is open to anyone.
  const forbidden = failed || (!!tenants && !isSuper);
  const noTenant = !!tenants && link?.scope === "tenant" && !!link.slug && !tenants.some((t) => t.slug === link.slug);
  const costOffer: PageOffer = costProfile?.unread ? "unread" : (costProfile?.available ?? null);
  const conditional: Record<string, PageOffer> = { pool, engines: enginesPanel, "engine-tokens": enginesPanel, cost: costOffer };
  const pageOffer = scope ? (tenant ? true : null) : rootSection in conditional ? conditional[rootSection] : true;
  const offer = tenants && isSuper ? pageOffer : null;
  const linkMiss = useOrgItemLink(link, content, scope ? `tenant.${scopeSection}` : `deployment.${rootSection}`, offer, isSuper, !!member);
  // For a link to a page that is not here, the page stays empty under the reason.
  const held = !!link && (noTenant || (!scope && offer !== true));

  const offers = { pool: pool === true, cost: !!costProfile?.available, engines: enginesPanel === true };
  const groups = forbidden ? [] : scope ? tenantScopeGroups({ cost: offers.cost }) : adminRootGroups(offers);
  // A remembered item this rail does not offer (a conditional item whose probe says no, or a key
  // from an older build) shows the level's entrance instead; the stored value is left alone. While its
  // probe is in flight neither page shows: the late answer would take the entrance away together with
  // what was typed there, and nobody would be asked.
  const wanted = scope ? scopeSection : rootSection;
  const pending = !forbidden && (scope ? wanted === "cost" && costOffer === null : pageOffer === null);
  const offered = groups.some((g) => g.items.some(([k]) => k === wanted));
  const shown = offered || held || pending ? wanted : scope ? "limits" : "tenants";
  const at = (section: string, slug: string | null = scope, userKey?: string): SettingsPlace => ({ area: "deployment", section, slug, userKey });

  const dropLink = () => {
    if (link) useSettingsUI.getState().clearOrgItem();
  };
  const openTenant = (slug: string, section = "limits") =>
    leaveSettingsPage(at(section, slug), () => {
      dropLink();
      setScope(slug);
      setScopeSection(section);
      setMember(null);
      // A phone shows that tenant's rail, since a page is picked next.
      toPages();
    });
  const outOfTenant = () => {
    dropLink();
    setScope(null);
    setMember(null);
    // A phone returns to the tenant list in the body: the rail would lose which tenant was just left.
    enter();
  };
  const leaveTenant = () => {
    let left = false;
    leaveSettingsPage(at(rootSection, null), () => {
      left = true;
      outOfTenant();
    });
    return left;
  };
  const openMember = (m: Member) =>
    leaveSettingsPage(at("members", scope, m.user_key), () => {
      // A link to an item every member has on a page of their own is still waiting for this choice.
      if (link && !orgItemOf(link.id)?.ofMember) dropLink();
      setMember(m);
    });
  const memberGone = () => {
    dropLink();
    setMember(null);
  };
  const closeMember = () => {
    let closed = false;
    leaveSettingsPage(at(shown), () => {
      closed = true;
      memberGone();
    });
    return closed;
  };

  const body = () => {
    if (forbidden) return <p className="muted pad">{tr("admin.forbidden")}</p>;
    if (tenants === null) return <p className="muted pad">{tr("common.loading")}</p>;
    if (held) return null;
    if (pending) return <p className="muted pad">{tr("common.loading")}</p>;
    if (!scope) return <AdminRootBody section={shown} tenants={tenants} offers={offers} onReload={load} onOpenTenant={openTenant} />;
    return (
      <TenantScopeBody
        slug={scope}
        tenant={tenant}
        section={shown}
        isSuper={isSuper}
        hasPool={offers.pool}
        member={member}
        onOpenMember={openMember}
        onCloseMember={closeMember}
        onMemberGone={memberGone}
        onChanged={load}
        // Once the tenant is gone there is nothing to stay inside — return to the list and reload.
        onDeleted={() => {
          outOfTenant();
          load();
        }}
      />
    );
  };

  const name =
    active && scope && !forbidden ? (
      <div className="settings-tenant">
        <span className="settings-tenant-cap">{tr("tenant.picker")}</span>
        <span className="settings-tenant-name">{tenant?.name || scope}</span>
      </div>
    ) : null;

  return {
    railHead:
      scope && !forbidden ? (
        <div className="settings-rail-group">
          <button type="button" className="admin-rail-back" onClick={leaveTenant}>
            <Icon name="arrow-left" /> {tr("admin.all_tenants_back")}
          </button>
        </div>
      ) : null,
    groups,
    pagesOf: scope ? "tenant" : "deployment",
    shown,
    label: tr((groups.flatMap((g) => g.items).find(([k]) => k === shown)?.[1] ?? "admin.title") as MsgKey),
    place: at(shown, scope, member?.user_key),
    name,
    // Said on every page rather than one of them: a deployment storing credentials in plaintext is not
    // something an administrator should have to go looking for (#1080).
    notice: forbidden || !tenants
      ? null
      : WARNINGS.filter(([code]) => warnings.includes(code)).map(([code, text]) => (
          <p key={code} className="admin-hint admin-hint--warn" role="alert">
            {tr(text)}
          </p>
        )),
    body: active ? <div className="admin">{body()}</div> : null,
    miss: noTenant && !forbidden ? { why: "tenant" } : forbidden ? null : linkMiss,
    bodyKey: `${scope ?? ""}/${shown}/${member?.user_key ?? ""}`,
    pick: (key) =>
      leaveSettingsPage(at(key), () => {
        dropLink();
        if (scope) setScopeSection(key);
        else setRootSection(key);
        setMember(null);
        enter();
      }),
    onMember: active && !!member,
    closeMember,
    inTenant: active && !!scope,
    leaveTenant,
    dropLink,
  };
}
