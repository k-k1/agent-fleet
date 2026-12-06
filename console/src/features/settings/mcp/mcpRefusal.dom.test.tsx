// A server that reads "Connected" can still be refused by the upstream (#5445): the row says why, in
// words from a closed set, and the connection test reports a refusal of its authenticated call.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

let status: Record<string, unknown> = {};
vi.mock("../../../core/api/client.ts", async (importActual) => ({
  ...(await importActual<typeof import("../../../core/api/client.ts")>()),
  api: async () => ({ serverId: "mcp-1", ...status }),
  apiJSON: async () => ({}),
}));
vi.mock("../../../ui/ConfirmProvider.tsx", () => ({ useConfirm: () => async () => true }));
vi.mock("../../../ui/ToastProvider.tsx", () => ({ useToast: () => () => {} }));

const { ServerRow, ProbeView } = await import("./mcpServerRow.tsx");
const { setLocale } = await import("../../../lib/i18n/index.ts");
import type { McpServer, ProbeResult } from "./mcpWire.ts";

let root: Root, host: HTMLDivElement;
beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  setLocale("ja");
});

const server: McpServer = {
  id: "mcp-1", name: "docs", origin: "tenant", transport: "http", url: "https://docsmcp.googleapis.com/mcp/v1self",
  auth: "oauth", enabled: true, targets: { assistant: true, session: true }, editable: false, ready: true,
};
const mount = async (locale: "en" | "ja" = "en", probe?: ProbeResult) => {
  setLocale(locale);
  await act(async () =>
    root.render(<ServerRow s={server} probe={probe} egress={null} onProposed={() => {}} onEdit={() => {}} onTest={() => {}} onToggle={() => {}} onDelete={() => {}} onEnterSecrets={() => {}} />),
  );
  await act(async () => {});
};
const note = () => host.querySelector('[data-testid="mcp-refusal"]');

describe("the row of a refused server", () => {
  it("says which API to enable, next to the Connected state", async () => {
    status = { state: "connected", lastRefusal: { kind: "service_disabled", service: "docsmcp.googleapis.com", at: 1893456000 } };
    await mount();
    expect(host.querySelector('[data-testid="mcp-oauth-panel"]')!.getAttribute("data-state")).toBe("connected");
    expect(note()!.textContent).toContain("docsmcp.googleapis.com");
    expect(note()!.textContent).toContain("not enabled in the Cloud project");
  });

  it("says a permission the tenant does not distribute is needed, and offers nothing", async () => {
    status = { state: "connected", lastRefusal: { kind: "scope_not_distributed", at: 1 } };
    await mount();
    expect(note()!.textContent).toContain("does not distribute");
    expect(Array.from(host.querySelectorAll("button")).some((b) => b.textContent?.trim() === "Approve the extra permission")).toBe(false);
  });

  it("offers no approval next to a permission the tenant does not distribute, even with an earlier step-up", async () => {
    status = { state: "needs_more_permission", stepUpScope: "s:a", lastRefusal: { kind: "scope_not_distributed", at: 1 } };
    await mount();
    expect(note()!.textContent).toContain("does not distribute");
    expect(host.querySelector('[data-testid="mcp-oauth-panel"]')!.getAttribute("data-state")).toBe("connected");
    expect(Array.from(host.querySelectorAll("button")).some((b) => b.textContent?.trim() === "Approve the extra permission")).toBe(false);
  });

  it("says which permission the sign-in lacks", async () => {
    status = { state: "connected", lastRefusal: { kind: "insufficient_scope", scope: "gmail.modify", at: 1 } };
    await mount();
    expect(note()!.textContent).toContain("lacks gmail.modify");
  });

  it("is in Japanese too, and shows nothing for no refusal or an unknown kind", async () => {
    status = { state: "connected", lastRefusal: { kind: "service_disabled", service: "slides.googleapis.com", at: 1 } };
    await mount("ja");
    expect(note()!.textContent).toContain("slides.googleapis.com");
    expect(note()!.textContent).toContain("有効になっていません");
    act(() => root.unmount());
    root = createRoot(host);
    status = { state: "connected", lastRefusal: { kind: "<script>", at: 1 } };
    await mount();
    expect(note()).toBeNull();
  });
});

describe("a refused server is not drawn as a working one", () => {
  const panel = () => host.querySelector('[data-testid="mcp-oauth-panel"]')!;
  const signInAgain = () =>
    Array.from(host.querySelectorAll("button")).find((b) => b.textContent?.trim() === "Sign in again") as HTMLButtonElement | undefined;

  it("marks the card, keeps the state, and holds the note inside the card", async () => {
    status = { state: "connected", lastRefusal: { kind: "insufficient_scope", at: 1 } };
    await mount();
    expect(panel().getAttribute("data-state")).toBe("connected");
    expect(panel().getAttribute("data-refused")).toBe("insufficient_scope");
    expect(panel().className).toContain("mcp-oauth-refused");
    expect(panel().querySelector('[data-testid="mcp-oauth-flag"]')!.textContent).toContain("Needs attention");
    expect(panel().contains(note())).toBe(true);
    expect(host.querySelectorAll('[data-testid="mcp-refusal"]').length).toBe(1);
  });

  it("makes Sign in again the primary action for a missing permission only", async () => {
    status = { state: "connected", lastRefusal: { kind: "insufficient_scope", at: 1 } };
    await mount();
    expect(signInAgain()!.className).toContain("primary");
    for (const kind of ["service_disabled", "permission_denied", "scope_not_distributed"]) {
      act(() => root.unmount());
      root = createRoot(host);
      status = { state: "connected", lastRefusal: { kind, at: 1 } };
      await mount();
      expect(panel().className).toContain("mcp-oauth-refused");
      expect(signInAgain()!.className).toContain("ghost");
    }
  });

  it("offers no re-consent where the state was only drawn as connected over a pending step-up", async () => {
    // Raw needs_more_permission hidden behind a tenant refusal: a plain start would carry that scope.
    status = { state: "needs_more_permission", stepUpScope: "s:a", lastRefusal: { kind: "scope_not_distributed", at: 1 } };
    await mount();
    expect(panel().getAttribute("data-state")).toBe("connected");
    expect(signInAgain()).toBeUndefined();
  });

  it("is plain when nothing was refused, and says so in Japanese", async () => {
    status = { state: "connected" };
    await mount();
    expect(panel().className).not.toContain("mcp-oauth-refused");
    expect(panel().hasAttribute("data-refused")).toBe(false);
    expect(panel().querySelector('[data-testid="mcp-oauth-flag"]')).toBeNull();
    act(() => root.unmount());
    root = createRoot(host);
    status = { state: "connected", lastRefusal: { kind: "insufficient_scope", at: 1 } };
    await mount("ja");
    expect(panel().querySelector('[data-testid="mcp-oauth-flag"]')!.textContent).toContain("要対応");
  });
});

describe("a step-up whose scope names are not published", () => {
  it("still offers the approval, and shows only the names the status carries", async () => {
    // The Agent publishes the names it can vouch for; the rest of what the server asked for stays with it.
    status = { state: "needs_more_permission", scopes: ["mcp:read"], stepUpScope: "mcp:read" };
    await mount();
    const approve = Array.from(host.querySelectorAll("button")).find((b) => b.textContent?.trim() === "Approve the extra permission") as HTMLButtonElement;
    expect(approve.disabled).toBe(false);
    expect(host.textContent).toContain("mcp:read");
    expect(host.textContent).not.toContain("evil.example");
    act(() => root.unmount());
    root = createRoot(host);
    status = { state: "needs_more_permission" }; // nothing publishable
    await mount();
    const again = Array.from(host.querySelectorAll("button")).find((b) => b.textContent?.trim() === "Approve the extra permission") as HTMLButtonElement;
    expect(again.disabled).toBe(false);
    expect(host.querySelector('[data-testid="mcp-oauth-panel"]')!.textContent).toContain("?");
  });
});

describe("an earlier test result and the latest refusal", () => {
  const oauthRequired: ProbeResult = { ok: false, toolCount: 0, elapsedMs: 5, error: "OAuth required", code: "oauth_required", oauth: { required: true, servers: [] } };
  const probeSignIn = () => host.querySelector('[data-testid="mcp-oauth-probe"] button');

  it("offers no sign-in from the test result once the latest refusal is for a permission the tenant does not distribute", async () => {
    status = { state: "connected", lastRefusal: { kind: "scope_not_distributed", at: 1 } };
    await mount("en", oauthRequired);
    expect(host.querySelector('[data-testid="mcp-oauth-probe"]')).toBeTruthy(); // the result itself stays
    expect(probeSignIn()).toBeNull();
  });

  it("still offers it when there is no such refusal", async () => {
    status = { state: "not_signed_in" };
    await mount("en", oauthRequired);
    expect(probeSignIn()).toBeTruthy();
  });
});

describe("the connection test", () => {
  it("reports a refusal of the authenticated call next to the listed tools", async () => {
    setLocale("en");
    await act(async () =>
      root.render(
        <ProbeView probe={{ ok: true, toolCount: 3, elapsedMs: 5, serverName: "Docs", refusal: { kind: "service_disabled", service: "docsmcp.googleapis.com", at: 1 } }} />,
      ),
    );
    expect(host.querySelector('[data-testid="mcp-probe-refusal"]')!.textContent).toContain("docsmcp.googleapis.com");
    expect(host.textContent).toContain("Docs");
  });
});
