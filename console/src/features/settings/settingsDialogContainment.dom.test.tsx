// The three settings dialogs keep a section's render error inside the content pane, and keep the
// chosen rail item in sight. There is no other error boundary in the app: without this one a throw
// blanks the whole Console, and reopening the dialog on the same section blanks it again.
import { describe, it, expect, afterEach, beforeEach, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

const hoisted = vi.hoisted(() => ({
  // Which sections throw while rendering. Root sections by name, tenant ones as "slug/section".
  broken: new Set<string>(),
  // What actually threw, in order.
  threw: new Set<string>(),
  // How often the tenant section stub mounted: a tenant switch must not remount a working one.
  scopeMounts: 0,
}));
const { broken } = hoisted;

vi.mock("../../core/api/client.ts", async (importActual) => ({
  ...(await importActual<typeof import("../../core/api/client.ts")>()),
  api: (path: string) => {
    if (path === "api/admin/tenants") {
      return Promise.resolve({
        tenants: [
          { slug: "acme", name: "Acme" },
          { slug: "beta", name: "Beta" },
        ],
        super_admin: true,
      });
    }
    return Promise.resolve({});
  },
  apiJSON: () => Promise.resolve({}),
}));
vi.mock("../../ui/ToastProvider.tsx", () => ({ useToast: () => () => {} }));
vi.mock("../chat/ttsDict.ts", () => ({ setTenantDict: () => {} }));

const explode = (key: string) => {
  if (!hoisted.broken.has(key)) return;
  hoisted.threw.add(key);
  throw new Error(`boom ${key}`);
};
vi.mock("./personal/AboutTab.tsx", () => ({
  AboutTab: () => {
    explode("about");
    return <div data-testid="about" />;
  },
}));
vi.mock("./personal/KeysTab.tsx", () => ({
  KeysTab: () => {
    explode("keys");
    return <div data-testid="keys" />;
  },
}));
vi.mock("./admin/adminBrand.tsx", () => ({
  BrandAdminView: () => {
    explode("brand");
    return <div data-testid="brand" />;
  },
}));
vi.mock("./tenant/tenantScope.tsx", async (importActual) => {
  const { useEffect } = await import("react");
  return {
    ...(await importActual<typeof import("./tenant/tenantScope.tsx")>()),
    TenantScopeBody: ({
      slug,
      section,
      member,
      onOpenMember,
    }: {
      slug: string;
      section: string;
      member: { user_key: string } | null;
      onOpenMember: (m: { user_key: string }) => void;
    }) => {
      useEffect(() => {
        hoisted.scopeMounts++;
      }, []);
      const at = `${slug}/${section}` + (member ? `/${member.user_key}` : "");
      explode(at);
      return (
        <div data-testid="scope">
          {at}
          {section === "members" &&
            !member &&
            ["ann", "bob"].map((k) => (
              <button key={k} type="button" data-member={k} onClick={() => onOpenMember({ user_key: k })}>
                {k}
              </button>
            ))}
        </div>
      );
    },
  };
});

const { SettingsDialog } = await import("./SettingsDialog.tsx");
const { TenantDialog } = await import("./TenantDialog.tsx");
const { AdminTab } = await import("./admin/AdminTab.tsx");
const { useSettingsUI, rememberAdminPlace } = await import("./store.ts");
const { chosenInSight, fakeRailLayout } = await import("../../test/fakeRailLayout.ts");
const { t } = await import("../../lib/i18n/index.ts");

let root: Root | null = null;
let host: HTMLDivElement | null = null;
let restoreLayout = () => {};

async function render(node: React.ReactElement) {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  await act(async () => root!.render(node));
  await act(async () => {
    await Promise.resolve();
  });
}

const $ = (sel: string) => document.querySelector<HTMLElement>(sel);
const failed = () => $(".settings-content [role=alert]");
const click = async (el: HTMLElement) => act(async () => el.click());
const rail = (label: string) => {
  const b = Array.from(document.querySelectorAll<HTMLElement>(".settings-rail-item")).find(
    (x) => x.textContent === label,
  );
  if (!b) throw new Error(`no rail item ${label}`);
  return b;
};
const retry = () => click(failed()!.querySelector("button")!);

beforeEach(() => {
  localStorage.clear();
  broken.clear();
  hoisted.threw.clear();
  hoisted.scopeMounts = 0;
  restoreLayout = fakeRailLayout();
  // React reports every error a boundary catches.
  vi.spyOn(console, "error").mockImplementation(() => {});
});

afterEach(() => {
  act(() => root?.unmount());
  act(() => {
    useSettingsUI.getState().closeSettings();
    useSettingsUI.getState().closeTenantSettings();
  });
  host?.remove();
  root = host = null;
  restoreLayout();
  vi.restoreAllMocks();
});

describe("a section that throws in personal settings", () => {
  it("stays in the content pane, with the rail and the other sections usable", async () => {
    broken.add("about");
    act(() => useSettingsUI.getState().openSettings("about"));
    await render(<SettingsDialog />);
    expect(failed()).not.toBeNull();
    expect($(".settings-rail")).not.toBeNull();

    await click($('[data-section="keys"]')!);
    expect(failed()).toBeNull();
    expect($("[data-testid=keys]")).not.toBeNull();

    // Still broken when chosen again, and "try again" renders it afresh once it can.
    await click($('[data-section="about"]')!);
    expect(failed()).not.toBeNull();
    broken.clear();
    await retry();
    expect(failed()).toBeNull();
    expect($("[data-testid=about]")).not.toBeNull();
  });

  it("is reported again when the next section throws too", async () => {
    broken.add("about").add("keys");
    act(() => useSettingsUI.getState().openSettings("about"));
    await render(<SettingsDialog />);
    await click($('[data-section="keys"]')!);
    expect(hoisted.threw).toContain("keys");
    expect(failed()).not.toBeNull();
    broken.delete("about");
    await click($('[data-section="about"]')!);
    expect($("[data-testid=about]")).not.toBeNull();
  });
});

describe("a section that throws in tenant settings", () => {
  it("leaves the rail usable and resets on another section or tenant", async () => {
    broken.add("acme/limits");
    act(() => useSettingsUI.getState().openTenantSettings("limits"));
    await render(<TenantDialog />);
    expect(failed()).not.toBeNull();

    await click(rail(t("limits.tenant_tab")));
    expect($("[data-testid=scope]")?.textContent).toBe("acme/limit-board");

    await click(rail(t("tenant.tab_limits")));
    expect(failed()).not.toBeNull();
    const picker = $(".tenant-picker") as HTMLSelectElement;
    await act(async () => {
      picker.value = "beta";
      picker.dispatchEvent(new Event("change", { bubbles: true }));
    });
    expect($("[data-testid=scope]")?.textContent).toBe("beta/limits");
  });

  it("resets when only the member changes", async () => {
    broken.add("acme/members/ann");
    act(() => useSettingsUI.getState().openTenantSettings("members"));
    await render(<TenantDialog />);
    await click($("[data-member=ann]")!);
    expect(failed()).not.toBeNull();
    await click(rail(t("tenant.tab_members")));
    expect(failed()).toBeNull();
    await click($("[data-member=bob]")!);
    expect($("[data-testid=scope]")?.textContent).toBe("acme/members/bob");
  });

  it("does not remount a working section when the tenant changes", async () => {
    act(() => useSettingsUI.getState().openTenantSettings("limits"));
    await render(<TenantDialog />);
    const before = hoisted.scopeMounts;
    const picker = $(".tenant-picker") as HTMLSelectElement;
    await act(async () => {
      picker.value = "beta";
      picker.dispatchEvent(new Event("change", { bubbles: true }));
    });
    expect($("[data-testid=scope]")?.textContent).toBe("beta/limits");
    expect(hoisted.scopeMounts).toBe(before);
  });
});

describe("a section that throws in Admin", () => {
  it("leaves the rail usable and resets on another section", async () => {
    broken.add("brand");
    rememberAdminPlace({ root: "brand", scope: null, scopeSection: "limits" });
    await render(<AdminTab />);
    expect(failed()).not.toBeNull();
    await click(rail(t("admin.tenants_list")));
    expect(failed()).toBeNull();
    expect($(".settings-content")?.textContent).toContain("Beta");
  });

  it("resets when only the member changes", async () => {
    broken.add("acme/members/ann");
    rememberAdminPlace({ root: "tenants", scope: "acme", scopeSection: "members" });
    await render(<AdminTab />);
    await click($("[data-member=ann]")!);
    expect(failed()).not.toBeNull();
    await click(rail(t("tenant.tab_members")));
    expect(failed()).toBeNull();
    await click($("[data-member=bob]")!);
    expect($("[data-testid=scope]")?.textContent).toBe("acme/members/bob");
  });

  it("resets when another tenant is chosen", async () => {
    broken.add("acme/limits");
    rememberAdminPlace({ root: "tenants", scope: "acme", scopeSection: "limits" });
    await render(<AdminTab />);
    expect(failed()).not.toBeNull();
    await click($(".admin-rail-back")!);
    expect(failed()).toBeNull();
    const beta = Array.from(document.querySelectorAll<HTMLElement>(".settings-content button")).find((b) =>
      b.textContent?.includes("Beta"),
    )!;
    await click(beta);
    expect($("[data-testid=scope]")?.textContent).toBe("beta/limits");
  });
});

describe("the chosen rail item", () => {
  it("is in sight when personal settings open on it", async () => {
    act(() => useSettingsUI.getState().openSettings("about"));
    await render(<SettingsDialog />);
    expect(chosenInSight()).toBe(true);
    expect($(".settings-rail")!.scrollTop).toBeGreaterThan(0);
  });

  it("is in sight when tenant settings open on it, and after another choice", async () => {
    act(() => useSettingsUI.getState().openTenantSettings("memo-queues"));
    await render(<TenantDialog />);
    expect(chosenInSight()).toBe(true);
    expect($(".settings-rail")!.scrollTop).toBeGreaterThan(0);
    await click(rail(t("tenant.tab_limits")));
    expect(chosenInSight()).toBe(true);
  });

  it("is in sight in Admin, at the root and inside a tenant", async () => {
    rememberAdminPlace({ root: "audit", scope: null, scopeSection: "limits" });
    await render(<AdminTab />);
    expect(chosenInSight()).toBe(true);
    expect($(".settings-rail")!.scrollTop).toBeGreaterThan(0);
    act(() => root?.unmount());
    host?.remove();

    rememberAdminPlace({ root: "tenants", scope: "acme", scopeSection: "memo-queues" });
    await render(<AdminTab />);
    expect(chosenInSight()).toBe(true);
    expect($(".settings-rail")!.scrollTop).toBeGreaterThan(0);
  });
});
