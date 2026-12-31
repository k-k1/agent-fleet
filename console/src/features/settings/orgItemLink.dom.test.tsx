// A link to one item of tenant settings or Admin (ADR 0162 decision 2), where it really opens: which
// tenant it opens, what it says when the item or the tenant is not there, and that none of it writes.
import { readFileSync } from "node:fs";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

vi.setConfig({ testTimeout: 20_000 });

const reads: string[] = [];
const writes: string[] = [];
let answers: (path: string) => unknown = () => ({});
const call = (path: string, method = "GET") => {
  (method === "GET" ? reads : writes).push(method === "GET" ? path : `${method} ${path}`);
  return Promise.resolve(answers(path));
};
vi.mock("../../core/api/client.ts", async (importActual) => {
  const response = (path: string, method?: string) => call(path, method).then((d) => new Response(JSON.stringify(d)));
  return {
    ...(await importActual<typeof import("../../core/api/client.ts")>()),
    api: (path: string, init?: { method?: string }) => call(path, init?.method),
    apiJSON: (path: string, method: string) => call(path, method),
    apiJSONStatus: (path: string, method: string) => call(path, method),
    raw: (path: string, init?: { method?: string }) => response(path, init?.method),
    rawJSON: (path: string, method: string) => response(path, method),
  };
});
// The device's back without the history: jsdom answers history.back() on timers of its own, which
// the fake ones here do not move. backClose has its own tests.
const backLayers: (() => unknown)[] = [];
vi.mock("../../lib/backClose.ts", async (importActual) => {
  const { useEffect, useRef } = await import("react");
  return {
    ...(await importActual<typeof import("../../lib/backClose.ts")>()),
    useBackClose(onClose: (() => unknown) | undefined, active = true) {
      const cb = useRef(onClose);
      cb.current = onClose;
      const on = active && !!onClose;
      useEffect(() => {
        if (!on) return;
        const layer = () => cb.current?.();
        backLayers.push(layer);
        return () => void backLayers.splice(backLayers.indexOf(layer), 1);
      }, [on]);
    },
  };
});
vi.mock("../../ui/ToastProvider.tsx", () => ({ useToast: () => () => {} }));
vi.mock("../../ui/ConfirmProvider.tsx", () => ({ useConfirm: () => async () => false }));

const { SettingsScreen } = await import("./SettingsScreen.tsx");
const { AdminDialog } = await import("./AdminDialog.tsx");
const { useSettingsUI, lastTenantSlug, lastAdminPlace, rememberAdminPlace, rememberTenantSlug } = await import("./store.ts");
const { openSettingsItem } = await import("./items/link.ts");
const { TENANT_ITEMS, TENANT_SECTIONS } = await import("./items/tenant.ts");
const { DEPLOYMENT_ITEMS, DEPLOYMENT_SECTIONS } = await import("./items/deployment.ts");
const { resetProvidedRev } = await import("./tenant/providedRevision.ts");
const { t } = await import("../../lib/i18n/index.ts");

const shots = (name: string) => JSON.parse(readFileSync(`scripts/shots/model-access/${name}.json`, "utf8"));
const POLICY = shots("policy-open");
const tenantRow = (slug: string) => ({ session_idle_timeout: `idle-${slug}`, auto_join_domains: `${slug}.example.com`, slug, name: `Name of ${slug}`, users: 1, running: 0, allow_engine_ingest: slug === "sales" });
const PROVIDED = {
  granted: true, ceiling_micro: null, members_only: false, member_default_micro: 0, month: "2026-12", spent_micro: 0, reserved_micro: 0,
  members: [{ membership_id: "M1", user_key: "alice", email: "a@example.com", granted: true, budget_micro: null, effective_micro: 0, spent_micro: 0, reserved_micro: 0 }],
  reservations: [], floor_micro: 0,
};
const SOURCE = {
  id: "S1", binding: "S1#fp1", name: "deployment", role_arn: "arn:aws:iam::000000000000:role/route", region: "us-east-1", models: ["m"],
  fingerprint: "fp1", policy_version: 1, active: true, updated_at: "2026-11-16T10:00:00Z",
};

let slugs: string[];
let isSuper: boolean;
const standard = (path: string): unknown => {
  if (path === "api/admin/tenants") return { tenants: slugs.map(tenantRow), super_admin: isSuper };
  if (path === "api/admin/ec2-pool") return { runtime: "ecs-ec2", slots: [], homes: [] };
  if (path === "api/admin/engines") return { engines: [] };
  if (path === "api/cost/profile") return { runtime: "ecs", available: true, verified: true };
  if (path === "api/admin/route-policy") return POLICY.deployment;
  if (path === "api/admin/provided-routes/deployment") return { source: SOURCE };
  if (path.endsWith("/provided-routes/deployment")) return PROVIDED;
  if (path.endsWith("/route-policy")) return POLICY["tenant/acme"];
  if (path.endsWith("/members")) return { members: [{ membership_id: "M1", user_key: `alice-${path.split("/")[3]}`, email: "a@example.com", role: "member", status: "active" }] };
  if (path.endsWith("/idp")) return { providers: [] };
  if (path === "api/admin/brand") return { color: "", label: "", hex: "", name: "", presets: [], max_label: 12 };
  if (path === "api/admin/mcp-oauth/trusted-hosts") return { hosts: [], source: "default", fallback: [], fallback_source: "default", served: true };
  if (path.endsWith("/member-defaults")) return { defaults: { agent: "claude", launch: {}, repos: [], ops: {} } };
  if (path.endsWith("/network")) return { allowed: "", served: true };
  return {};
};

function Dialogs() {
  const settings = useSettingsUI((s) => s.settingsOpen);
  const run = useSettingsUI((s) => s.settingsRun);
  const admin = useSettingsUI((s) => s.adminOpen);
  return (
    <>
      {admin && <AdminDialog />}
      {settings && <SettingsScreen key={run} />}
    </>
  );
}

let root: Root | null = null;
let host: HTMLDivElement;
const scrolled: string[] = [];
/** The tenant or member on screen at each scroll. */
const scrolledIn: string[] = [];
/** What the page held at each scroll: its text and the values of its fields. */
const scrolledOver: string[] = [];
const settle = (ms = 50) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
async function open(id: string, tenant?: string) {
  act(() => openSettingsItem(id, tenant));
  if (!root) {
    root = createRoot(host);
    await act(async () => root!.render(<Dialogs />));
  }
  await settle();
}
const q = <E extends HTMLElement = HTMLElement>(sel: string) => document.querySelector<E>(sel);
const flashed = () => [...document.querySelectorAll<HTMLElement>(".settings-item-flash, .p-card-flash")].map((e) => e.dataset.settingsItem);
const miss = () => q(".settings-link-miss")?.textContent ?? "";
const page = () => q('.settings-rail-item--active')?.textContent;
const picker = () => q<HTMLSelectElement>(".tenant-picker");
/** The tenants whose own answers were read. */
const touched = () => [...new Set(reads.map((p) => /^api\/admin\/tenants\/([^/]+)/.exec(p)?.[1]).filter(Boolean))];
const railItem = (label: string) => [...document.querySelectorAll<HTMLElement>(".settings-rail-item")].find((b) => b.textContent === label)!;
const pickTenant = (slug: string) =>
  act(async () => {
    const el = picker()!;
    el.value = slug;
    el.dispatchEvent(new Event("change", { bubbles: true }));
  });

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  vi.useFakeTimers();
  localStorage.clear();
  resetProvidedRev();
  Element.prototype.scrollIntoView = function (this: HTMLElement) {
    // A browser does not scroll to what a hidden view holds.
    if (this.dataset.settingsItem && !this.closest("[hidden]")) {
      scrolled.push(this.dataset.settingsItem);
      scrolledIn.push(q(".admin-crumbs .here")?.textContent || q(".admin-scope-name")?.textContent?.trim() || picker()?.value || "");
      const page = q(".settings-content")!;
      scrolledOver.push([page.textContent, ...[...page.querySelectorAll("input")].map((i) => i.value)].join("\n"));
    }
  };
  host = document.body.appendChild(document.createElement("div"));
  answers = standard;
  slugs = ["acme", "sales"];
  isSuper = false;
  reads.length = writes.length = scrolled.length = scrolledIn.length = scrolledOver.length = 0;
});
afterEach(() => {
  act(() => {
    useSettingsUI.getState().closeSettings();
    useSettingsUI.getState().closeAdmin();
  });
  act(() => root?.unmount());
  root = null;
  host.remove();
  vi.useRealTimers();
});

describe("a link to a tenant's item", () => {
  it("opens it in the tenant it names, then forgets the request", async () => {
    rememberTenantSlug("acme");
    await open("tenant.network.addresses", "sales");
    expect(picker()!.value).toBe("sales");
    expect(page()).toBe(t("tenant.tab_network"));
    expect(flashed()).toEqual(["tenant.network.addresses"]);
    expect(scrolled).toContain("tenant.network.addresses");
    expect(touched()).toEqual(["sales"]);
    expect(q(".settings-layout")!.classList.contains("entered")).toBe(true); // a phone goes past the list
    await settle(4000);
    expect(useSettingsUI.getState().orgItem).toBeNull();
    expect(flashed()).toEqual([]);
    expect(miss()).toBe("");
  });

  it("opens it in the tenant last used when it names none, or in the first", async () => {
    rememberTenantSlug("sales");
    await open("tenant.network.addresses");
    expect(picker()!.value).toBe("sales");
    act(() => useSettingsUI.getState().closeSettings());
    rememberTenantSlug("gone");
    await open("tenant.network.addresses");
    expect(picker()!.value).toBe("acme");
  });

  it("goes to another tenant while the dialog is open, on the same page and twice", async () => {
    await open("tenant.network.addresses", "acme");
    await settle(4000);
    scrolledIn.length = 0;
    await open("tenant.network.addresses", "sales");
    expect(new Set(scrolledIn)).toEqual(new Set(["sales"])); // never the page of acme
    expect(picker()!.value).toBe("sales");
    expect(flashed()).toEqual(["tenant.network.addresses"]);
    await settle(4000);
    await open("tenant.network.addresses", "sales");
    expect(flashed()).toEqual(["tenant.network.addresses"]);
    await open("tenant.members.add");
    expect(picker()!.value).toBe("sales");
    expect(flashed()).toContain("tenant.members.add");
  });

  it("shows the view that holds it", async () => {
    for (const id of ["tenant.model-access.rule", "tenant.model-access.budgets", "tenant.model-access.rule"]) {
      await open(id, "sales");
      const el = q(`[data-settings-item="${id}"]`)!;
      expect(el.closest("[hidden]"), id).toBeNull();
      expect(flashed(), id).toContain(id);
      expect(scrolled.at(-1), id).toBe(id);
      await settle(4000);
    }
  });

  it("opens the member list for an item of one member, and finds it on the member chosen", async () => {
    await open("tenant.members.git-token", "sales");
    expect(miss()).toContain(t("set.link_member"));
    await settle(5000);
    const card = await vi.waitFor(() => [...document.querySelectorAll<HTMLElement>("button, [role=button], tr, li")].find((e) => e.textContent?.includes("alice"))!);
    act(() => void card.dispatchEvent(new Event("pointerdown", { bubbles: true })));
    await act(async () => card.click());
    await settle();
    expect(q(".admin-crumbs .here")?.textContent).toBe("alice-sales");
    expect(miss()).toBe("");
    expect(flashed()).toEqual(["tenant.members.git-token"]);
    expect(scrolled).toContain("tenant.members.git-token"); // the press that chose the member does not stop it
    // Asked for again, it is not the member open now that is meant.
    await settle(4000);
    scrolledIn.length = 0;
    await open("tenant.members.git-token");
    expect(scrolledIn).toEqual([]);
    expect(q(".admin-crumbs")).toBeNull();
    expect(miss()).toContain(t("set.link_member"));
  });

  it("opens a report without looking for an element", async () => {
    await open("tenant.audit.page", "sales");
    expect(page()).toBe(t("tenant.tab_audit"));
    await settle(4000);
    expect(miss()).toBe("");
    expect(useSettingsUI.getState().orgItem).toBeNull();
  });
});

describe("a tenant the member does not administer", () => {
  it("is refused with nothing of it or of another tenant, and the last one used is kept", async () => {
    rememberTenantSlug("sales");
    await open("tenant.network.addresses", "other");
    expect(miss()).toBe(t("set.link_tenant"));
    expect(miss()).not.toContain("other");
    expect(touched()).toEqual([]);
    expect(q("[data-settings-item]")).toBeNull();
    expect(q(".settings-content")!.textContent).not.toContain(t("tenant.none"));
    await settle(4000);
    expect(miss()).toBe(t("set.link_tenant"));
    expect(lastTenantSlug()).toBe("sales");
  });

  it("leaves the way to their own, also with only one", async () => {
    slugs = ["acme"];
    await open("tenant.network.addresses", "other");
    expect(picker()!.value).toBe("");
    await pickTenant("acme");
    await settle();
    expect(miss()).toBe("");
    expect(q('[data-settings-item="tenant.network.addresses"]')).not.toBeNull();
    expect(touched()).toEqual(["acme"]);
  });

  it("is left by a link that names none", async () => {
    rememberTenantSlug("sales");
    await open("tenant.network.addresses", "other");
    await open("tenant.network.addresses");
    expect(picker()!.value).toBe("sales");
    expect(flashed()).toEqual(["tenant.network.addresses"]);
  });

  it("is refused when they administer none", async () => {
    slugs = [];
    await open("tenant.network.addresses", "other");
    expect(miss()).toBe(t("set.link_tenant"));
    expect(touched()).toEqual([]);
  });

  it("is refused while another tenant is on screen", async () => {
    await open("tenant.network.addresses", "acme");
    await settle(4000);
    scrolledIn.length = 0;
    await open("tenant.network.addresses", "other");
    expect(miss()).toBe(t("set.link_tenant"));
    expect(q("[data-settings-item]")).toBeNull();
    expect(scrolledIn).toEqual([]);
  });
});

describe("a tenant's item that is not on the page", () => {
  it("says that only the deployment administrator sees it", async () => {
    await open("tenant.limits.workspaces", "sales");
    expect(miss()).toContain(t("set.link_role"));
    expect(q('[data-settings-item="tenant.limits.workspaces"]')).toBeNull();
    act(() => useSettingsUI.getState().closeSettings());
    isSuper = true;
    await open("tenant.limits.workspaces", "sales");
    expect(flashed()).toEqual(["tenant.limits.workspaces"]);
  });

  it("says that the deployment or the tenant does not have the page", async () => {
    answers = (path) => (path === "api/cost/profile" ? { runtime: "docker", available: false, verified: false } : standard(path));
    await open("tenant.cost.page", "sales");
    expect(miss()).toContain(t("set.link_page"));
    expect(q(".settings-content .cloud-cost")).toBeNull();
    await open("tenant.engines.page", "acme");
    expect(miss()).toContain(t("set.link_grant"));
    await open("tenant.engines.page", "sales");
    expect(miss()).toBe("");
    expect(page()).toBe(t("tenant.tab_engines"));
  });

  it("names the setting it depends on", async () => {
    answers = (path) => (path.endsWith("/boost") ? { editable: true, enabled: false, max_mem_mib: 0, max_hours_per_month: 0 } : standard(path));
    await open("tenant.limits.boost-size", "sales");
    await settle(3100);
    expect(miss()).toContain(t("set.link_needs", { name: t("tenant.boost_enabled") }));
  });

  it("opens a page by its own address, with nothing to say", async () => {
    await open("tenant.network", "sales");
    expect(page()).toBe(t("tenant.tab_network"));
    await settle(4000);
    expect(miss()).toBe("");
    expect(flashed()).toEqual([]);
    expect(useSettingsUI.getState().orgItem).toBeNull();
  });

  it("opens the machine of a tenant that is allowed a class, and says so of one that is not", async () => {
    answers = (path) =>
      path.endsWith("/slot-class") ? { editable: true, slot_class: "", classes: path.includes("/sales/") ? [{ id: "m", label: "M", arch: "arm64", slots: [] }] : [] } : standard(path);
    await open("tenant.limits.machine", "sales");
    expect(flashed()).toEqual(["tenant.limits.machine"]);
    await open("tenant.limits.machine", "acme");
    await settle(4000);
    expect(flashed()).toEqual([]);
    expect(miss()).toContain(t("set.link_other"));
  });

  it("says that an id is unknown, on the page it names", async () => {
    await open("tenant.network.gone", "sales");
    expect(page()).toBe(t("tenant.tab_network"));
    expect(miss()).toBe(t("set.link_unknown"));
  });

  it("drops the reason when the member goes to another page or tenant", async () => {
    await open("tenant.network.gone", "sales");
    act(() => railItem(t("tenant.tab_members")).click());
    await settle();
    expect(miss()).toBe("");
    await open("tenant.network.gone", "sales");
    await pickTenant("acme");
    await settle();
    expect(miss()).toBe("");
  });
});

describe("going elsewhere in the dialog", () => {
  const tab = (view: string) => act(async () => q(`[role="tab"][id$="-tab-${view}"]`)!.click());

  it("to another view drops the reason", async () => {
    await open("tenant.model-access.grant", "sales");
    expect(miss()).toContain(t("set.link_role"));
    await tab("restrictions");
    await settle(4000);
    expect(useSettingsUI.getState().orgItem).toBeNull();
    expect(miss()).toBe("");
    await open("tenant.model-access.gone", "sales");
    expect(miss()).toBe(t("set.link_unknown"));
    await tab("provided");
    expect(miss()).toBe("");
  });

  it("to another view stops waiting for an item the page has not drawn yet", async () => {
    let answer: (v: unknown) => void = () => {};
    answers = (path) => (path.endsWith("/provided-routes/deployment") ? new Promise((r) => (answer = r)) : standard(path));
    await open("tenant.model-access.budgets", "sales");
    expect(flashed()).toEqual([]);
    expect(useSettingsUI.getState().orgItem).not.toBeNull();
    await tab("restrictions");
    expect(useSettingsUI.getState().orgItem).toBeNull();
    answer(standard("api/admin/tenants/sales/provided-routes/deployment"));
    await settle(4000);
    expect(q('[data-settings-item="tenant.model-access.budgets"]')).not.toBeNull();
    expect(flashed()).toEqual([]);
    expect(scrolled).toEqual([]);
    expect(miss()).toBe("");
  });

  it("to a member drops the reason, unless the item is on the page of a member", async () => {
    isSuper = true;
    const openMember = () => act(async () => [...document.querySelectorAll<HTMLElement>(".settings-content button")].find((e) => e.textContent?.includes("alice"))!.click());
    for (const show of [
      () => open("tenant.members.gone", "sales"),
      async () => {
        rememberAdminPlace({ root: "tenants", scope: "sales", scopeSection: "members" });
        act(() => useSettingsUI.getState().closeSettings());
        act(() => useSettingsUI.getState().openOrgItem({ id: "tenant.members.gone", scope: "tenant", dialog: "admin", section: "members", view: undefined, slug: "sales" }));
        await settle();
      },
    ]) {
      await show();
      expect(miss()).toBe(t("set.link_unknown"));
      await openMember();
      await settle();
      expect(q(".admin-crumbs .here")).not.toBeNull();
      expect(miss()).toBe("");
      expect(useSettingsUI.getState().orgItem).toBeNull();
    }
  });
});

describe("going back in the dialog", () => {
  const deviceBack = async () => {
    act(() => void backLayers.at(-1)!());
    await settle();
  };
  const press = (sel: string) => async () => {
    await act(async () => q(sel)!.click());
    await settle();
  };
  const show = async (dialog: "tenant" | "admin", id: string, view?: string) => {
    act(() => useSettingsUI.getState().openOrgItem({ id, scope: "tenant", dialog, section: id.split(".")[1], view, slug: "sales" }));
    root = createRoot(host);
    await act(async () => root!.render(<Dialogs />));
    await settle();
  };
  const dialogs = ["tenant", "admin"] as const;
  beforeEach(() => {
    isSuper = true;
  });

  describe.each(dialogs)("%s", (dialog) => {
    it.each([
      ["the button", press(".admin-back")],
      ["the device's back", deviceBack],
    ])("from a member to the list with %s drops the link", async (_, back) => {
      const openMember = () => act(async () => [...document.querySelectorAll<HTMLElement>(".settings-content button")].find((e) => e.textContent?.includes("alice"))!.click());
      // A deployment that cannot erase a home does not offer it.
      await show(dialog, "tenant.members.clean-home");
      await openMember();
      await settle(4000);
      expect(miss()).toContain(t("set.link_other"));
      await back();
      expect(q(".admin-crumbs")).toBeNull();
      expect(useSettingsUI.getState().orgItem).toBeNull();
      expect(miss()).toBe("");
      await openMember();
      await settle(4000);
      expect(miss()).toBe("");
    });

    describe("on a phone", () => {
      const before = window.matchMedia;
      beforeEach(() => {
        window.matchMedia = ((query: string) => ({ matches: true, media: query, addEventListener() {}, removeEventListener() {} })) as unknown as typeof window.matchMedia;
      });
      afterEach(() => {
        window.matchMedia = before;
      });

      it("from the page to the rail with the button drops the link, also one still waiting", async () => {
        let answer: (v: unknown) => void = () => {};
        answers = (path) => (path.endsWith("/provided-routes/deployment") ? new Promise((r) => (answer = r)) : standard(path));
        await show(dialog, "tenant.model-access.budgets", "provided");
        expect(useSettingsUI.getState().orgItem).not.toBeNull();
        await press(".settings-back")();
        expect(q(".settings-layout")!.classList.contains("entered")).toBe(false);
        expect(useSettingsUI.getState().orgItem).toBeNull();
        answer(standard("api/admin/tenants/sales/provided-routes/deployment"));
        await settle(4000);
        expect(q('[data-settings-item="tenant.model-access.budgets"]')).not.toBeNull();
        expect(flashed()).toEqual([]);
        expect(scrolled).toEqual([]);
      });

      it("with the device's back drops the link", async () => {
        // In Admin the back of a tenant leaves the tenant; only a page of the deployment is next to the rail.
        await (dialog === "admin" ? open("deployment.tts.gone") : show(dialog, "tenant.network.gone"));
        expect(miss()).toBe(t("set.link_unknown"));
        await deviceBack();
        expect(q(".settings-layout")!.classList.contains("entered")).toBe(false); // the rail, not closed
        expect(useSettingsUI.getState().orgItem).toBeNull();
        expect(miss()).toBe("");
      });
    });
  });
});

describe("a link to an item of Admin", () => {
  beforeEach(() => {
    isSuper = true;
  });

  it("opens its page and view, also when a tenant was open there", async () => {
    rememberAdminPlace({ root: "audit", scope: "sales", scopeSection: "network" });
    await open("deployment.tts.engine");
    expect(page()).toBe(t("admin.mode_tts"));
    expect(touched()).toEqual([]);
    await open("deployment.model-access.source");
    expect(flashed()).toContain("deployment.model-access.source");
    expect(q('[data-settings-item="deployment.model-access.source"]')!.closest("[hidden]")).toBeNull();
  });

  it("opens an item only Admin shows for a tenant in the tenant it names", async () => {
    rememberAdminPlace({ root: "tenants", scope: "acme", scopeSection: "network" });
    await open("tenant.limits.delete", "sales");
    expect(q(".admin-scope-name")?.textContent).toContain("Name of sales");
    expect(flashed()).toEqual(["tenant.limits.delete"]);
    expect(touched()).toEqual(["sales"]);
  });

  it("goes from one tenant to another, or to one that does not exist, on the same page", async () => {
    await open("tenant.limits.delete", "acme");
    await settle(4000);
    scrolledIn.length = 0;
    await open("tenant.limits.delete", "sales");
    expect(flashed()).toEqual(["tenant.limits.delete"]);
    expect(new Set(scrolledIn)).toEqual(new Set(["Name of sales"]));
    await settle(4000);
    scrolledIn.length = 0;
    await open("tenant.limits.delete", "other");
    expect(scrolledIn).toEqual([]);
    expect(q("[data-settings-item]")).toBeNull();
    expect(miss()).toBe(t("set.link_tenant"));
  });

  it.each([
    ["tenant.limits.workspaces", "idle-sales"],
    ["tenant.rules.auto-join", "sales.example.com"],
    ["tenant.members.add", "alice-sales"],
  ])("never draws %s of the tenant before under the name of the next", async (id, mark) => {
    await open(id, "acme");
    expect(scrolledOver.join()).toContain("acme");
    await settle(4000);
    scrolledOver.length = 0;
    await open(id, "sales");
    expect(scrolledOver.length).toBeGreaterThan(0);
    expect(scrolledOver.join()).toContain(mark);
    expect(scrolledOver.join()).not.toMatch(/idle-acme|acme\.example\.com|alice-acme/);
  });

  it("does not carry the confirmation to delete a tenant over to the next", async () => {
    await open("tenant.limits.delete", "acme");
    act(() => q<HTMLButtonElement>('[data-settings-item="tenant.limits.delete"] .danger-btn')!.click());
    expect(document.body.textContent).toContain(t("admin.delete_tenant_confirm_title", { slug: "acme" }));
    await open("tenant.limits.delete", "sales");
    expect(document.body.textContent).not.toContain(t("admin.delete_tenant_confirm_title", { slug: "sales" }));
    expect(document.body.textContent).not.toContain(t("admin.delete_tenant_confirm_title", { slug: "acme" }));
  });

  it("without a tenant opens the one last used in Admin, then in tenant settings, then the first", async () => {
    const at = async () => {
      await open("tenant.limits.delete");
      const name = q(".admin-scope-name")?.textContent;
      act(() => useSettingsUI.getState().closeAdmin());
      await settle();
      return name;
    };
    rememberTenantSlug("sales");
    rememberAdminPlace({ root: "tenants", scope: "acme", scopeSection: "limits" });
    expect(await at()).toContain("acme");
    rememberAdminPlace({ root: "tenants", scope: null, scopeSection: "limits" });
    expect(await at()).toContain("sales");
    rememberAdminPlace({ root: "tenants", scope: null, scopeSection: "limits" });
    localStorage.removeItem("af-tenant-slug");
    expect(await at()).toContain("acme");
    rememberAdminPlace({ root: "tenants", scope: "gone", scopeSection: "limits" });
    expect(await at()).toContain("acme");
  });

  it("is left for the list of tenants by the device's back, before the dialog closes", async () => {
    await open("tenant.limits.delete", "sales");
    act(() => void backLayers.at(-1)!());
    await settle(4000);
    expect(q(".admin-scope-name")).toBeNull();
    expect(q(".tenant-card")).not.toBeNull();
    expect(useSettingsUI.getState().adminOpen).toBe(true);
  });

  it("can be left for the list of tenants", async () => {
    await open("tenant.limits.delete");
    act(() => q(".admin-rail-back")!.click());
    await settle(4000);
    expect(q(".admin-scope-name")).toBeNull();
  });

  it("says that the tenant does not exist, and does not keep it", async () => {
    await open("tenant.limits.delete", "other");
    expect(miss()).toBe(t("set.link_tenant"));
    expect(touched()).toEqual([]);
    expect(lastAdminPlace().scope).toBeNull();
    act(() => railItem(t("admin.tenants_list")).click());
    await settle();
    expect(miss()).toBe("");
    expect(q(".tenant-card")).not.toBeNull();
  });

  it("says why the deployment has no such page, and shows no other", async () => {
    answers = (path) =>
      path === "api/admin/ec2-pool" ? { runtime: "other" } : path === "api/admin/engines" ? { error: { code: "http_503", message: "" } } : standard(path);
    await open("deployment.pool.slots");
    expect(miss()).toContain(t("set.link_page"));
    expect(q(".tenant-card")).toBeNull();
    await open("deployment.engines.mode");
    expect(miss()).toContain(t("set.link_unread"));
    await open("deployment.tts.engine");
    expect(page()).toBe(t("admin.mode_tts"));
  });

  it("waits for the answer that says whether there is such a page", async () => {
    let answer: (v: unknown) => void = () => {};
    answers = (path) => (path === "api/admin/ec2-pool" ? new Promise((r) => (answer = r)) : standard(path));
    await open("deployment.pool.slots");
    await settle(5000);
    expect(miss()).toBe("");
    answers = standard;
    answer({ runtime: "ecs-ec2" });
    await settle();
    expect(flashed()).toEqual(["deployment.pool.slots"]);
  });

  it("shows nothing to anyone else", async () => {
    isSuper = false;
    for (const id of ["deployment.tts.engine", "tenant.limits.delete"]) {
      await open(id, "sales");
      await settle(4000);
      expect(q(".settings-modal")!.textContent).toContain(t("admin.forbidden"));
      expect(q(".settings-rail")).toBeNull();
    }
    expect(touched()).toEqual([]);
  });
});

describe("opening a link writes nothing", () => {
  const cases = [
    ...TENANT_SECTIONS.map((s) => ["tenant", s.key] as const),
    ...DEPLOYMENT_SECTIONS.map((s) => ["deployment", s.key] as const),
  ];

  it.each(cases)("on the %s page %s", async (scope, section) => {
    isSuper = true;
    const items = (scope === "tenant" ? TENANT_ITEMS : DEPLOYMENT_ITEMS).filter((i) => i.section === section);
    // One item per view and per dialog is enough to draw everything a link can show.
    const parts = new Map(items.map((i) => [`${i.view} ${i.adminOnly}`, i.id]));
    for (const id of parts.values()) {
      await open(id, "sales");
      await settle(3100);
      // A page that failed to render would write nothing either.
      expect(q('.settings-content [role="alert"] .ui-empty')).toBeNull();
    }
    expect(reads.length).toBeGreaterThan(0);
    expect(writes).toEqual([]);
  });
});
