// The Tenant scope of the settings screen (ADR 0162): the tenant whose settings are shown is always
// named, and input not saved is asked about before another tenant, member, page or scope takes over.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { answerConfirm, confirmDialog } from "../../test/confirmDialog.ts";

vi.setConfig({ testTimeout: 30_000 });

let tenants: { slug: string; name: string }[] = [];
let engines: { key: string }[] = [];
let forbidden = false;
/** While set, a read of the tenants waits here for the test to answer it. */
let held: ((answer: unknown) => void)[] | null = null;
const answer = (path: string): unknown => {
  if (path === "api/admin/tenants") return forbidden ? { error: { code: "forbidden" } } : { tenants, super_admin: false };
  if (path === "api/admin/engines") return { engines };
  const members = /^api\/admin\/tenants\/([^/]+)\/members$/.exec(path);
  if (members) return { members: ["ann", "bob"].map((k) => ({ user_key: `${k}-${members[1]}`, email: `${k}@example.com`, role: "member", status: "active" })) };
  if (path.endsWith("/network")) return { allowed_cidrs: "", your_ip: "192.0.2.1" };
  if (path.endsWith("/idp")) return { providers: [] };
  if (path.endsWith("/sessions")) return { sessions: [] };
  return {};
};
vi.mock("../../core/api/client.ts", async (importActual) => ({
  ...(await importActual<typeof import("../../core/api/client.ts")>()),
  api: (path: string) =>
    held && path === "api/admin/tenants" ? new Promise((r) => held!.push(r)) : Promise.resolve(answer(path)),
  apiJSON: () => Promise.resolve({}),
}));
vi.mock("../../ui/ToastProvider.tsx", () => ({ useToast: () => () => {} }));
vi.mock("../limits/LimitBoardView.tsx", () => ({ LimitBoardView: () => null }));
vi.mock("./AdminDialog.tsx", () => ({ AdminDialog: () => null }));
const openEngineAdd = vi.hoisted(() => vi.fn());
vi.mock("./admin/openEngineAdd.ts", () => ({ openEngineAdd }));
const phone = vi.hoisted(() => ({ on: false }));
vi.mock("../../lib/device.ts", async (orig) => ({ ...(await orig<object>()), mobileMatches: () => phone.on }));

const { SettingsScreen } = await import("./SettingsScreen.tsx");
const { useSettingsUI: ui } = await import("./store.ts");
const { ConfirmProvider } = await import("../../ui/ConfirmProvider.tsx");
const { useTenantStore } = await import("../../core/store/tenant.ts");
const { t } = await import("../../lib/i18n/index.ts");

let root: Root | null = null;
let host: HTMLDivElement | null = null;
/** Mounts the screen the way App does. */
function App() {
  const open = ui((s) => s.settingsOpen);
  const run = ui((s) => s.settingsRun);
  return open ? <SettingsScreen key={run} /> : null;
}

/** A layer that closes steps back in the history, and the step arrives in a later task. */
const settle = () => act(async () => void (await new Promise((r) => setTimeout(r, 20))));
async function open(ask: () => void = () => ui.getState().openTenantSettings("members")) {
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
const q = <E extends HTMLElement = HTMLElement>(sel: string) => document.querySelector<E>(sel);
const click = async (sel: string) => {
  await act(async () => q(sel)!.click());
  await settle();
};
const run = async (go: () => void) => {
  await act(async () => go());
  await settle();
};
const back = () => run(() => history.back());
const page = () => q(".settings-rail-item--active")?.dataset.section;
const scope = () => q('.settings-scope[aria-current="true"]')?.dataset.scope;
const entered = () => q(".settings-layout")!.classList.contains("entered");
const picker = () => q<HTMLSelectElement>(".settings-head .tenant-picker");
const member = () => q(".crumb.here")?.textContent ?? null;
const pickTenant = async (slug: string) => {
  await act(async () => {
    picker()!.value = slug;
    picker()!.dispatchEvent(new Event("change", { bubbles: true }));
  });
  await settle();
};
const openMember = (key: string) =>
  run(() => [...document.querySelectorAll<HTMLElement>(".member-card")].find((e) => e.textContent?.includes(key))!.click());
const email = () => q<HTMLInputElement>(".add-member input")!;
const type = (field: HTMLInputElement | HTMLTextAreaElement, text: string) =>
  run(() => {
    Object.getOwnPropertyDescriptor(Object.getPrototypeOf(field), "value")!.set!.call(field, text);
    field.dispatchEvent(new Event("input", { bubbles: true }));
  });
/** Opens the size editor of the member shown and types in it. */
const typeSize = async () => {
  await click(".ws-size-edit");
  await type(q<HTMLInputElement>(".limit-edit input")!, "4096");
};

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  localStorage.clear();
  phone.on = false;
  forbidden = false;
  held = null;
  engines = [];
  openEngineAdd.mockClear();
  tenants = [
    { slug: "acme", name: "Acme Corp" },
    { slug: "beta", name: "Beta Corp" },
  ];
  useTenantStore.setState({ whoami: { home_wipe: true } as never, superAdmin: false, tenants: [{ slug: "acme", name: "Acme Corp", role: "tenant_admin" }] as never });
  ui.setState({ tenantSection: "signin", settingsSection: "display" });
  // jsdom drops one of two steps back asked for in the same task; an extra popstate ends the wait.
  for (let i = 0; i < 2; i++) window.dispatchEvent(new PopStateEvent("popstate"));
});
afterEach(async () => {
  act(() => root?.unmount());
  act(() => {
    ui.getState().closeSettings();
    ui.getState().closeAdmin();
  });
  await settle();
  host?.remove();
  root = host = null;
});

describe("the Tenant scope", () => {
  it("draws the tenant's pages in the screen, and leaves for another scope's", async () => {
    await open(() => ui.getState().openSettings("mcp"));
    await click('[data-scope="tenant"]');
    expect([ui.getState().settingsOpen, scope(), page()]).toEqual([true, "tenant", "tenant.signin"]);
    await click('[data-section="tenant.mcp"]');
    expect(page()).toBe("tenant.mcp");
    // The personal page of the same key is another page.
    await click('[data-scope="connections"]');
    expect([scope(), page()]).toEqual(["connections", "mcp"]);
    expect(picker()).toBeNull();
    await click('[data-scope="tenant"]');
    expect(page()).toBe("tenant.mcp");
  });

  it("names the tenant whose pages are shown, with one tenant and with several", async () => {
    await open();
    expect(picker()!.selectedOptions[0].textContent).toBe("Acme Corp");
    await pickTenant("beta");
    expect(picker()!.selectedOptions[0].textContent).toBe("Beta Corp");
    expect(q(".settings-content")!.textContent).toContain("ann-beta");
    act(() => root!.unmount());
    host!.remove();
    act(() => ui.getState().closeSettings());
    tenants = tenants.slice(0, 1);
    await open();
    expect(picker()).toBeNull();
    expect(q(".settings-head .settings-tenant")!.textContent).toContain("Acme Corp");
  });

  it("says so to someone who may not see it", async () => {
    forbidden = true;
    await open();
    expect(q(".settings-content")!.textContent).toContain(t("tenant.forbidden"));
    expect(q(".settings-head .settings-tenant")).toBeNull();
  });

  it("reads the tenants again each time it is chosen", async () => {
    await open();
    await click('[data-scope="me"]');
    tenants = [{ slug: "beta", name: "Beta renamed" }];
    await click('[data-scope="tenant"]');
    expect(q(".settings-head .settings-tenant")!.textContent).toContain("Beta renamed");
  });

  it.each([
    ["the tenants as they were", { tenants: [{ slug: "acme", name: "Old Corp" }], super_admin: true }],
    ["a refusal", { error: { code: "forbidden" } }],
    ["an answer that cannot be read", null],
    ["a failure", new Error("offline")],
  ])("keeps what was typed when a read from before it was left brings %s", async (_what, late) => {
    held = [];
    await open(() => ui.getState().openTenantSettings("limits"));
    await click('[data-scope="connections"]');
    await click('[data-scope="tenant"]');
    const [first, second] = held;
    await run(() => second({ tenants: [{ slug: "acme", name: "Acme Corp" }], super_admin: true }));
    const field = () => q<HTMLInputElement>('.settings-content input[type="number"]')!;
    await type(field(), "77");
    await run(() => first(late instanceof Error ? Promise.reject(late) : late));
    expect(field()?.value).toBe("77");
    expect(q(".settings-tenant-name")!.textContent).toBe("Acme Corp");
  });

  it.each([
    ["a notice about a page", "network", {}],
    ["a notice about a member", "members", { userKey: "ann-gone" }],
    ["a notice about an app", "gitoauth", { app: "teams" }],
  ])("shows no other tenant when %s names one that is not theirs", async (_what, section, opts) => {
    const ask = () => ui.getState().openTenantSettings(section, { slug: "gone", ...opts });
    const said = () => [q(".settings-link-miss")?.textContent, q(".settings-content .admin-panel, .member-card")];
    await open(ask);
    expect(said()).toEqual([t("set.link_tenant"), null]);
    expect(picker()!.value).toBe("");
    await pickTenant("beta");
    expect([picker()!.value, q(".settings-link-miss")]).toEqual(["beta", null]);
    // Also with the screen open already, and for someone who administers none.
    await run(ask);
    expect(said()).toEqual([t("set.link_tenant"), null]);
    await click('[data-scope="connections"]');
    tenants = [];
    await run(ask);
    expect(said()).toEqual([t("set.link_tenant"), null]);
  });

  it("does not come back to the page that opens the model catalogue", async () => {
    engines = [{ key: "llm" }];
    tenants = [{ slug: "acme", name: "Acme Corp", allow_engine_ingest: true } as never];
    await open();
    await click('[data-section="tenant.engines"]');
    expect(openEngineAdd).toHaveBeenCalledWith("llm", false, "registered");
    expect(ui.getState().settingsOpen).toBe(false);
    await run(() => ui.getState().openTenantSettings());
    expect([ui.getState().settingsOpen, page()]).toEqual([true, "tenant.members"]);
  });

  it("opens on top of Admin when a notice asks for it there", async () => {
    await open(() => ui.getState().openSettings("keys"));
    const before = q(".settings-screen");
    await run(() => ui.getState().openTenantSettings("members", { slug: "beta" }));
    expect(q(".settings-screen")).toBe(before);
    await run(() => ui.getState().openAdmin());
    await run(() => ui.getState().openTenantSettings("network", { slug: "beta" }));
    expect(q(".settings-screen")).not.toBe(before);
    expect([page(), picker()!.value, ui.getState().adminOpen]).toEqual(["tenant.network", "beta", true]);
  });
});

describe("on a phone", () => {
  beforeEach(() => {
    phone.on = true;
  });

  it("names the tenant on the list and inside a page", async () => {
    await open();
    expect([entered(), picker()!.value]).toEqual([false, "acme"]);
    await click('[data-section="tenant.members"]');
    expect([entered(), picker()!.value]).toEqual([true, "acme"]);
    expect(q(".settings-back")!.textContent).toContain(t("tenant.back"));
  });

  it("goes back from a member to the roster, the list and the work", async () => {
    await open(() => ui.getState().openTenantSettings("members", { slug: "beta", userKey: "ann-beta" }));
    expect([entered(), member()]).toEqual([true, "ann-beta"]);
    await back();
    expect([entered(), member()]).toEqual([true, null]);
    await back();
    expect([ui.getState().settingsOpen, entered()]).toEqual([true, false]);
    await back();
    expect(ui.getState().settingsOpen).toBe(false);
  });
});

describe("input that is not saved", () => {
  const ways: [string, () => Promise<unknown>, () => unknown[], unknown[]][] = [
    ["another tenant", () => pickTenant("beta"), () => [picker()!.value, page()], ["beta", "tenant.members"]],
    ["another page", () => click('[data-section="tenant.network"]'), () => [page()], ["tenant.network"]],
    ["another scope", () => click('[data-scope="me"]'), () => [page()], ["display"]],
    ["a member", () => openMember("ann-acme"), () => [member()], ["ann-acme"]],
    ["a notice about another tenant", () => run(() => ui.getState().openTenantSettings("members", { slug: "beta" })), () => [picker()!.value], ["beta"]],
    ["a notice about a member", () => run(() => ui.getState().openTenantSettings("members", { slug: "acme", userKey: "bob-acme" })), () => [member()], ["bob-acme"]],
    ["Back to work", () => click(".settings-leave"), () => [ui.getState().settingsOpen], [false]],
    ["browser Back", () => back(), () => [ui.getState().settingsOpen], [false]],
  ];
  it.each(ways)("is asked about before %s", async (_way, go, at, there) => {
    await open();
    await type(email(), "new@example.com");
    await go();
    expect(confirmDialog()).not.toBeNull();
    await act(async () => answerConfirm(false));
    await settle();
    expect([page(), picker()!.value, member(), email().value]).toEqual(["tenant.members", "acme", null, "new@example.com"]);
    await go();
    await act(async () => answerConfirm(true));
    await settle();
    expect(at()).toEqual(there);
    expect(confirmDialog()).toBeNull();
  });

  it.each([
    ["the crumb", () => click(".admin-back")],
    ["browser Back", () => back()],
    ["another tenant", () => pickTenant("beta")],
  ])("on the page of a member is asked about before %s", async (_way, go) => {
    await open();
    await openMember("ann-acme");
    await typeSize();
    await go();
    expect(confirmDialog()).not.toBeNull();
    await act(async () => answerConfirm(false));
    await settle();
    expect([member(), q<HTMLInputElement>(".limit-edit input")!.value]).toEqual(["ann-acme", "4096"]);
    await go();
    await act(async () => answerConfirm(true));
    await settle();
    expect(member()).toBeNull();
    // The layer of the member is gone: one step back closes the screen. The event first is the step
    // jsdom dropped, of the two the question and the member asked for together.
    window.dispatchEvent(new PopStateEvent("popstate"));
    await back();
    expect(ui.getState().settingsOpen).toBe(false);
  });

  it("is not asked about by a link to the page that holds it, nor with nothing typed", async () => {
    await open();
    await type(email(), "new@example.com");
    await run(() => ui.getState().openTenantSettings("members"));
    expect([confirmDialog(), email().value]).toEqual([null, "new@example.com"]);
    await type(email(), "");
    await pickTenant("beta");
    expect([confirmDialog(), picker()!.value]).toEqual([null, "beta"]);
  });

  it("is asked about once by a notice that names a member", async () => {
    await open();
    await type(email(), "new@example.com");
    await run(() => ui.getState().openTenantSettings("members", { slug: "beta", userKey: "ann-beta" }));
    await act(async () => answerConfirm(true));
    await settle();
    expect([confirmDialog(), member(), picker()!.value]).toEqual([null, "ann-beta", "beta"]);
    expect(ui.getState().tenantMemberTarget).toBeNull();
  });
});
