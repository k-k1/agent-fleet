// The Teams connection (ADR 0154). Pinned: a sign-in that came back is not a connection until the
// member confirms the account shown, and the card is not drawn while the tenant has no app.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { t } from "../../../lib/i18n/index.ts";

const apiMock = vi.fn();
const apiJSONMock = vi.fn();
vi.mock("../../../core/api/client.ts", () => ({
  api: (...a: unknown[]) => apiMock(...a),
  apiJSON: (...a: unknown[]) => apiJSONMock(...a),
  raw: vi.fn(async () => ({ ok: true })),
  errText: (e: unknown) => String(e),
  getTenant: () => "",
  setTenant: () => {},
}));

const { ChatTab } = await import("./ChatTab.tsx");
const { TeamsOAuthReturn } = await import("./TeamsOAuthReturn.tsx");
const { useWorkspaceStore } = await import("../../../core/store/workspace.ts");
const { ToastProvider } = await import("../../../ui/ToastProvider.tsx");
const { ConfirmProvider } = await import("../../../ui/ConfirmProvider.tsx");

let root: Root;
let host: HTMLDivElement;
let teams: unknown;
let configured: boolean;

const flush = () => act(async () => void (await vi.advanceTimersByTimeAsync(0)));
async function render(node = <ChatTab />) {
  await act(async () => {
    root.render(
      <ToastProvider>
        <ConfirmProvider>{node}</ConfirmProvider>
      </ToastProvider>,
    );
  });
  await flush();
}
const button = (text: string) => [...document.querySelectorAll("button")].find((b) => b.textContent === text);
const PENDING = { connected: false, pending: { signInId: "s-1", account: { name: "Alice", username: "alice@example.com" } } };

beforeEach(() => {
  vi.useFakeTimers();
  teams = { connected: false };
  configured = true;
  apiMock.mockReset().mockImplementation(async (p: string) => (p === "api/git-oauth" ? { teams: { configured } } : { teams }));
  apiJSONMock.mockReset().mockResolvedValue({ connected: true });
  useWorkspaceStore.setState({ state: "running" });
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.useRealTimers();
  vi.restoreAllMocks();
  window.history.replaceState(null, "", "/");
});

describe("TeamsCard", () => {
  it("is not drawn while the tenant has no app", async () => {
    configured = false;
    await render();
    expect(host.textContent).not.toContain("Microsoft Teams");
  });

  it("offers the sign-in and shows the account to confirm once it comes back", async () => {
    const open = vi.spyOn(window, "open").mockReturnValue(null);
    apiJSONMock.mockResolvedValue({ authorize_url: "https://login.example.com/authorize" });
    await render();
    await act(async () => button(t("teams.connect"))!.click());
    expect(open).toHaveBeenCalledWith("https://login.example.com/authorize", "_blank", "noopener");
    expect(host.textContent).toContain(t("teams.waiting"));
    teams = PENDING;
    await act(async () => void (await vi.advanceTimersByTimeAsync(3000)));
    expect(host.textContent).toContain(t("teams.confirm_question", { account: "Alice · alice@example.com" }));
    expect(host.textContent).toContain(t("conn.disconnected"));
  });

  it("confirms exactly the sign-in it showed", async () => {
    teams = PENDING;
    await render();
    await act(async () => button(t("teams.confirm"))!.click());
    expect(apiJSONMock).toHaveBeenCalledWith("api/connections/teams/confirm", "POST", { signInId: "s-1" });
  });

  it("discards the wrong account without disconnecting", async () => {
    teams = { ...PENDING, connected: true, account: { name: "Bob" } };
    await render();
    expect(host.textContent).toContain(t("teams.confirm_replaces"));
    await act(async () => button(t("teams.discard"))!.click());
    expect(apiJSONMock.mock.calls).toEqual([["api/connections/teams/pending", "DELETE"]]);
  });

  it("does not show an ended sign-in as connected", async () => {
    teams = { connected: true, signInAgain: true, account: { name: "Bob" } };
    await render();
    expect(host.textContent).toContain(t("teams.sign_in_again"));
    expect(button(t("teams.reconnect"))).toBeTruthy();
  });
});

describe("TeamsOAuthReturn", () => {
  it.each([
    ["?teams_oauth=ok&keep=1", "teams.return_ok", "?keep=1"],
    ["?teams_oauth=failed&reason=admin_consent_required", "teams.return_admin_consent_required", ""],
    ["?teams_oauth=failed&reason=%3Cb%3Emade-up", "teams.return_failed", ""],
  ] as const)("reads %s", async (search, key, left) => {
    window.history.replaceState(null, "", "/" + search);
    await render(<TeamsOAuthReturn booted />);
    expect(host.textContent).toContain(t(key));
    expect(host.textContent).not.toContain("made-up");
    expect(window.location.search).toBe(left);
  });

  it("stays out of the way of any other URL", async () => {
    window.history.replaceState(null, "", "/?mcp_oauth=ok");
    await render(<TeamsOAuthReturn booted />);
    expect(document.querySelector('[data-testid="teams-oauth-return"]')).toBeNull();
    expect(window.location.search).toBe("?mcp_oauth=ok");
  });
});
