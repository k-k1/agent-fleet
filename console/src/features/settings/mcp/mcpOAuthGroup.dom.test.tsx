// One panel per shared sign-in (ADR 0146 decision 4, #5448): the members of a grant are shown under
// one panel, each row keeps only how it differs, and a sign-in refreshes every member at once.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

// A fake Agent: the registry, which servers the shared grant covers, and the status it derives.
interface Fake {
  servers: Record<string, any>[];
  granted: boolean;
  covers: string[];
  reads: string[];
}
let fake: Fake;
const statusOf = (id: string) => {
  const s = fake.servers.find((x) => x.id === id)!;
  const peers = fake.servers.filter((x) => x.id !== id && x.enabled && x.group === s.group && s.group);
  const group = s.group && peers.length > 0 ? s.group : undefined;
  if (!fake.granted) return { serverId: id, state: "not_signed_in", grantGroup: group };
  if (!s.group) return { serverId: id, state: "not_signed_in" };
  const covered = fake.covers.includes(id);
  return {
    serverId: id,
    state: covered ? "connected" : "needs_more_permission",
    setChange: !covered || undefined,
    stepUpScope: covered ? undefined : "s:new",
    scopes: ["s:a"],
    issuer: "https://as.example.com",
    grantGroup: group,
  };
};
vi.mock("../../../core/api/client.ts", async (importActual) => ({
  ...(await importActual<typeof import("../../../core/api/client.ts")>()),
  api: async (path: string) => {
    if (path === "api/mcp-servers") return { servers: fake.servers.map(({ group: _g, ...s }) => s) };
    const m = /^api\/mcp-servers\/([^/]+)\/oauth$/.exec(path);
    if (m) {
      fake.reads.push(m[1]!);
      return statusOf(m[1]!);
    }
    return {};
  },
  apiJSON: async (path: string) => {
    if (path.endsWith("/oauth/start")) return { authorize_url: "https://as.example.com/authorize", issuer: "https://as.example.com", registration: "tenant" };
    return {};
  },
  rawJSON: async (path: string, _m: string, body: { enabled: boolean }) => {
    const id = decodeURIComponent(path.split("/")[2]!);
    fake.servers.find((x) => x.id === id)!.enabled = body.enabled;
    return { ok: true, status: 200, json: async () => ({}) };
  },
}));
vi.mock("../../../ui/ToastProvider.tsx", () => ({ useToast: () => vi.fn() }));
vi.mock("../../../ui/ConfirmProvider.tsx", () => ({ useConfirm: () => async () => true }));

const { McpTab } = await import("./McpTab.tsx");
const { useWorkspaceStore } = await import("../../../core/store/workspace.ts");
const { setLocale } = await import("../../../lib/i18n/index.ts");

const def = (id: string, over: Record<string, unknown> = {}) => ({
  id, name: id, label: id.toUpperCase(), origin: "tenant", transport: "http", url: `https://${id}.example.com/mcp`,
  auth: "oauth", enabled: true, targets: { assistant: true, session: true }, editable: false, ready: true, group: "g1", ...over,
});

let root: Root, host: HTMLDivElement;
const tab = { closed: false, close: vi.fn(), location: { href: "" }, opener: null };
beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  fake = { servers: [def("a"), def("b"), def("solo", { group: "" })], granted: false, covers: [], reads: [] };
  vi.stubGlobal("open", vi.fn(() => tab));
  setLocale("en");
  useWorkspaceStore.setState({ state: "running" } as never);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

const settle = async () => {
  await act(async () => {});
  await act(async () => {});
};
const mount = async () => {
  await act(async () => root.render(<McpTab />));
  await settle();
};
const q = (sel: string) => Array.from(host.querySelectorAll<HTMLElement>(sel));
const button = (scope: ParentNode, label: string) =>
  Array.from(scope.querySelectorAll("button")).find((b) => (b.textContent || "").trim() === label) as HTMLButtonElement;
const click = async (b: HTMLElement) => {
  expect(b).toBeTruthy();
  await act(async () => b.dispatchEvent(new MouseEvent("click", { bubbles: true })));
  await settle();
};
const rows = () => q("li.mcp-item");
const rowOf = (name: string) => rows().find((r) => r.querySelector(".mcp-title")?.textContent === name)!;

describe("a shared sign-in", () => {
  it("is one panel above its members; a server outside any group keeps its own", async () => {
    await mount();
    expect(q('[data-testid="mcp-oauth-group-panel"]')).toHaveLength(1);
    expect(q('[data-testid="mcp-oauth-group-panel"]')[0]!.textContent).toContain("A, B");
    // Only the lone server has a per-row panel.
    const own = q('[data-testid="mcp-oauth-panel"]');
    expect(own).toHaveLength(1);
    expect(rowOf("SOLO").contains(own[0]!)).toBe(true);
    // The member rows keep their URL and their own buttons, and say nothing of the sign-in.
    expect(rowOf("A").textContent).toContain("https://a.example.com/mcp");
    expect(rowOf("A").textContent).not.toContain("Not signed in");
    expect(rowOf("A").querySelector('[data-testid="mcp-oauth-row-diff"]')).toBeNull();
  });

  it("signing in on the group updates the panel and every member row without a remount", async () => {
    fake.granted = true;
    fake.covers = ["a"]; // b joined the group after the sign-in
    await mount();
    const panel = () => q('[data-testid="mcp-oauth-group-panel"]')[0]!;
    expect(panel().getAttribute("data-state")).toBe("connected");
    const rowB = rowOf("B");
    expect(rowB.querySelector('[data-testid="mcp-oauth-row-diff"]')!.textContent).toContain("Not covered by this sign-in");
    expect(rowOf("A").querySelector('[data-testid="mcp-oauth-row-diff"]')).toBeNull();

    // The fix on b's row asks for the permission; the sign-in finishes in the other tab.
    await click(button(rowB, "Approve the extra permission"));
    fake.covers = ["a", "b"];
    fake.reads.length = 0;
    await act(async () => window.dispatchEvent(new Event("focus")));
    await settle();

    expect(rowOf("B")).toBe(rowB); // the same element: not remounted
    expect(rowB.querySelector('[data-testid="mcp-oauth-row-diff"]')).toBeNull();
    expect(panel().getAttribute("data-state")).toBe("connected");
    expect(fake.reads).toEqual(expect.arrayContaining(["a", "b"]));
  });

  it("disconnecting from the group panel refreshes the panel and all rows with one action", async () => {
    fake.granted = true;
    fake.covers = ["a", "b"];
    await mount();
    expect(q('[data-testid="mcp-oauth-group-panel"]')[0]!.getAttribute("data-state")).toBe("connected");
    fake.granted = false;
    fake.reads.length = 0;
    await click(button(q('[data-testid="mcp-oauth-group-panel"]')[0]!, "Disconnect"));
    expect(q('[data-testid="mcp-oauth-group-panel"]')[0]!.getAttribute("data-state")).toBe("not_signed_in");
    expect(new Set(fake.reads)).toEqual(new Set(["a", "b"]));
  });

  it("a member that is switched off leaves the group and the last two fall back to their own panels", async () => {
    await mount();
    expect(q('[data-testid="mcp-oauth-group-panel"]')).toHaveLength(1);
    await click(button(rowOf("B"), "Disable"));
    // a has no enabled peer now, b is a lone disabled member: no group, each row has its panel.
    expect(q('[data-testid="mcp-oauth-group-panel"]')).toHaveLength(0);
    expect(q('[data-testid="mcp-oauth-panel"]')).toHaveLength(3);
    await click(button(rowOf("B"), "Enable"));
    expect(q('[data-testid="mcp-oauth-group-panel"]')).toHaveLength(1);
    expect(q('[data-testid="mcp-oauth-panel"]')).toHaveLength(1);
  });

  it("a disabled member stays in the group while the group has two enabled ones", async () => {
    fake.servers.push(def("c", { enabled: false }));
    await mount();
    expect(q('[data-testid="mcp-oauth-group-panel"]')[0]!.textContent).toContain("A, B, C");
    expect(rowOf("C").className).toContain("mcp-item--off");
    expect(rowOf("C").querySelector('[data-testid="mcp-oauth-panel"]')).toBeNull();
  });
});
