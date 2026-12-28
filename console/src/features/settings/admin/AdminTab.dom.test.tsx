// The admin modal's left rail (root ↔ tenant drill-down). What is pinned here is the
// information architecture itself: the rail has two levels, opening a tenant swaps it for that
// tenant's sections, and the exit returns to the list. Reverting to the old shape — a single row
// of mode tabs plus a breadcrumb in the body — fails this.
//
// isSuper always comes from the GET /api/admin/tenants response; injecting it from the test
// would leave the default path (quotas not editable) unmeasured.
import { describe, it, expect, afterEach, beforeEach, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

const api = vi.fn();
const apiJSON = vi.fn();
vi.mock("../../../core/api/client.ts", () => ({
  api: (...args: unknown[]) => api(...args),
  apiJSON: (...args: unknown[]) => apiJSON(...args),
  rawJSON: () => Promise.resolve(new Response("")),
  errText: (e: { message?: string }) => e?.message || "",
  rel: (p: string) => p,
  // MemberView reads the deployment's home operations from the tenant store's whoami, and
  // that store reads these at import.
  getTenant: () => "",
  getUser: () => "",
  setTenant: () => {},
  setUser: () => {},
  isTransientErr: () => false,
}));
vi.mock("../../../ui/ToastProvider.tsx", () => ({ useToast: () => () => {} }));
// The reading dictionary fetches on module initialisation, i.e. from the import alone. Only the
// admin surface is under test here, so stub it out.
vi.mock("../../chat/ttsDict.ts", () => ({ setTenantDict: () => {} }));

import { AdminTab } from "./AdminTab.tsx";
import { setLocale } from "../../../lib/i18n/index.ts";

setLocale("ja"); // importing settings.ts resolves the jsdom browser language to en

const TENANTS = [
  { slug: "acme", name: "Acme", users: 3, running: 1, max_workspaces: 5, max_sessions: 10 },
  { slug: "beta", name: "Beta", users: 1, running: 0 },
];

let root: Root | null = null;
let host: HTMLDivElement | null = null;

function respond(superAdmin: boolean, deploymentWarnings?: string[]) {
  api.mockImplementation((path: string) => {
    if (path === "api/admin/tenants") {
      return Promise.resolve({ tenants: TENANTS, super_admin: superAdmin, deployment_warnings: deploymentWarnings });
    }
    if (path === "api/admin/ec2-pool") return Promise.resolve({ runtime: "other" });
    // A Control Plane from before ADR 0072 decision 11 has no engines route at all: it 404s,
    // which `api` turns into a rejection. The default here is that older deployment.
    if (path === "api/admin/engines") return Promise.reject(new Error("404"));
    if (path === "api/cost/profile") return Promise.resolve({ runtime: "", available: false, verified: false });
    if (path.endsWith("/members")) return Promise.resolve({ members: [] });
    if (path.endsWith("/idp")) return Promise.resolve({ providers: [] });
    return Promise.resolve({});
  });
}

async function mount() {
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  await act(async () => {
    root!.render(<AdminTab />);
  });
  await act(async () => {
    await Promise.resolve();
  });
}

const rail = () => Array.from(host!.querySelectorAll(".settings-rail-item")).map((b) => b.textContent);
const byText = (sel: string, text: string) =>
  Array.from(host!.querySelectorAll(sel)).find((e) => e.textContent?.includes(text)) as HTMLElement | undefined;
const click = async (el: HTMLElement | undefined) => {
  expect(el).toBeTruthy();
  await act(async () => {
    el!.dispatchEvent(new MouseEvent("click", { bubbles: true }));
  });
  await act(async () => {
    await Promise.resolve();
  });
};

beforeEach(() => {
  api.mockReset();
  apiJSON.mockReset();
  // Where the modal was left is remembered in localStorage (#1100); start every case at the
  // entrance.
  localStorage.clear();
});
afterEach(() => {
  act(() => root?.unmount());
  host?.remove();
  root = null;
  host = null;
});

describe("AdminTab rail", () => {
  it("shows three root groups (list / deployment-wide / cross-cutting) and no mode tabs", async () => {
    respond(true);
    await mount();
    expect(host!.querySelector(".admin-modes")).toBeNull();
    expect(host!.querySelectorAll(".settings-rail-group").length).toBe(3);
    const items = rail();
    expect(items).toContain("テナント一覧");
    expect(items).toContain("通信");
    expect(items).toContain("セッション");
    // Surfaces the runtime does not declare are omitted entirely (slots / cloud cost).
    expect(items).not.toContain("スロット");
    expect(items).not.toContain("クラウド費用");
  });

  it("swaps the rail for the tenant's sections on open, and the exit returns to the list", async () => {
    respond(true);
    await mount();
    expect(host!.querySelectorAll(".tenant-card").length).toBe(2);
    await click(byText(".tenant-card", "Acme"));

    // The rail moves to tenant scope: the tenant name heading and the exit appear.
    expect(host!.querySelector(".admin-scope-name")?.textContent).toContain("Acme");
    const items = rail();
    expect(items).toContain("上限・自動停止");
    expect(items).toContain("メンバー");
    expect(items).not.toContain("テナント一覧");
    // A super_admin can edit the quotas, so the save button is present.
    expect(byText(".admin-panel h4", "上限")).toBeTruthy();

    await click(host!.querySelector(".admin-rail-back") as HTMLElement);
    expect(rail()).toContain("テナント一覧");
    expect(host!.querySelector(".admin-scope-name")).toBeNull();
  });

  it("keeps quotas read-only for a non-super_admin (the tenant's numbers only)", async () => {
    respond(false);
    await mount();
    await click(byText(".tenant-card", "Acme"));
    expect(host!.querySelector(".tenant-summary")).toBeTruthy();
    expect(host!.querySelector(".admin-actions")).toBeNull();
  });
});

// 🔴 The engines item used to appear only when the deployment already RAN an engine, so the
// one screen that says "here is what you could run" was unreachable on every deployment that
// had not adopted 60-engines yet — which is exactly who needs it (ADR 0072 decision 11).
describe("AdminTab / the engines item", () => {
  const railLabels = () =>
    Array.from(host!.querySelectorAll(".settings-rail-item")).map((n) => n.textContent);

  it("is offered when the Control Plane serves the panel, even with zero engines", async () => {
    respond(true);
    const base = api.getMockImplementation()!;
    api.mockImplementation((path: string) =>
      path === "api/admin/engines" ? Promise.resolve({ engines: [] }) : base(path),
    );
    await mount();
    expect(railLabels().join(" ")).toContain("推論エンジン");
  });

  it("stays hidden on a Control Plane that does not serve it", async () => {
    respond(true);
    await mount();
    // The default stub rejects the probe, which is what an older CP's 404 looks like: the item
    // would open an empty room.
    expect(railLabels().join(" ")).not.toContain("推論エンジン");
  });
});

// #1100: reopening the admin modal lands where it was left — the open tenant and the section
// inside it included — and falls back to the entrance when what was stored no longer exists.
describe("AdminTab / remembers where it was left", () => {
  const active = () => host!.querySelector(".settings-rail-item.settings-rail-item--active")?.textContent;
  const reopen = async () => {
    act(() => root?.unmount());
    host?.remove();
    await mount();
  };

  it("restores the open tenant and its section after close → reopen", async () => {
    respond(true);
    await mount();
    await click(byText(".tenant-card", "Beta"));
    await click(byText(".settings-rail-item", "メンバー"));
    expect(active()).toBe("メンバー");

    await reopen();
    expect(host!.querySelector(".admin-scope-name")?.textContent).toContain("Beta");
    expect(active()).toBe("メンバー");
    expect(api).toHaveBeenCalledWith("api/admin/tenants/beta/members");
  });

  it("restores a root section", async () => {
    respond(true);
    await mount();
    await click(byText(".settings-rail-item", "通信"));
    await reopen();
    expect(host!.querySelector(".admin-scope-name")).toBeNull();
    expect(active()).toBe("通信");
  });

  it("returns to the root rail when the remembered tenant is gone", async () => {
    localStorage.setItem(
      "af-admin-place",
      JSON.stringify({ root: "tenants", scope: "gone", scopeSection: "members" }),
    );
    respond(true);
    await mount();
    expect(host!.querySelector(".admin-scope-name")).toBeNull();
    expect(host!.querySelectorAll(".tenant-card").length).toBe(2);
    expect(JSON.parse(localStorage.getItem("af-admin-place")!).scope).toBeNull();
  });

  it("shows the entrance for a remembered item the rail does not offer", async () => {
    // engines is conditional, and the default stub says this CP does not serve it.
    localStorage.setItem("af-admin-place", JSON.stringify({ root: "engines", scope: null, scopeSection: "limits" }));
    respond(true);
    await mount();
    expect(active()).toBe("テナント一覧");
    expect(host!.querySelectorAll(".tenant-card").length).toBe(2);
  });
});

// #1080: a deployment without a master key stores members' credentials unencrypted. The CP says
// so in the tenant list it answers a super_admin, and the modal shows it whatever section is
// open — including inside a tenant.
describe("AdminTab deployment warnings", () => {
  it("shows the plaintext-secrets warning on every section", async () => {
    respond(true, ["plaintext_secrets"]);
    await mount();
    const banner = () => host!.querySelector('.settings-content [role="alert"]');
    expect(banner()?.textContent).toContain("AF_MASTER_KEY");
    await click(byText(".settings-rail-item", "監査"));
    expect(banner()?.textContent).toContain("AF_MASTER_KEY");
  });

  it("shows the plaintext-sealed warning (#3499)", async () => {
    respond(true, ["plaintext_sealed"]);
    await mount();
    const banners = [...host!.querySelectorAll('.settings-content [role="alert"]')].map((b) => b.textContent);
    expect(banners).toEqual([
      expect.stringContaining("--seal-plaintext"),
    ]);
  });

  it("shows the AUTH=dev warning (#3485)", async () => {
    respond(true, ["auth_dev"]);
    await mount();
    const banners = [...host!.querySelectorAll('.settings-content [role="alert"]')];
    expect(banners.map((b) => b.textContent)).toEqual([expect.stringContaining("AUTH=dev")]);
  });

  it("shows the missing-EFS-backup warning, alongside any other", async () => {
    respond(true, ["efs_backup_missing"]);
    await mount();
    const banners = () => [...host!.querySelectorAll('.settings-content [role="alert"]')];
    expect(banners().map((b) => b.textContent)).toEqual([expect.stringContaining("EFS")]);
    expect(banners()[0].textContent).toContain("EfsBackup");
    act(() => root?.unmount());
    host?.remove();
    respond(true, ["plaintext_secrets", "efs_backup_missing"]);
    await mount();
    expect(banners().length).toBe(2);
  });

  it("shows nothing when the deployment has a key, or the answer predates the field", async () => {
    respond(true, []);
    await mount();
    expect(host!.querySelector('.settings-content [role="alert"]')).toBeNull();
    act(() => root?.unmount());
    host?.remove();
    respond(true);
    await mount();
    expect(host!.querySelector('.settings-content [role="alert"]')).toBeNull();
  });
});

// Admin > Model access (ADR 0138 M2 P8) is the super_admin's: every write there is super_admin
// on the CP, so the item does not exist for anyone else, and a remembered visit to it does not
// draw the page or fetch the policy.
describe("model access item", () => {
  it("is offered to a super_admin", async () => {
    respond(true);
    await mount();
    expect(rail()).toContain("モデルの利用");
  });

  it("is absent for anyone else, even when it was the last place visited", async () => {
    localStorage.setItem("af-admin-place", JSON.stringify({ root: "model-access", scope: null, scopeSection: "limits" }));
    respond(false);
    await mount();
    expect(rail()).not.toContain("モデルの利用");
    expect(api).not.toHaveBeenCalledWith("api/admin/route-policy");
    expect(host!.querySelectorAll(".tenant-card").length).toBe(2);
  });
});
