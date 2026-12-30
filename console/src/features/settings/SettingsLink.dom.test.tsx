// ?settings=<id> beside the two sign-in returns, which read the same query string.
import { StrictMode, act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const toast = vi.fn();
let expired = false;
vi.mock("../../core/api/client.ts", async (importActual) => ({
  ...(await importActual<typeof import("../../core/api/client.ts")>()),
  api: () => Promise.resolve({}),
  apiJSON: () => Promise.resolve({}),
}));
vi.mock("../../ui/ToastProvider.tsx", () => ({ useToast: () => toast }));
vi.mock("../../core/auth/authExpired.ts", async (importActual) => ({
  ...(await importActual<typeof import("../../core/auth/authExpired.ts")>()),
  isAuthExpired: () => expired,
}));

const { SettingsLink } = await import("./SettingsLink.tsx");
const { McpOAuthReturn } = await import("./mcp/McpOAuthReturn.tsx");
const { TeamsOAuthReturn } = await import("./chat/TeamsOAuthReturn.tsx");
const { setTeamsSameTab } = await import("./chat/teamsReturn.ts");
const { useSettingsUI } = await import("./store.ts");

let root: Root;
let host: HTMLDivElement;

async function load(url: string, ready = true) {
  window.history.replaceState({ kept: true }, "", url);
  await act(async () =>
    root.render(
      <StrictMode>
        <McpOAuthReturn booted />
        <TeamsOAuthReturn booted />
        <SettingsLink ready={ready} />
      </StrictMode>,
    ),
  );
}
const state = () => useSettingsUI.getState();
const url = () => window.location.pathname + window.location.search + window.location.hash;
const button = (text: RegExp) => [...host.querySelectorAll("button")].find((b) => text.test(b.textContent ?? ""))!;

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  expired = false;
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  act(() => state().closeSettings());
  act(() => state().closeTenantSettings());
  host.remove();
  toast.mockClear();
  setTeamsSameTab(false);
  window.history.replaceState(null, "", "/");
});

describe("SettingsLink", () => {
  it("opens the item once and takes only its parameter out of the URL", async () => {
    await load("/?tenant=a&settings=display.theme#x");
    expect(state()).toMatchObject({ settingsOpen: true, settingsSection: "display", settingsItem: { id: "display.theme" } });
    expect(url()).toBe("/?tenant=a#x");
    expect(window.history.state).toEqual({ kept: true });
  });

  it("opens an item of the tenant it names, and takes the tenant out of the URL too", async () => {
    await load("/?settings=tenant.mcp.servers&tenant=a&x=1");
    expect(state()).toMatchObject({ settingsOpen: false, tenantOpen: true, tenantSection: "mcp", orgItem: { id: "tenant.mcp.servers", slug: "a" } });
    expect(url()).toBe("/?x=1");
  });

  it("does nothing without the parameter", async () => {
    await load("/?tenant=a");
    expect(state().settingsOpen).toBe(false);
    expect(url()).toBe("/?tenant=a");
  });

  it("waits until the tenant is known", async () => {
    await load("/?settings=display.theme", false);
    expect(state().settingsOpen).toBe(false);
    expect(url()).toBe("/?settings=display.theme");
  });

  it("stays in the URL while signed out, which signing in again returns to", async () => {
    expired = true;
    await load("/?settings=display.theme");
    expect(state().settingsOpen).toBe(false);
    expect(url()).toBe("/?settings=display.theme");
  });
});

describe("with a sign-in return in the same URL", () => {
  it("leaves the Teams return its notice, and opens the item", async () => {
    setTeamsSameTab(true);
    await load("/?teams_oauth=ok&settings=display.theme");
    expect(toast).toHaveBeenCalledTimes(1);
    expect(state()).toMatchObject({ settingsOpen: true, settingsSection: "display", settingsItem: { id: "display.theme" } });
    expect(url()).toBe("/");
  });

  it("leaves the MCP return its card, and keeps the item open under it", async () => {
    await load("/?settings=display.theme&mcp_oauth=failed&server=s1&reason=state_expired");
    expect(host.querySelector('[data-testid="mcp-oauth-return"]')).not.toBeNull();
    expect(url()).toBe("/");
    act(() => button(/console|コンソール|Console/i).click());
    expect(host.querySelector('[data-testid="mcp-oauth-return"]')).toBeNull();
    expect(state()).toMatchObject({ settingsOpen: true, settingsSection: "display" });
  });

  it("does not change either return when there is no link", async () => {
    setTeamsSameTab(true);
    await load("/?teams_oauth=ok");
    expect(state()).toMatchObject({ settingsOpen: true, settingsSection: "chat", settingsItem: null });
    act(() => state().closeSettings());
    act(() => root.unmount());
    root = createRoot(host);
    await load("/?mcp_oauth=failed&server=s1&reason=state_expired");
    act(() => button(/console|コンソール|Console/i).click());
    expect(state()).toMatchObject({ settingsOpen: true, settingsSection: "mcp" });
  });
});
