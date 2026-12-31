// useTenantPages — the pages of one tenant in the settings screen: which tenant and page are shown,
// and what the screen draws of them. The rail order and the pages themselves live in tenantScope,
// shared with the Admin dialog, so the same tenant seen from another entry point does not get
// another information architecture.
//
// Showing a page here grants nothing: the server does. "Approve and enable" for a sign-in method is
// checked against super_admin by the CP's setStatus (ADR0043 decision 30), and the login-rule PUT is
// fixed to withSuperAdmin (decision 19); what the screen shows or hides is only guidance.
import { useCallback, useEffect, useRef, useState, type ReactNode, type RefObject } from "react";
import { useT, type MsgKey } from "../../../lib/i18n/index.ts";
import type { useCostProfile } from "../../cost/CloudCostView.tsx";
import { getAdminTenants } from "../admin/adminApi.ts";
import { isOk } from "../api.ts";
import { orgItemOf } from "../items/link.ts";
import type { Member, Tenant } from "../parts/adminShared.ts";
import { useOrgItemLink, type LinkMiss, type PageOffer } from "../parts/useSettingsItemLink.ts";
import { lastTenantSlug, leaveSettingsPage, rememberTenantSection, rememberTenantSlug, useSettingsUI, type SettingsPlace } from "../store.ts";
import { TENANT_SCOPE_SECTIONS, TenantScopeBody, tenantScopeGroups, type ScopeGroup } from "./tenantScope.tsx";

export interface TenantPages {
  groups: ScopeGroup[];
  /** The page shown, and its name. */
  shown: string;
  label: string;
  place: SettingsPlace;
  /** Names the tenant being edited. For someone who administers several it is also how to change it. */
  name: ReactNode;
  body: ReactNode;
  /** Why what a link asked for is not shown. */
  miss: LinkMiss | null;
  /** Another body than this one stands under another key. */
  bodyKey: string;
  /** Goes to a page of the rail. */
  pick: (section: string) => void;
  /** Whether the page of one member is open, and the way back from it: false = it stays for now. */
  onMember: boolean;
  closeMember: () => boolean;
  /** Forgets what a link asked for. Every way back does, as going on to another page does. */
  dropLink: () => void;
}

/** `active`: the screen shows the tenant's pages. Nothing is read before, and what was read is
 *  forgotten after. `enter` shows the page on a phone, where the rail comes first. */
export function useTenantPages(
  active: boolean,
  costProfile: ReturnType<typeof useCostProfile>,
  content: RefObject<HTMLElement | null>,
  enter: () => void,
): TenantPages {
  const tr = useT();
  const ask = useSettingsUI((s) => s.settingsAsk);
  const tenantSection = useSettingsUI((s) => s.tenantSection);
  const memberTarget = useSettingsUI((s) => s.tenantMemberTarget);
  const slugTarget = useSettingsUI((s) => s.tenantSlugTarget);
  const clearMemberTarget = useSettingsUI((s) => s.clearTenantMemberTarget);
  // A link to an item of tenant settings.
  const link = useSettingsUI((s) => (s.orgItem?.dialog === "tenant" ? s.orgItem : null));
  const askedSlug = memberTarget?.slug || slugTarget?.slug || link?.slug || "";

  const [section, setSection] = useState(TENANT_SCOPE_SECTIONS.includes(tenantSection) ? tenantSection : "signin");
  // The tenant last picked is restored (#1100); load() drops it when it is no longer in the list.
  const [slug, setSlug] = useState(() => askedSlug || lastTenantSlug());
  // Members are two levels, list → detail. Growing the rail by one item per person breaks down in a
  // 40-person department, and the rail would shift the moment someone is added or removed, so the
  // second level is stacked in the body instead.
  const [member, setMember] = useState<Member | null>(null);
  // isSuper is the super_admin field of the same GET /api/admin/tenants response the Admin dialog
  // uses — a separate surface must not mean a separate source (a tenant-only admin gets false and
  // never sees the approve button). tenants is filtered server side: every tenant for a super_admin,
  // otherwise only those where the caller is tenant_admin.
  const [tenants, setTenants] = useState<Tenant[] | null>(null);
  const [isSuper, setIsSuper] = useState(false);
  const [forbidden, setForbidden] = useState(false);

  const isMemberAsked = (m: Member | null) => !!m && !!memberTarget && m.user_key === memberTarget.userKey && slug === memberTarget.slug;

  // Taken while rendering, not in an effect: an effect leaves one commit of the page and tenant shown
  // before, where the same item would be found, scrolled to and flashed.
  const [taken, setTaken] = useState(ask);
  if (ask !== taken) {
    setTaken(ask);
    if (active) {
      if (TENANT_SCOPE_SECTIONS.includes(tenantSection)) setSection(tenantSection);
      if (!isMemberAsked(member)) setMember(null);
      if (askedSlug) setSlug(askedSlug);
      // The one on screen can be one that an earlier link named and that is not theirs.
      else if (tenants) setSlug(ownTenant(tenants, slug));
    }
  }
  if (!active && (tenants || member || forbidden)) {
    setTenants(null);
    setMember(null);
    setForbidden(false);
  }
  // The roster takes the target when it opens the member; one already open leaves no roster to.
  useEffect(() => {
    if (isMemberAsked(member)) clearMemberTarget();
  });

  // The tenant a link or notice names stays the one asked for even when the list turns out not to have
  // it: falling back to another would show the wrong tenant's settings.
  const named = useRef("");
  useEffect(() => {
    named.current = askedSlug;
    // eslint-disable-next-line react-hooks/exhaustive-deps -- a request is taken once; its targets are cleared later
  }, [ask]);
  // Only the newest read counts: one begun before the scope was left would put its older tenants under
  // a form being filled in, which takes the stored values again.
  const reads = useRef(0);
  const load = useCallback(async () => {
    const read = ++reads.current;
    try {
      const d = await getAdminTenants();
      if (read !== reads.current) return;
      if (!isOk(d)) {
        setForbidden(true);
        return;
      }
      const list = d.tenants || [];
      setTenants(list);
      setIsSuper(!!d.super_admin);
      setSlug((cur) => (cur && cur === named.current ? cur : ownTenant(list, cur)));
    } catch {
      if (read === reads.current) setForbidden(true);
    }
  }, []);
  useEffect(() => {
    if (!active) return;
    load();
    return () => {
      reads.current++;
      named.current = "";
    };
  }, [active, load]);

  // The engines page of a tenant with an engine opens the catalogue pane and closes the screen, so
  // coming back to it would close the screen again.
  useEffect(() => {
    if (active && section !== "engines") rememberTenantSection(section);
  }, [active, section]);
  const tenant = tenants?.find((t) => t.slug === slug) || null;
  useEffect(() => {
    if (tenant) rememberTenantSlug(tenant.slug);
  }, [tenant]);
  // A tenant was asked for that is not among those the Control Plane lists for this member.
  const refused = !!tenants && !!slug && !tenant;
  // The runtime declares whether a cloud-cost surface exists. docker / native have no AWS bill, so
  // the item is not shown at all (ADR 0048 decision 9). The engine item exists only for a tenant the
  // operator granted `allow_engine_ingest` (ADR 0072 open question 11).
  const groups = tenantScopeGroups({
    cost: !!costProfile?.available,
    engines: !!tenant?.allow_engine_ingest,
  });
  // A remembered item this tenant's rail does not offer (cost on a deployment without an AWS bill,
  // engines on a tenant without the grant) shows sign-in instead. Only decided once both inputs are
  // known, so a remembered cost item is not swapped out while the profile loads; the stored value is
  // left alone either way.
  const offered = groups.some((g) => g.items.some(([k]) => k === section));
  // For a link the page stays empty instead, under the reason.
  const offer: PageOffer = !tenant
    ? null
    : section === "cost"
      ? costProfile?.unread
        ? "unread"
        : (costProfile?.available ?? null)
      : section === "engines"
        ? tenant.allow_engine_ingest
          ? true
          : "grant"
        : true;
  const held = !!link && !!tenant && offer !== true;
  const shown = offered || !costProfile || !tenant || held ? section : "signin";
  const linkMiss = useOrgItemLink(link, content, `tenant.${shown}`, offer, isSuper, !!member);

  const dropLink = () => {
    if (link) useSettingsUI.getState().clearOrgItem();
  };
  const pickTenant = (to: string) =>
    leaveSettingsPage({ area: "tenant", section: shown, slug: to }, () => {
      dropLink();
      setSlug(to);
      setMember(null); // don't leave the previous tenant's person on another roster
    });
  const openMember = (m: Member) => {
    // The question was asked when the notice that names this member opened the roster.
    if (isMemberAsked(m)) return setMember(m);
    leaveSettingsPage({ area: "tenant", section: "members", slug, userKey: m.user_key }, () => {
      // A link to an item every member has on a page of their own is still waiting for this choice.
      if (link && !orgItemOf(link.id)?.ofMember) dropLink();
      setMember(m);
    });
  };
  const closeMember = () => {
    let closed = false;
    leaveSettingsPage({ area: "tenant", section: shown, slug }, () => {
      closed = true;
      dropLink();
      setMember(null);
    });
    return closed;
  };

  const body = () => {
    if (forbidden) return <p className="muted pad">{tr("tenant.forbidden")}</p>;
    if (tenants === null) return <p className="muted pad">{tr("common.loading")}</p>;
    if (refused || held) return null;
    if (!tenant) return <p className="muted pad">{tr("tenant.none")}</p>;
    return (
      <TenantScopeBody
        slug={tenant.slug}
        tenant={tenant}
        section={shown}
        isSuper={isSuper}
        member={member}
        onOpenMember={openMember}
        onCloseMember={closeMember}
        onMemberGone={() => {
          dropLink();
          setMember(null);
        }}
        onChanged={load}
      />
    );
  };

  // With only one tenant there is nothing to choose, so it is named without a control.
  const name = !tenants?.length ? null : tenants.length > 1 || refused ? (
    <label className="settings-tenant" title={tenant?.name || undefined}>
      <span className="settings-tenant-cap">{tr("tenant.picker")}</span>
      <select className="tenant-picker" value={refused ? "" : slug} onChange={(e) => pickTenant(e.target.value)}>
        {refused && <option value="">{tr("tenant.pick")}</option>}
        {tenants.map((t) => (
          <option key={t.slug} value={t.slug}>
            {t.name || t.slug}
          </option>
        ))}
      </select>
    </label>
  ) : (
    <div className="settings-tenant">
      <span className="settings-tenant-cap">{tr("tenant.picker")}</span>
      <span className="settings-tenant-name">{tenant?.name || slug}</span>
    </div>
  );

  return {
    groups,
    shown,
    label: tr((groups.flatMap((g) => g.items).find(([k]) => k === shown)?.[1] ?? "tenant.title") as MsgKey),
    place: { area: "tenant", section: shown, slug, userKey: member?.user_key },
    name: active ? name : null,
    body: active ? body() : null,
    miss: refused ? { why: "tenant" } : linkMiss,
    bodyKey: `${slug}/${shown}/${member?.user_key ?? ""}`,
    pick: (key) =>
      leaveSettingsPage({ area: "tenant", section: key, slug }, () => {
        dropLink();
        setSection(key);
        setMember(null);
        enter();
      }),
    onMember: !!member,
    closeMember,
    dropLink,
  };
}

/** `slug` when it is one of the member's tenants, else the one last used, else their first. */
const ownTenant = (list: Tenant[], slug: string): string =>
  [slug, lastTenantSlug()].find((s) => list.some((t) => t.slug === s)) ?? list[0]?.slug ?? "";
