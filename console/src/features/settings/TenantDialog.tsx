// TenantDialog — tenant settings, the tenant administrator's surface.
//
// There are three modals: personal settings = yourself, admin = the whole deployment (deployment
// administrator), and this one = the tenants you administer.
//
// Separate surfaces do not grant permission — the server does. "Approve and enable" for a
// sign-in method is checked against super_admin by the CP's setStatus (ADR0043 decision 30), and
// the login-rule PUT is fixed to withSuperAdmin (decision 19); what this screen shows or hides
// is only guidance.
//
// The layout is the same two-pane shell as personal settings (left rail + body) and reuses the
// settings-* CSS as is. Do not redefine those classes: two definitions of the same global class
// are silently merged in @import order. tenant-modal only adds small colour adjustments.
//
// The rail order and body live in tenantScope, shared with the admin modal, so the same tenant
// seen from a different entry point does not get a different information architecture.
import { useCallback, useEffect, useRef, useState } from "react";
import { api } from "../../core/api/client.ts";
import { useT } from "../../lib/i18n/index.ts";
import { lastTenantSlug, rememberTenantSection, rememberTenantSlug, useSettingsUI } from "./store.ts";
import { mobileMatches } from "../../lib/device.ts";
import { useBackClose } from "../../lib/backClose.ts";
import { Modal } from "../../ui/Modal.tsx";
import { useCostProfile } from "../cost/CloudCostView.tsx";
import { TENANT_SCOPE_SECTIONS, TenantScopeBody, tenantScopeGroups } from "./tenant/tenantScope.tsx";
import { SectionBoundary } from "./parts/SectionBoundary.tsx";
import { SettingsLinkMiss } from "./parts/SettingsLinkMiss.tsx";
import { useRevealActiveRailItem } from "./parts/useRevealActiveRailItem.ts";
import { orgItemOf } from "./items/link.ts";
import { useOrgItemLink, type PageOffer } from "./parts/useSettingsItemLink.ts";
import type { Member, Tenant } from "./parts/adminShared.ts";

export function TenantDialog() {
  const tr = useT();
  // The runtime declares whether a cloud-cost surface exists. docker / native have no AWS bill,
  // so the item is not shown at all (ADR 0048 decision 9).
  const costProfile = useCostProfile();
  const closeTenantSettings = useSettingsUI((s) => s.closeTenantSettings);
  const tenantSection = useSettingsUI((s) => s.tenantSection);
  const memberTarget = useSettingsUI((s) => s.tenantMemberTarget);
  const slugTarget = useSettingsUI((s) => s.tenantSlugTarget);
  const [section, setSection] = useState(
    TENANT_SCOPE_SECTIONS.includes(tenantSection) ? tenantSection : "signin",
  );
  // Mobile uses the same drill-down as personal settings: rail → body, back returns to the rail.
  const [entered, setEntered] = useState(false);
  useBackClose(() => backToRail(), mobileMatches() && entered);

  // Skip the rail when openTenantSettings(section) is called while already open (a deep link
  // from another screen). The mount pass is ignored so a phone still starts at the list.
  const mounted = useRef(false);
  useEffect(() => {
    if (!mounted.current) {
      mounted.current = true;
      return;
    }
    if (TENANT_SCOPE_SECTIONS.includes(tenantSection)) {
      setSection(tenantSection);
      setMember(null);
      setEntered(true);
    }
  }, [tenantSection]);

  // isSuper is the super_admin field of the same GET /api/admin/tenants response the admin modal
  // uses — a separate surface must not mean a separate source (a tenant-only admin gets false
  // and never sees the approve button). tenants is filtered server side: every tenant for a
  // super_admin, otherwise only those where the caller is tenant_admin.
  const [tenants, setTenants] = useState<Tenant[] | null>(null);
  const [isSuper, setIsSuper] = useState(false);
  const [forbidden, setForbidden] = useState(false);
  // The tenant last picked here is restored too (#1100); load() drops it for the first tenant
  // when it is no longer in the list.
  const [slug, setSlug] = useState(lastTenantSlug);


  // Members are two levels, list → detail. Growing the rail by one item per person breaks down
  // in a 40-person department, and the rail would shift the moment someone is added or removed,
  // so the second level is stacked here in the body instead.
  const [member, setMember] = useState<Member | null>(null);
  // A notification that links to a member: show that tenant's roster (dropping any member open
  // now, which may be someone else or another tenant's) and, on a phone, step past the rail.
  // MembersPanel then opens the detail once its list has loaded and clears the target.
  useEffect(() => {
    if (!memberTarget) return;
    setSlug(memberTarget.slug);
    setSection("members");
    // Keep the member MembersPanel has just opened for this very target (its effect runs
    // before this one in the same commit); drop any other.
    setMember((cur) => (cur && cur.user_key === memberTarget.userKey && memberTarget.slug === slug ? cur : null));
    setEntered(true);
    // eslint-disable-next-line react-hooks/exhaustive-deps -- reacts to a new target only
  }, [memberTarget]);
  // A notification that links to a tenant's section (no member): show that tenant in that section,
  // and step past the rail on a phone. The section is set here too, for a dialog already showing it
  // for another tenant, where the section effect above does not run.
  useEffect(() => {
    if (!slugTarget) return;
    setSlug(slugTarget.slug);
    if (TENANT_SCOPE_SECTIONS.includes(tenantSection)) setSection(tenantSection);
    setMember(null);
    setEntered(true);
    // eslint-disable-next-line react-hooks/exhaustive-deps -- reacts to a new target only
  }, [slugTarget]);
  // A link to an item of tenant settings. The tenant it names stays the one asked for even when the
  // list turns out not to have it: falling back to another would show the wrong tenant's settings.
  const asked = useSettingsUI((s) => (s.orgItem?.dialog === "tenant" ? s.orgItem : null));
  const dropLink = () => {
    if (asked) useSettingsUI.getState().clearOrgItem();
  };
  // Every way back drops what a link asked for, as going on to another page does.
  function closeMember() {
    dropLink();
    setMember(null);
  }
  function backToRail() {
    dropLink();
    setEntered(false);
  }
  const named = useRef("");
  useEffect(() => {
    if (asked) named.current = asked.slug;
  }, [asked]);
  // Taken while rendering, not in an effect: an effect leaves one commit of the page and tenant
  // shown before, where the same item would be found, scrolled to and flashed.
  const [taken, setTaken] = useState<typeof asked>(null);
  if (asked && asked !== taken) {
    setTaken(asked);
    if (asked.section) setSection(asked.section);
    setMember(null);
    setEntered(true);
    if (asked.slug) setSlug(asked.slug);
    // The one on screen can be one that an earlier link named and that is not theirs.
    else if (tenants) setSlug((cur) => [cur, lastTenantSlug()].find((s) => tenants.some((t) => t.slug === s)) ?? tenants[0]?.slug ?? "");
  }
  const contentRef = useRef<HTMLDivElement>(null);
  const railRef = useRevealActiveRailItem();
  // Device back closes the detail first rather than the whole modal: this layer is pushed after
  // the rail's, so it is popped first.
  useBackClose(closeMember, !!member);

  const load = useCallback(async () => {
    try {
      const d = await api("api/admin/tenants");
      if (d && d.error) {
        setForbidden(true);
        return;
      }
      const list: Tenant[] = d.tenants || [];
      setTenants(list);
      setIsSuper(!!d.super_admin);
      setSlug((cur) => (cur && (cur === named.current || list.some((t) => t.slug === cur)) ? cur : list[0]?.slug || ""));
    } catch {
      setForbidden(true);
    }
  }, []);
  useEffect(() => {
    load();
  }, [load]);

  // Remember where this modal was left, like personal settings: openTenantSettings() without a
  // section restores it on the next open (#1100).
  useEffect(() => {
    rememberTenantSection(section);
  }, [section]);
  const tenant = tenants?.find((t) => t.slug === slug) || null;
  useEffect(() => {
    if (tenant) rememberTenantSlug(tenant.slug);
  }, [tenant]);
  // A tenant was asked for that is not among those the Control Plane lists for this member.
  const refused = !!tenants && !!slug && !tenant;
  // The engine item exists only for a tenant the operator granted `allow_engine_ingest`
  // (ADR 0072 open question 11). The flag rides on the tenant row this modal already has, so
  // this costs no extra request — and it is per tenant, which is what the grant is.
  const groups = tenantScopeGroups({
    cost: !!costProfile?.available,
    engines: !!tenant?.allow_engine_ingest,
  });
  // A remembered item this tenant's rail does not offer (cost on a deployment without an AWS
  // bill, engines on a tenant without the grant) shows sign-in instead. Only decided once both
  // inputs are known, so a remembered cost item is not swapped out while the profile loads; the
  // stored value is left alone either way.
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
  const held = !!asked && !!tenant && offer !== true;
  const shown = offered || !costProfile || !tenant || held ? section : "signin";
  const linkMiss = useOrgItemLink(asked, contentRef, `tenant.${shown}`, offer, isSuper, !!member);
  const currentLabel = tr(
    (groups.flatMap((g) => g.items).find(([k]) => k === shown)?.[1] ??
      "tenant.title") as Parameters<typeof tr>[0],
  );

  // A link to an item every member has on a page of their own is still waiting for this choice.
  const openMember = (m: Member) => {
    if (asked && !orgItemOf(asked.id)?.ofMember) dropLink();
    setMember(m);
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
        onChanged={load}
      />
    );
  };

  return (
    <Modal title={tr("tenant.title")} onClose={closeTenantSettings} className="settings-modal ui-bare-btns ui-bare-btns--settings tenant-modal">
      <div className="ui-modal-body settings-modal-body">
        <div className={"settings-layout" + (entered ? " entered" : "")}>
          <nav className="settings-rail" ref={railRef} aria-label={tr("tenant.title")}>
            {/* A switcher for people who administer several tenants. With only one there is
                nothing to choose, so it is not rendered — as in personal settings, no controls
                that do nothing. */}
            {(tenants?.length || 0) > (refused ? 0 : 1) && (
              <div className="settings-rail-group">
                <div className="settings-rail-head">{tr("tenant.picker")}</div>
                <select
                  className="tenant-picker"
                  value={refused ? "" : slug}
                  onChange={(e) => {
                    dropLink();
                    setSlug(e.target.value);
                    setMember(null); // don't leave the previous tenant's person on another roster
                  }}
                  aria-label={tr("tenant.picker")}
                >
                  {refused && <option value="">{tr("tenant.pick")}</option>}
                  {tenants?.map((t) => (
                    <option key={t.slug} value={t.slug}>
                      {t.name || t.slug}
                    </option>
                  ))}
                </select>
              </div>
            )}
            {groups.map((g) => (
              <div key={g.key} className="settings-rail-group">
                <div className="settings-rail-head">{tr(g.label as Parameters<typeof tr>[0])}</div>
                {g.items.map(([key, label]) => (
                  <button
                    key={key}
                    type="button"
                    className={"settings-rail-item" + (shown === key ? " settings-rail-item--active" : "")}
                    aria-current={shown === key ? "page" : undefined}
                    onClick={() => {
                      dropLink();
                      setSection(key);
                      setMember(null);
                      setEntered(true);
                    }}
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
                ‹ {tr("tenant.back")}
              </button>
              <span className="settings-current" aria-current="page">
                {currentLabel}
              </span>
            </div>
            <SettingsLinkMiss miss={refused ? { why: "tenant" } : linkMiss} />
            <SectionBoundary resetKey={`${slug}/${shown}/${member?.user_key ?? ""}`}>{body()}</SectionBoundary>
          </div>
        </div>
      </div>
    </Modal>
  );
}
