// The MCP tab offers the catalog only where the deployment has it on, asks for the daily check of the
// member's definitions added from it on every read that holds some (and once more when the last one
// is gone, which releases its claims), and lets a "no OAuth" catalog definition that now asks for a
// sign-in reach the confirmation of its new issuer.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

const calls: string[] = [];
let info: unknown;
let servers: unknown[];
let routes: Record<string, (body: unknown) => unknown> = {};
const confirms: { body?: unknown }[] = [];
vi.mock("../../../core/api/client.ts", async (importActual) => ({
  ...(await importActual<typeof import("../../../core/api/client.ts")>()),
  api: async (path: string) => {
    calls.push("GET " + path);
    if (path === "api/mcp-servers") return { servers, tenantFetchedAt: 1700000000 };
    if (path === "api/mcp-catalog") return info;
    const f = routes["GET " + path.split("?")[0]];
    return f ? f(undefined) : {};
  },
  apiJSON: async (path: string, method: string, body?: unknown) => {
    calls.push(method + " " + path);
    const f = routes[method + " " + path];
    if (f) return f(body);
    if (path === "api/mcp-catalog/status")
      return { refs: [{ id: "c1", name: "com.notion/mcp", version: "1.0.0", remoteIndex: 0, state: "checked", status: "missing" }] };
    return {};
  },
}));
vi.mock("../../../ui/ToastProvider.tsx", () => ({ useToast: () => () => {} }));
vi.mock("../../../ui/ConfirmProvider.tsx", () => ({
  useConfirm: () => async (o: { body?: unknown }) => {
    confirms.push(o);
    return true;
  },
}));

const { McpTab } = await import("./McpTab.tsx");
const { useWorkspaceStore } = await import("../../../core/store/workspace.ts");
const { setLocale } = await import("../../../lib/i18n/index.ts");

const ref = { registry: "https://registry.modelcontextprotocol.io", name: "com.notion/mcp", version: "1.0.0", remoteIndex: 0, url: "https://mcp.notion.com/mcp" };
const fromCatalog = {
  id: "c1", name: "notion-mcp", origin: "user", transport: "http", url: "https://mcp.notion.com/mcp", enabled: true,
  targets: { assistant: false, session: true }, editable: true, ready: true, catalogRef: ref,
};
const plain = { ...fromCatalog, id: "p1", name: "plain", catalogRef: undefined };

let root: Root, host: HTMLDivElement;
let tab: { closed: boolean; close: ReturnType<typeof vi.fn>; location: { href: string }; opener: unknown };
beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  calls.length = 0;
  confirms.length = 0;
  routes = {};
  setLocale("en");
  useWorkspaceStore.setState({ state: "running" } as never);
  tab = { closed: false, close: vi.fn(), location: { href: "" }, opener: {} };
  vi.stubGlobal("open", vi.fn(() => tab));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
  setLocale("ja");
});

const settle = async () => {
  await act(async () => {});
  await act(async () => {});
};
async function mount() {
  await act(async () => root.render(<McpTab />));
  await settle();
}
const toggle = () => Array.from(host.querySelectorAll("button")).find((b) => b.textContent?.includes("Add from the MCP catalog"));
const statusCalls = () => calls.filter((c) => c === "POST api/mcp-catalog/status").length;
const reloadList = async () => {
  // "Fetch tenant set" replaces the list the way a reload does, with the servers as they are now.
  routes["POST api/mcp-servers/tenant-refresh"] = () => ({ servers, tenantFetchedAt: 1700000000 });
  await act(async () => host.querySelector<HTMLButtonElement>(".mcp-tenant-bar button")!.click());
  await settle();
};

describe("the catalog on the MCP tab", () => {
  it("is offered where it is on, opens in place, and the check's notice reaches the definition's row", async () => {
    info = { enabled: true, policy: "own-domain", policyIsDefault: false };
    servers = [fromCatalog, plain];
    await mount();
    expect(statusCalls()).toBe(1);
    expect(host.querySelector('[data-note="missing"]')!.textContent).toContain("no longer has this version");
    await act(async () => toggle()!.click());
    expect(host.querySelector(".mcp-catalog")).not.toBeNull();
    expect(host.querySelector('[data-testid="mcp-catalog-policy"]')!.textContent).toContain("Official and the publisher's own domain");
    expect(toggle()).toBeUndefined();
  });

  it("is not offered, and nothing is asked of it, where the deployment has it off", async () => {
    info = { error: { code: "mcp_catalog_off", status: 404 } };
    servers = [fromCatalog];
    await mount();
    expect(toggle()).toBeUndefined();
    expect(statusCalls()).toBe(0);
    // The plain form stays: the catalog is no boundary.
    expect(Array.from(host.querySelectorAll("button")).some((b) => b.textContent?.includes("Add MCP server"))).toBe(true);
  });

  it("asks for no check when no definition came from the catalog, or only lost ones did", async () => {
    info = { enabled: true, policy: "official", policyIsDefault: true };
    servers = [plain, { ...fromCatalog, id: "l1", catalogRef: { ...ref, lost: true } }];
    await mount();
    expect(toggle()).toBeDefined();
    expect(statusCalls()).toBe(0);
  });

  it("asks again on a reload with the same definitions, and once more when the last one is gone", async () => {
    info = { enabled: true, policy: "official", policyIsDefault: true };
    servers = [fromCatalog];
    await mount();
    expect(statusCalls()).toBe(1);
    await reloadList();
    expect(statusCalls()).toBe(2);
    servers = [plain];
    await reloadList();
    expect(statusCalls()).toBe(3);
    await reloadList();
    expect(statusCalls()).toBe(3);
  });

  it("sends the release again on the next read when it failed, and stops once it went through", async () => {
    info = { enabled: true, policy: "official", policyIsDefault: true };
    servers = [fromCatalog];
    await mount();
    expect(statusCalls()).toBe(1);
    let answers = [{ error: { code: "http_502", status: 502 } }, { refs: [] }];
    routes["POST api/mcp-catalog/status"] = () => answers.shift();
    servers = [plain];
    await reloadList();
    expect(statusCalls()).toBe(2);
    await reloadList();
    expect(statusCalls()).toBe(3);
    answers = [];
    await reloadList();
    expect(statusCalls()).toBe(3);
  });

  it("lets a definition added without OAuth sign in from its row: the issuer is confirmed first, then the list is read again", async () => {
    info = { enabled: true, policy: "official", policyIsDefault: true };
    const noOAuth = { ...fromCatalog, catalogRef: { ...ref, noOAuth: true } };
    servers = [noOAuth];
    routes["POST api/mcp-servers/test"] = () => ({
      ok: false, toolCount: 0, elapsedMs: 5,
      oauth: { required: true, servers: [{ issuer: "https://login.notion.com", valid: true, registration: ["dcr"], s256: true }], selected: "https://login.notion.com" },
    });
    let starts = 0;
    routes["POST api/mcp-servers/c1/oauth/start"] = () =>
      ++starts === 1
        ? { error: { code: "catalog_issuer_changed", issuer: "https://login.notion.com", status: 409 } }
        : { authorize_url: "https://login.notion.com/authorize?x=1", issuer: "https://login.notion.com" };
    routes["GET api/mcp-catalog/verdict"] = () => ({
      registry: ref.registry, url: ref.url, index: 0, hasVariables: false, hidden: false, addable: true, status: "active",
      badge: { kind: "official", organisationName: "Notion" }, issuerHost: "login.notion.com", verdictAt: "2026-12-08T10:37:36Z",
    });
    routes["POST api/mcp-servers/catalog-issuer"] = () => {
      servers = [{ ...noOAuth, auth: "oauth", catalogRef: { ...ref, issuer: "https://login.notion.com" } }];
      return servers[0];
    };
    await mount();
    // Straight from the row, without running the stored test.
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="mcp-catalog-signin"] button')!.click());
    await settle();
    expect(calls).not.toContain("POST api/mcp-servers/test");
    expect(confirms).toHaveLength(1);
    expect(calls).toContain("POST api/mcp-servers/catalog-issuer");
    expect(starts).toBe(2);
    expect(tab.location.href).toBe("https://login.notion.com/authorize?x=1");
    expect(calls.filter((c) => c === "GET api/mcp-servers")).toHaveLength(2);
    // The list now has the definition as OAuth: its row shows it.
    expect(host.querySelector(".ssm-meta")!.textContent).toContain("OAuth");
    expect(host.querySelector('[data-testid="mcp-catalog-signin"]')).toBeNull();
  });

  it("offers the row's sign-in only on a catalog definition added without OAuth", async () => {
    info = { enabled: true, policy: "official", policyIsDefault: true };
    servers = [plain, { ...fromCatalog, auth: "oauth" }];
    await mount();
    expect(host.querySelector('[data-testid="mcp-catalog-signin"]')).toBeNull();
  });
});
