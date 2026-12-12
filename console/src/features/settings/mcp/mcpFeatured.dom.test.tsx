// The featured list (ADR 0150 decision 4) in the Console: the admin card shows the held list, the
// publication and its change set, applies the reviewed publication over the reviewed list, reads
// again after a refusal, takes a list in and switches the automatic apply; a member sees the held
// list above the catalog search, rendered by the catalog's own rows.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

const calls: { path: string; method: string; body?: unknown }[] = [];
let replies: Record<string, (body: unknown) => unknown> = {};

vi.mock("../../../core/api/client.ts", async () => {
  const actual = await vi.importActual<typeof import("../../../core/api/client.ts")>("../../../core/api/client.ts");
  const route = async (path: string, method: string, body?: unknown) => {
    calls.push({ path, method, body });
    const f = replies[method + " " + path];
    if (!f) throw new Error("unexpected call " + method + " " + path);
    return f(body);
  };
  return { ...actual, api: (path: string) => route(path, "GET"), apiJSON: (path: string, method: string, body?: unknown) => route(path, method, body) };
});
vi.mock("../../../ui/ToastProvider.tsx", () => ({ useToast: () => () => {} }));

const { FeaturedCard } = await import("./mcpFeaturedAdmin.tsx");
const { McpCatalog } = await import("./McpCatalog.tsx");
const { setLocale } = await import("../../../lib/i18n/index.ts");

const BASE = "api/admin/tenants/sales/mcp-catalog-featured";
const remote = (name: string, version: string, extra: object = {}) => ({
  name, version, title: name, remoteIndex: 0, url: `https://${name}.example/mcp`, tier: "first-party", listedBy: {}, ...extra,
});
const heldView = (extra: object = {}) => ({
  tenant: "sales", served: true, autoApply: false, pending: false,
  held: { digest: "d-old", generatedAt: "2026-12-01T00:00:00Z", specVersion: "1", prominenceList: "x", appliedAt: "2026-12-02T00:00:00Z", appliedBy: "admin-1", remotes: [remote("a", "1")] },
  publication: { digest: "d-old", generatedAt: "2026-12-01T00:00:00Z", fetchedAt: "2026-12-01T01:00:00Z" },
  fetch: { attemptAt: "2026-12-01T01:00:00Z" },
  ...extra,
});
const pendingView = () =>
  heldView({
    pending: true,
    publication: { digest: "d-new", generatedAt: "2026-12-10T00:00:00Z", fetchedAt: "2026-12-10T01:00:00Z" },
    changes: {
      added: [remote("b", "2")],
      removed: [remote("c", "1")],
      changed: [{ before: remote("a", "1"), after: remote("a", "1", { tier: "warning" }), tier: true, urlMayHaveChanged: true }],
    },
  });

let root: Root, host: HTMLDivElement;
beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  calls.length = 0;
  replies = {};
  setLocale("en");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  setLocale("ja");
});
const settle = async () => {
  for (let i = 0; i < 4; i++) await act(async () => {});
};
const text = () => document.body.textContent || "";
const button = (label: string) =>
  Array.from(document.body.querySelectorAll("button")).find((b) => (b.textContent || "").trim() === label) as HTMLButtonElement | undefined;
const click = async (b: HTMLElement | null | undefined) => {
  expect(b).toBeTruthy();
  await act(async () => b!.dispatchEvent(new MouseEvent("click", { bubbles: true })));
  await settle();
};
const sent = (method: string, path: string) => calls.filter((c) => c.method === method && c.path === path).map((c) => c.body);
const card = async () => {
  await act(async () => root.render(<FeaturedCard slug="sales" />));
  await settle();
};

describe("the admin's featured card", () => {
  it("shows the change set and applies the reviewed publication over the reviewed list", async () => {
    replies["GET " + BASE] = () => pendingView();
    replies["POST " + BASE + "/apply"] = () => heldView({ held: { ...heldView().held, digest: "d-new" }, publication: pendingView().publication });
    await card();
    const ch = document.querySelector('[data-testid="mcp-featured-changes"]');
    expect(ch?.querySelector('[data-section="added"]')?.textContent).toContain("b");
    expect(ch?.querySelector('[data-section="removed"]')?.textContent).toContain("c");
    const kinds = Array.from(ch!.querySelectorAll('[data-section="changed"] [data-kind]')).map((e) => e.getAttribute("data-kind"));
    expect(kinds).toEqual(["url_maybe", "tier"]);
    const apply = button("Apply this list")!;
    await act(async () => {
      apply.dispatchEvent(new MouseEvent("click", { bubbles: true }));
      apply.dispatchEvent(new MouseEvent("click", { bubbles: true }));
    });
    await settle();
    expect(sent("POST", BASE + "/apply")).toEqual([{ publication: "d-new", base: "d-old" }]);
    expect(text()).toContain("Applied. Members see the new list.");
    expect(document.querySelector('[data-testid="mcp-featured-changes"]')).toBeNull();
  });

  it("applies the first list over none, and keeps the automatic apply off until one is held", async () => {
    replies["GET " + BASE] = () => ({ ...pendingView(), held: null, changes: { added: [remote("a", "1")], removed: null, changed: null } });
    replies["POST " + BASE + "/apply"] = () => heldView();
    await card();
    expect(text()).toContain("Review the list before members see it");
    const auto = document.querySelector('.mcp-featured-acts input[type="checkbox"]') as HTMLInputElement;
    expect(auto.disabled).toBe(true);
    await click(button("Apply this list"));
    expect(sent("POST", BASE + "/apply")).toEqual([{ publication: "d-new", base: "" }]);
    expect((document.querySelector('.mcp-featured-acts input[type="checkbox"]') as HTMLInputElement).disabled).toBe(false);
  });

  it("says a refused apply and reads the view again", async () => {
    let n = 0;
    replies["GET " + BASE] = () => (++n === 1 ? pendingView() : heldView({ pending: true, publication: { digest: "d-newer", generatedAt: "2026-12-11T00:00:00Z", fetchedAt: "" }, changes: { added: [remote("z", "9")], removed: null, changed: null } }));
    replies["POST " + BASE + "/apply"] = () => ({ error: { code: "mcp_catalog_featured_moved", message: "moved" } });
    await card();
    await click(button("Apply this list"));
    expect(text()).toContain("changed after you reviewed it");
    expect(document.querySelector('[data-section="added"]')?.textContent).toContain("z");
    await click(button("Apply this list"));
    expect(sent("POST", BASE + "/apply")[1]).toEqual({ publication: "d-newer", base: "d-old" });
  });

  it("takes a list in, switches the automatic apply, and says a failed fetch", async () => {
    replies["GET " + BASE] = () => heldView({ fetch: { attemptAt: "2026-12-11T00:00:00Z", error: "http-503" } });
    replies["POST " + BASE + "/fetch"] = () => heldView();
    replies["PUT " + BASE + "/auto"] = (b) => heldView({ autoApply: (b as { auto: boolean }).auto });
    await card();
    expect(document.querySelector("[data-fetch-error]")?.getAttribute("data-fetch-error")).toBe("http-503");
    await click(button("Check for a newer list now"));
    expect(sent("POST", BASE + "/fetch")).toHaveLength(1);
    await click(document.querySelector('.mcp-featured-acts input[type="checkbox"]') as HTMLElement);
    expect(sent("PUT", BASE + "/auto")).toEqual([{ auto: true }]);
    expect((document.querySelector('.mcp-featured-acts input[type="checkbox"]') as HTMLInputElement).checked).toBe(true);
  });

  it("offers no take-in with the catalog off, and says so", async () => {
    replies["GET " + BASE] = () => heldView({ served: false });
    await card();
    expect(text()).toContain("The catalog is turned off on this deployment");
    expect(button("Check for a newer list now")?.disabled).toBe(true);
  });
});

describe("the member's featured list", () => {
  const info = { enabled: true, policy: "official", policyIsDefault: false } as const;
  const okRemote = { index: 0, url: "https://a.example/mcp", badge: { kind: "official", organisation: "A" }, hidden: false, addable: true, hasVariables: false };
  it("shows the held list above the search, with the catalog's rows and add", async () => {
    replies["GET api/mcp-catalog/featured"] = () => ({
      policy: "official", policyIsDefault: false, held: true, generatedAt: "2026-12-01T00:00:00Z", leftOut: 2,
      items: [
        { name: "a", version: "1", title: "Alpha", status: "active", remote: okRemote },
        { name: "b", version: "2", title: "Beta", unavailable: true },
        { name: "c", version: "3", title: "Gamma", overBound: true },
      ],
    });
    await act(async () => root.render(<McpCatalog info={info as never} servers={[]} onAdded={() => {}} onClose={() => {}} />));
    await settle();
    const f = document.querySelector('[data-testid="mcp-featured"]')!;
    expect(f).toBeTruthy();
    expect(f.querySelector('[data-entry="a"] .mcp-catalog-remote button')?.textContent).toMatch(/^Add/);
    expect(f.querySelector('[data-entry="b"]')?.textContent).toContain("Could not be read from the MCP Registry now");
    expect(f.querySelector('[data-entry="c"]')?.textContent).toContain("longer than the catalog shows");
    expect(f.querySelector('[data-testid="mcp-featured-left-out"]')?.textContent).toContain("2 listed servers");
  });

  it("shows nothing when the tenant holds no list", async () => {
    replies["GET api/mcp-catalog/featured"] = () => ({ policy: "official", policyIsDefault: true, held: false, items: [], leftOut: 0 });
    await act(async () => root.render(<McpCatalog info={info as never} servers={[]} onAdded={() => {}} onClose={() => {}} />));
    await settle();
    expect(document.querySelector('[data-testid="mcp-featured"]')).toBeNull();
  });
});
