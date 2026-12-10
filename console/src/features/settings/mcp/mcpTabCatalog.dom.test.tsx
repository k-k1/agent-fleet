// The MCP tab offers the catalog only where the deployment has it on, and asks for the daily check
// of the member's definitions added from it only when there are some.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

const calls: string[] = [];
let info: unknown;
let servers: unknown[];
vi.mock("../../../core/api/client.ts", async (importActual) => ({
  ...(await importActual<typeof import("../../../core/api/client.ts")>()),
  api: async (path: string) => {
    calls.push("GET " + path);
    if (path === "api/mcp-servers") return { servers };
    if (path === "api/mcp-catalog") return info;
    return {};
  },
  apiJSON: async (path: string, method: string) => {
    calls.push(method + " " + path);
    if (path === "api/mcp-catalog/status")
      return { refs: [{ id: "c1", name: "com.notion/mcp", version: "1.0.0", remoteIndex: 0, state: "checked", status: "missing" }] };
    return {};
  },
}));
vi.mock("../../../ui/ToastProvider.tsx", () => ({ useToast: () => () => {} }));
vi.mock("../../../ui/ConfirmProvider.tsx", () => ({ useConfirm: () => async () => true }));

const { McpTab } = await import("./McpTab.tsx");
const { useWorkspaceStore } = await import("../../../core/store/workspace.ts");
const { setLocale } = await import("../../../lib/i18n/index.ts");

const fromCatalog = {
  id: "c1", name: "notion-mcp", origin: "user", transport: "http", url: "https://mcp.notion.com/mcp", enabled: true,
  targets: { assistant: false, session: true }, editable: true, ready: true,
  catalogRef: { registry: "https://registry.modelcontextprotocol.io", name: "com.notion/mcp", version: "1.0.0", remoteIndex: 0, url: "https://mcp.notion.com/mcp" },
};
const plain = { ...fromCatalog, id: "p1", name: "plain", catalogRef: undefined };

let root: Root, host: HTMLDivElement;
beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  calls.length = 0;
  setLocale("en");
  useWorkspaceStore.setState({ state: "running" } as never);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  setLocale("ja");
});

async function mount() {
  await act(async () => root.render(<McpTab />));
  await act(async () => {});
  await act(async () => {});
}
const toggle = () => Array.from(host.querySelectorAll("button")).find((b) => b.textContent?.includes("Add from the MCP catalog"));

describe("the catalog on the MCP tab", () => {
  it("is offered where it is on, opens in place, and the check's notice reaches the definition's row", async () => {
    info = { enabled: true, policy: "own-domain", policyIsDefault: false };
    servers = [fromCatalog, plain];
    await mount();
    expect(calls.filter((c) => c === "POST api/mcp-catalog/status")).toHaveLength(1);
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
    expect(calls).not.toContain("POST api/mcp-catalog/status");
    // The plain form stays: the catalog is no boundary.
    expect(Array.from(host.querySelectorAll("button")).some((b) => b.textContent?.includes("Add MCP server"))).toBe(true);
  });

  it("asks for no check when no definition came from the catalog", async () => {
    info = { enabled: true, policy: "official", policyIsDefault: true };
    servers = [plain];
    await mount();
    expect(toggle()).toBeDefined();
    expect(calls).not.toContain("POST api/mcp-catalog/status");
  });
});
