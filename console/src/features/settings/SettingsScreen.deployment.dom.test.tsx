// The Deployment scope of the settings screen (ADR 0162). Its rail has two levels: the deployment's
// pages, and the pages of the tenant opened from the list, which stand in their place until it is left.
// Input not saved is asked about before another page, tenant, member or scope takes over.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { answerConfirm, confirmDialog } from "../../test/confirmDialog.ts";

vi.setConfig({ testTimeout: 30_000 });

const TENANTS = [
  { slug: "acme", name: "Acme Corp", users: 3, running: 1, max_workspaces: 5, max_sessions: 10 },
  { slug: "beta", name: "Beta Corp", users: 1, running: 0 },
];
let tenants: typeof TENANTS = [];
let isSuper = true;
let forbidden = false;
let warnings: string[] | undefined;
/** undefined: a Control Plane from before the engines panel, which answers 404. */
let engines: unknown[] | undefined;
let cost = false;
/** While set, a read of the tenants waits here for the test to answer it. */
let held: ((answer: unknown) => void)[] | null = null;
/** Paths whose answer waits here until the test lets it go. */
const late = new Map<string, (() => void)[]>();
const reads: string[] = [];
const answer = (path: string): unknown => {
  if (path === "api/admin/tenants") return forbidden ? { error: { code: "forbidden" } } : { tenants, super_admin: isSuper, deployment_warnings: warnings };
  if (path === "api/admin/ec2-pool") return { runtime: "other" };
  if (path === "api/admin/engines") return engines ? { engines } : Promise.reject(new Error("404"));
  if (path === "api/cost/profile") return { runtime: "ecs", available: cost, verified: false };
  const members = /^api\/admin\/tenants\/([^/]+)\/members$/.exec(path);
  if (members) return { members: ["ann", "bob"].map((k) => ({ user_key: `${k}-${members[1]}`, email: `${k}@example.com`, role: "member", status: "active" })) };
  if (path.endsWith("/idp")) return { providers: [] };
  if (path.endsWith("/sessions")) return { sessions: [] };
  return {};
};
vi.mock("../../core/api/client.ts", async (importActual) => ({
  ...(await importActual<typeof import("../../core/api/client.ts")>()),
  api: (path: string) => {
    reads.push(path);
    if (late.has(path)) return new Promise((r, no) => late.get(path)!.push(() => void Promise.resolve(answer(path)).then(r, no)));
    return held && path === "api/admin/tenants" ? new Promise((r) => held!.push(r)) : Promise.resolve(answer(path));
  },
  apiJSON: () => Promise.resolve({}),
  rawJSON: () => Promise.resolve(new Response("{}")),
}));
vi.mock("../../ui/ToastProvider.tsx", () => ({ useToast: () => () => {} }));
vi.mock("../limits/LimitBoardView.tsx", () => ({ LimitBoardView: () => null }));
const phone = vi.hoisted(() => ({ on: false }));
vi.mock("../../lib/device.ts", async (orig) => ({ ...(await orig<object>()), mobileMatches: () => phone.on }));

const { SettingsScreen } = await import("./SettingsScreen.tsx");
const { lastAdminPlace, rememberAdminPlace, useSettingsUI: ui } = await import("./store.ts");
const { openSettingsItem } = await import("./items/link.ts");
const { ConfirmProvider } = await import("../../ui/ConfirmProvider.tsx");
const { useTenantStore } = await import("../../core/store/tenant.ts");
const { t } = await import("../../lib/i18n/index.ts");

let root: Root | null = null;
let host: HTMLDivElement | null = null;
function App() {
  return ui((s) => s.settingsOpen) ? <SettingsScreen /> : null;
}

/** A layer that closes steps back in the history, and the step arrives in a later task. Several short waits, not one long:
 *  the step is a chain of timers, and on a busy host they are all due at once. */
const settle = () =>
  act(async () => {
    for (let i = 0; i < 5; i++) await new Promise((r) => setTimeout(r, 4));
  });
async function open(ask: () => void = () => ui.getState().openAdmin()) {
  act(ask);
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
  await act(async () =>
    root!.render(
      <ConfirmProvider>
        <App />
      </ConfirmProvider>,
    ),
  );
  await settle();
}
const close = async () => {
  act(() => root?.unmount());
  act(() => ui.getState().closeSettings());
  await settle();
  host?.remove();
  root = host = null;
};
const q = <E extends HTMLElement = HTMLElement>(sel: string) => document.querySelector<E>(sel);
const all = (sel: string) => [...document.querySelectorAll<HTMLElement>(sel)];
const run = async (go: () => void) => {
  await act(async () => go());
  await settle();
};
const click = (sel: string) => run(() => q(sel)!.click());
const back = () => run(() => history.back());
const pages = () => all(".settings-rail-item").map((e) => e.dataset.section);
const page = () => q(".settings-rail-item--active")?.dataset.section;
const scope = () => q('.settings-scope[aria-current="true"]')?.dataset.scope;
const entered = () => !!q(".settings-layout.entered");
const tenant = () => q(".settings-head .settings-tenant-name")?.textContent ?? null;
const member = () => q(".crumb.here")?.textContent ?? null;
const cards = () => all(".tenant-card").length;
const openTenant = (name: string) => run(() => all(".tenant-card").find((e) => e.textContent?.includes(name))!.click());
const openMember = (key: string) => run(() => all(".member-card").find((e) => e.textContent?.includes(key))!.click());
const type = (field: HTMLInputElement | HTMLTextAreaElement, text: string) =>
  run(() => {
    Object.getOwnPropertyDescriptor(Object.getPrototypeOf(field), "value")!.set!.call(field, text);
    field.dispatchEvent(new Event("input", { bubbles: true }));
  });
const at = (place: Partial<ReturnType<typeof lastAdminPlace>>) => rememberAdminPlace({ root: "tenants", scope: null, scopeSection: "limits", ...place });
const answered = async (leave: boolean) => {
  await act(async () => answerConfirm(leave));
  await settle();
};

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  localStorage.clear();
  phone.on = false;
  isSuper = true;
  forbidden = false;
  warnings = engines = undefined;
  held = null;
  cost = false;
  late.clear();
  reads.length = 0;
  tenants = TENANTS;
  useTenantStore.setState({ whoami: { home_wipe: true } as never, superAdmin: true, tenants: [] as never });
  ui.setState({ tenantSection: "signin", settingsSection: "display" });
});
afterEach(close);

describe("the Deployment scope", () => {
  it("draws the deployment's pages in the screen, in three groups", async () => {
    await open(() => ui.getState().openSettings("mcp"));
    const screen = q(".settings-screen");
    await click('[data-scope="deployment"]');
    expect(q(".settings-screen")).toBe(screen);
    expect([scope(), page(), tenant(), cards()]).toEqual(["deployment", "deployment.tenants", null, 2]);
    expect(all(".settings-rail-head").map((e) => e.textContent)).toEqual([t("admin.group_tenants"), t("admin.group_deployment"), t("admin.group_across")]);
    // Pages the runtime does not have are omitted entirely.
    expect(pages()).toEqual(expect.arrayContaining(["deployment.egress", "deployment.sessions", "deployment.model-access"]));
    expect(pages()).not.toEqual(expect.arrayContaining(["deployment.pool"]));
    expect(pages()).not.toEqual(expect.arrayContaining(["deployment.cost"]));
    // The personal page of the same key is another page.
    await click('[data-section="deployment.mcp"]');
    await click('[data-scope="connections"]');
    expect([scope(), page()]).toEqual(["connections", "mcp"]);
    await click('[data-scope="deployment"]');
    expect(page()).toBe("deployment.mcp");
  });

  it("shows a tenant's pages in place of its own, names the tenant, and leaves it for the list", async () => {
    await open();
    await openTenant("Acme");
    expect([scope(), page(), tenant()]).toEqual(["deployment", "tenant.limits", "Acme Corp"]);
    expect(pages()).toContain("tenant.members");
    expect(pages().filter((p) => p!.startsWith("deployment."))).toEqual([]);
    // A super_admin can edit the quotas.
    expect(q('[data-settings-item="tenant.limits.workspaces"]')).not.toBeNull();
    await click(".admin-rail-back");
    expect([page(), tenant(), cards()]).toEqual(["deployment.tenants", null, 2]);
  });

  it("is another place than the Tenant scope, also for the same tenant and page", async () => {
    useTenantStore.setState({ tenants: [{ slug: "acme", role: "tenant_admin" }] as never });
    at({ scope: "beta", scopeSection: "members" });
    await open();
    await click('[data-scope="tenant"]');
    expect([scope(), page(), q<HTMLSelectElement>(".tenant-picker")!.value]).toEqual(["tenant", "tenant.signin", "acme"]);
    await click('[data-scope="deployment"]');
    expect([scope(), page(), tenant(), q(".tenant-picker")]).toEqual(["deployment", "tenant.members", "Beta Corp", null]);
  });

  it("drops what a link asked for when another scope is chosen", async () => {
    await open(() => openSettingsItem("deployment.tts.gone"));
    expect(q(".settings-link-miss")!.textContent).toBe(t("set.link_unknown"));
    await click('[data-scope="tenant"]');
    expect([ui.getState().orgItem, q(".settings-link-miss")]).toEqual([null, null]);
    await run(() => openSettingsItem("tenant.network.gone", "acme"));
    expect(ui.getState().orgItem).not.toBeNull();
    await click('[data-scope="deployment"]');
    expect([ui.getState().orgItem, q(".settings-link-miss")]).toEqual([null, null]);
  });

  it("ends a search when a tenant is opened from the page beside its results", async () => {
    await open();
    await type(q<HTMLInputElement>(".settings-search input")!, "audit");
    expect(pages()).toEqual([]);
    await openTenant("Acme");
    expect(page()).toBe("tenant.limits");
  });

  it.each([
    ["the refusal of the Control Plane", () => (forbidden = true)],
    ["the role", () => (isSuper = false)],
  ])("shows and reads nothing for anyone else (%s)", async (_why, set) => {
    set();
    at({ root: "model-access" });
    await open();
    expect(q(".settings-content")!.textContent).toContain(t("admin.forbidden"));
    expect([pages(), cards(), tenant()]).toEqual([[], 0, null]);
    expect(reads).not.toContain("api/admin/route-policy");
  });

  it("offers the engines where the Control Plane serves the panel, even with none", async () => {
    engines = [];
    await open();
    expect(pages()).toEqual(expect.arrayContaining(["deployment.engines", "deployment.engine-tokens"]));
    await close();
    engines = undefined;
    await open();
    expect(pages().filter((p) => p!.includes("engine"))).toEqual([]);
  });

  it("reads the tenants again each time it is chosen", async () => {
    await open();
    await click('[data-scope="me"]');
    tenants = TENANTS.slice(0, 1);
    await click('[data-scope="deployment"]');
    expect(cards()).toBe(1);
  });

  it.each([
    ["the tenants as they were", { tenants: [], super_admin: true }],
    ["a refusal", { error: { code: "forbidden" } }],
    ["a failure", new Error("offline")],
  ])("keeps what was typed when a read from before it was left brings %s", async (_what, late) => {
    held = [];
    at({ scope: "acme" });
    await open();
    await click('[data-scope="me"]');
    await click('[data-scope="deployment"]');
    const [first, second] = held;
    await run(() => second({ tenants: TENANTS, super_admin: true }));
    const field = () => q<HTMLInputElement>('.settings-content input[type="number"]')!;
    await type(field(), "77");
    await run(() => first(late instanceof Error ? Promise.reject(late) : late));
    expect([field()?.value, tenant()]).toEqual(["77", "Acme Corp"]);
  });
});

describe("where it was left", () => {
  const reopen = async () => {
    await close();
    await open();
  };

  it("is the open tenant and its page", async () => {
    await open();
    await openTenant("Beta");
    await click('[data-section="tenant.members"]');
    await reopen();
    expect([page(), tenant()]).toEqual(["tenant.members", "Beta Corp"]);
    expect(q(".settings-content")!.textContent).toContain("ann-beta");
  });

  it("is a page of the deployment", async () => {
    await open();
    await click('[data-section="deployment.egress"]');
    await reopen();
    expect([page(), tenant()]).toEqual(["deployment.egress", null]);
  });

  it("is the list when the tenant is gone", async () => {
    at({ scope: "gone", scopeSection: "members" });
    await open();
    expect([page(), tenant(), cards()]).toEqual(["deployment.tenants", null, 2]);
    expect(lastAdminPlace().scope).toBeNull();
  });

  it("is the list when the page is not offered, and stays remembered", async () => {
    at({ root: "engines" });
    await open();
    expect([page(), cards()]).toEqual(["deployment.tenants", 2]);
    expect(lastAdminPlace().root).toBe("engines");
  });
});

describe("a remembered page whose offer is answered late", () => {
  const hold = (path: string) => void late.set(path, []);
  const letGo = (path: string) =>
    run(() => {
      const waiting = late.get(path)!;
      late.delete(path);
      waiting.forEach((go) => go());
    });
  const loading = () => q(".settings-content .admin")!.textContent === t("common.loading");

  // A page shown in the meantime could be typed into, and the answer would take it away unasked.
  it.each([
    ["engines", "api/admin/engines"],
    ["engine-tokens", "api/admin/engines"],
    ["pool", "api/admin/ec2-pool"],
    ["cost", "api/cost/profile"],
  ])("shows no other page until then: %s", async (key, path) => {
    at({ root: key });
    hold(path);
    await open();
    expect([loading(), cards()]).toEqual([true, 0]);
    // Another page can be picked, and the answer leaves it alone.
    await click('[data-section="deployment.tenants"]');
    await run(() => all(".settings-content button").find((e) => e.textContent?.includes(t("admin.new_tenant")))!.click());
    const slug = () => q<HTMLInputElement>(`input[placeholder="${t("admin.slug_ph")}"]`);
    await type(slug()!, "gamma");
    if (key !== "pool") [engines, cost] = [[], true];
    await letGo(path);
    expect([page(), slug()?.value]).toEqual(["deployment.tenants", "gamma"]);
  });

  it("shows the list once the page turns out not to be offered", async () => {
    at({ root: "cost" });
    hold("api/cost/profile");
    await open();
    await letGo("api/cost/profile");
    expect([page(), cards()]).toEqual(["deployment.tenants", 2]);
  });

  it.each([true, false])("waits for the costs of a tenant too (offered: %s)", async (offered) => {
    at({ scope: "acme", scopeSection: "cost" });
    hold("api/cost/profile");
    cost = offered;
    await open();
    expect(loading()).toBe(true);
    await letGo("api/cost/profile");
    expect([page(), loading()]).toEqual([offered ? "tenant.cost" : "tenant.limits", false]);
  });

  it.each([
    ["not offered then", undefined, []],
    ["offered then", [], undefined],
  ])("waits again on the next visit: %s", async (_, before, after) => {
    at({ root: "engines" });
    engines = before;
    await open();
    expect(page()).toBe(before ? "deployment.engines" : "deployment.tenants");
    await click('[data-scope="me"]');
    hold("api/admin/engines");
    engines = after;
    await click('[data-scope="deployment"]');
    expect(loading()).toBe(true);
    await letGo("api/admin/engines");
    expect(page()).toBe(after ? "deployment.engines" : "deployment.tenants");
  });
});

describe("a problem of the deployment", () => {
  const said = () => all('.settings-content [role="alert"]').map((e) => e.textContent);
  const CODES = [
    ["plaintext_secrets", "admin.deploy_warn_plaintext_secrets"],
    ["plaintext_sealed", "admin.deploy_warn_plaintext_sealed"],
    ["auth_dev", "admin.deploy_warn_auth_dev"],
    ["efs_backup_missing", "admin.deploy_warn_efs_backup_missing"],
    ["mcp_oauth_reg_cap", "admin.deploy_warn_mcp_oauth_reg_cap"],
  ] as const;

  it("is said on every page, also inside a tenant", async () => {
    warnings = CODES.map(([code]) => code);
    const texts = CODES.map(([, key]) => t(key));
    await open();
    expect(said()).toEqual(texts);
    await click('[data-section="deployment.audit"]');
    expect(said()).toEqual(texts);
    await click('[data-section="deployment.tenants"]');
    await openTenant("Acme");
    expect(said()).toEqual(texts);
    await click('[data-scope="me"]');
    expect(said()).toEqual([]);
  });

  it.each(CODES)("is said by itself: %s", async (code, key) => {
    warnings = [code, "not known to this Console"];
    await open();
    expect(said()).toEqual([t(key)]);
  });

  it("is not said when there is none, or the answer predates the field", async () => {
    warnings = [];
    await open();
    expect(said()).toEqual([]);
    await close();
    warnings = undefined;
    await open();
    expect(said()).toEqual([]);
  });
});

describe("on a phone", () => {
  beforeEach(() => {
    phone.on = true;
  });

  it("goes back from a member up to the work, one level at a time", async () => {
    await open();
    expect(entered()).toBe(false);
    await click('[data-section="deployment.tenants"]');
    expect([entered(), q(".settings-back")!.textContent]).toEqual([true, `‹ ${t("admin.back")}`]);
    await openTenant("Acme");
    // Its pages first, since one is picked next.
    expect([entered(), page(), tenant()]).toEqual([false, "tenant.limits", "Acme Corp"]);
    await click('[data-section="tenant.members"]');
    expect([entered(), q(".settings-back")!.textContent, tenant()]).toEqual([true, `‹ ${t("tenant.back")}`, "Acme Corp"]);
    await openMember("ann-acme");
    const seen = async () => {
      await back();
      return [ui.getState().settingsOpen, tenant(), entered(), member()];
    };
    expect(await seen()).toEqual([true, "Acme Corp", true, null]);
    expect(await seen()).toEqual([true, "Acme Corp", false, null]);
    expect(await seen()).toEqual([true, null, true, null]);
    expect(cards()).toBe(2);
    expect(await seen()).toEqual([true, null, false, null]);
    expect((await seen())[0]).toBe(false);
  });

  it("goes the same way back from a link into a tenant", async () => {
    await open(() => openSettingsItem("tenant.limits.delete", "beta"));
    expect([entered(), tenant()]).toEqual([true, "Beta Corp"]);
    await back();
    expect([entered(), tenant()]).toEqual([false, "Beta Corp"]);
    await back();
    expect([entered(), tenant(), cards()]).toEqual([true, null, 2]);
  });
});

describe("input that is not saved", () => {
  const slug = () => q<HTMLInputElement>(".new-tenant input");
  const typeTenant = async () => {
    await open();
    await click('.stage-head [data-settings-item="deployment.tenants.add"]');
    await type(slug()!, "gamma");
  };
  const ways: [string, () => Promise<unknown>, () => unknown[], unknown[]][] = [
    ["another page", () => click('[data-section="deployment.egress"]'), () => [page()], ["deployment.egress"]],
    ["a tenant", () => openTenant("Beta"), () => [tenant(), page()], ["Beta Corp", "tenant.limits"]],
    ["another scope", () => click('[data-scope="me"]'), () => [page()], ["display"]],
    ["the Tenant scope", () => click('[data-scope="tenant"]'), () => [scope()], ["tenant"]],
    ["a link to another page", () => run(() => openSettingsItem("deployment.brand.label")), () => [page()], ["deployment.brand"]],
    ["a link into a tenant", () => run(() => openSettingsItem("tenant.limits.delete", "acme")), () => [tenant()], ["Acme Corp"]],
    ["Back to work", () => click(".settings-leave"), () => [ui.getState().settingsOpen], [false]],
    ["browser Back", () => back(), () => [ui.getState().settingsOpen], [false]],
  ];
  it.each(ways)("is asked about before %s", async (_way, go, where, there) => {
    await typeTenant();
    await go();
    expect(confirmDialog()).not.toBeNull();
    await answered(false);
    expect([page(), tenant(), slug()?.value]).toEqual(["deployment.tenants", null, "gamma"]);
    await go();
    await answered(true);
    expect(where()).toEqual(there);
    expect(confirmDialog()).toBeNull();
  });

  it("is not asked about by a link to the page that holds it, nor with nothing typed", async () => {
    await typeTenant();
    await run(() => openSettingsItem("deployment.tenants"));
    await run(() => ui.getState().openAdmin());
    expect([confirmDialog(), slug()?.value]).toEqual([null, "gamma"]);
    await type(slug()!, "");
    await openTenant("Beta");
    expect([confirmDialog(), tenant()]).toEqual([null, "Beta Corp"]);
  });

  const email = () => q<HTMLInputElement>(".add-member input");
  const inTenant: typeof ways = [
    ["another page", () => click('[data-section="tenant.network"]'), () => [tenant(), page()], ["Acme Corp", "tenant.network"]],
    ["the list of tenants", () => click(".admin-rail-back"), () => [tenant(), cards()], [null, 2]],
    ["browser Back", () => back(), () => [ui.getState().settingsOpen, tenant(), cards()], [true, null, 2]],
    ["a member", () => openMember("ann-acme"), () => [member()], ["ann-acme"]],
    ["a link to the page of another tenant", () => run(() => ui.getState().openOrgItem({ id: "tenant.members", scope: "tenant", area: "deployment", section: "members", slug: "beta" })), () => [tenant()], ["Beta Corp"]],
    ["the Tenant scope", () => click('[data-scope="tenant"]'), () => [scope()], ["tenant"]],
  ];
  it.each(inTenant)("in a tenant is asked about before %s", async (_way, go, where, there) => {
    at({ scope: "acme", scopeSection: "members" });
    await open();
    await type(email()!, "new@example.com");
    await go();
    expect(confirmDialog()).not.toBeNull();
    await answered(false);
    expect([page(), tenant(), member(), email()?.value]).toEqual(["tenant.members", "Acme Corp", null, "new@example.com"]);
    await go();
    await answered(true);
    expect(where()).toEqual(there);
    expect(confirmDialog()).toBeNull();
  });

  it.each([
    ["the crumb", () => click(".admin-back"), "Acme Corp"],
    ["browser Back", () => back(), "Acme Corp"],
    ["the list of tenants", () => click(".admin-rail-back"), null],
  ])("on the page of a member is asked about before %s", async (_way, go, then) => {
    at({ scope: "acme", scopeSection: "members" });
    await open();
    await openMember("ann-acme");
    await click(".ws-size-edit");
    const size = () => q<HTMLInputElement>(".limit-edit input");
    await type(size()!, "4096");
    await go();
    expect(confirmDialog()).not.toBeNull();
    await answered(false);
    expect([member(), size()?.value]).toEqual(["ann-acme", "4096"]);
    await go();
    await answered(true);
    expect([member(), tenant(), ui.getState().settingsOpen]).toEqual([null, then, true]);
  });

  it("does not hold a tenant that was deleted", async () => {
    at({ scope: "acme" });
    await open();
    await type(q<HTMLInputElement>('[data-settings-item="tenant.limits.workspaces"] input')!, "9");
    await click('[data-settings-item="tenant.limits.delete"] .danger-btn');
    await click(".confirm-actions button:last-child");
    expect([confirmDialog(), tenant(), cards()]).toEqual([null, null, 2]);
  });
});
