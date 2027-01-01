// The Teams connection (ADR 0154). Pinned: a sign-in that waits for the member is not a
// connection until they confirm the account shown, and the card is not drawn while the tenant has no app.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, StrictMode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { t } from "../../../lib/i18n/index.ts";
import { fmtDateTime } from "../../../lib/intl.ts";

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

const { ConnectTestPage } = await import("../../../test/ConnectTestPage.tsx");
const { TeamsOAuthReturn } = await import("./TeamsOAuthReturn.tsx");
const { setTeamsSameTab, takeTeamsSameTab } = await import("./teamsReturn.ts");
const { useWorkspaceStore } = await import("../../../core/store/workspace.ts");
const { ToastProvider } = await import("../../../ui/ToastProvider.tsx");
const { ConfirmProvider } = await import("../../../ui/ConfirmProvider.tsx");

let root: Root;
let host: HTMLDivElement;
let teams: unknown;
let configured: boolean;

type FakeChannel = { onmessage: ((e: { data: unknown }) => void) | null };
let channels: FakeChannel[] = [];
const posted = vi.fn();
class StubChannel implements FakeChannel {
  onmessage: FakeChannel["onmessage"] = null;
  constructor() {
    channels.push(this);
  }
  postMessage = (d: unknown) => posted(d);
  close = () => void (channels = channels.filter((c) => c !== this));
}
const fakeTab = () =>
  ({ location: { href: "about:blank" }, opener: {}, closed: false, close: vi.fn() }) as unknown as Window & { close: ReturnType<typeof vi.fn> };

const flush = () => act(async () => void (await vi.advanceTimersByTimeAsync(0)));
async function render(node = <ConnectTestPage id="teams" />) {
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
  channels = [];
  posted.mockReset();
  vi.stubGlobal("BroadcastChannel", StubChannel);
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
  vi.unstubAllGlobals();
  window.history.replaceState(null, "", "/");
});

describe("TeamsCard", () => {
  it("is not drawn while the tenant has no app", async () => {
    configured = false;
    await render();
    expect(button(t("teams.connect"))).toBeUndefined();
    expect(host.textContent).not.toContain(t("teams.unconfigured"));
  });

  it("offers the sign-in and shows the account to confirm once it comes back", async () => {
    const tab = fakeTab();
    const open = vi.spyOn(window, "open").mockReturnValue(tab);
    apiJSONMock.mockResolvedValue({ authorize_url: "https://login.example.com/authorize" });
    await render();
    await act(async () => button(t("teams.connect"))!.click());
    expect(open).toHaveBeenCalledWith("about:blank", "_blank");
    expect(tab.location.href).toBe("https://login.example.com/authorize");
    expect(tab.opener).toBeNull();
    expect(host.textContent).toContain(t("teams.waiting"));
    teams = PENDING;
    await act(async () => void (await vi.advanceTimersByTimeAsync(3000)));
    expect(host.textContent).toContain(t("teams.confirm_question", { account: "Alice · alice@example.com" }));
    expect(host.querySelector("h3")!.textContent).toBe("Microsoft Teams" + t("connpage.state_confirm"));
  });

  it("closes the blank tab and says so when the start fails or the network does", async () => {
    const tab = fakeTab();
    vi.spyOn(window, "open").mockReturnValue(tab);
    apiJSONMock.mockRejectedValueOnce(new Error("offline-1")).mockResolvedValueOnce({ error: { code: "x", message: "refused-2" } });
    await render();
    for (const msg of ["offline-1", "refused-2"]) {
      await act(async () => button(t("teams.connect"))!.click());
      expect(document.body.textContent).toContain(msg);
      expect(button(t("teams.connect"))!.disabled).toBe(false);
    }
    expect(tab.close).toHaveBeenCalledTimes(2);
    expect(host.textContent).not.toContain(t("teams.waiting"));
  });

  it("shows why a sign-in failed in the other tab, and its old poll stays quiet", async () => {
    vi.spyOn(window, "open").mockReturnValue(fakeTab());
    apiJSONMock.mockResolvedValue({ authorize_url: "https://login.example.com/authorize" });
    await render();
    await act(async () => button(t("teams.connect"))!.click());
    await act(async () => channels.forEach((c) => c.onmessage?.({ data: "app_credentials" })));
    expect(host.textContent).toContain(t("teams.return_app_credentials"));
    await act(async () => void (await vi.advanceTimersByTimeAsync(11 * 60 * 1000)));
    expect(host.textContent).not.toContain(t("teams.timeout"));
    expect(host.textContent).toContain(t("teams.return_app_credentials"));
  });

  it("finishes waiting when the account was already confirmed in the other tab", async () => {
    vi.spyOn(window, "open").mockReturnValue(fakeTab());
    apiJSONMock.mockResolvedValue({ authorize_url: "https://login.example.com/authorize" });
    await render(<StrictMode><ConnectTestPage id="teams" /></StrictMode>);
    await act(async () => button(t("teams.connect"))!.click());
    teams = { connected: true, connectedAt: 5, account: { name: "Alice" } };
    await act(async () => void (await vi.advanceTimersByTimeAsync(3000)));
    expect(host.textContent).toContain(t("conn.connected"));
    expect(host.textContent).not.toContain(t("teams.waiting"));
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
    expect(apiJSONMock.mock.calls).toEqual([["api/connections/teams/pending?signInId=s-1", "DELETE"]]);
  });

  it("does not show an ended sign-in as connected", async () => {
    teams = { connected: true, signInAgain: true, account: { name: "Bob" } };
    await render();
    expect(host.textContent).toContain(t("connpage.state_sign_in"));
    expect(button(t("teams.reconnect"))).toBeTruthy();
  });

  it.each([
    ["AADSTS50076", "teams.ended_mfa"],
    ["app_changed", "teams.ended_app_changed"],
    ["AADSTS1", "teams.ended_other"],
    ["constructor", "teams.ended_other"],
    [undefined, "teams.ended_other"],
  ] as const)("says why a sign-in ended: %s", async (endedBy, key) => {
    teams = { connected: true, signInAgain: true, endedAt: 1_700_000_000, endedBy, account: { name: "Bob" } };
    await render();
    expect(host.textContent).toContain(t(key));
    expect(host.textContent).toContain(fmtDateTime(1_700_000_000_000));
    expect(host.textContent!.includes("AADSTS")).toBe(!!endedBy?.startsWith("AADSTS"));
  });
});

describe("TeamsOAuthReturn", () => {
  it.each([
    ["?teams_oauth=ok&keep=1", "teams.return_ok", "?keep=1"],
    ["?teams_oauth=confirm", "teams.return_confirm", ""],
    ["?teams_oauth=failed&reason=admin_consent_required", "teams.return_admin_consent_required", ""],
    ["?teams_oauth=failed&reason=%3Cb%3Emade-up", "teams.return_failed", ""],
  ] as const)("reads %s", async (search, key, left) => {
    const outcome = key.slice("teams.return_".length);
    window.history.replaceState(null, "", "/" + search);
    await render(<TeamsOAuthReturn booted />);
    expect(host.textContent).toContain(t(key));
    expect(host.textContent).not.toContain("made-up");
    expect(posted.mock.calls).toEqual([[outcome]]);
    expect(window.location.search).toBe(left);
  });

  it("closes its tab, and says so when the browser will not", async () => {
    window.history.replaceState(null, "", "/?teams_oauth=ok");
    const close = vi.spyOn(window, "close").mockImplementation(() => {});
    await render(<TeamsOAuthReturn booted />);
    await act(async () => button(t("mcp.oauth_return_close"))!.click());
    expect(close).toHaveBeenCalledTimes(1);
    await act(async () => void (await vi.advanceTimersByTimeAsync(400)));
    expect(host.textContent).toContain(t("mcp.oauth_return_close_failed"));
  });

  it("goes back to Settings when the sign-in ran in the Console tab itself", async () => {
    window.history.replaceState(null, "", "/?teams_oauth=ok");
    setTeamsSameTab(true);
    await render(<TeamsOAuthReturn booted />);
    expect(document.querySelector('[data-testid="teams-oauth-return"]')).toBeNull();
    expect(document.body.textContent).toContain(t("teams.return_ok"));
    expect(takeTeamsSameTab()).toBe(false);
  });

  it("stays out of the way of any other URL", async () => {
    window.history.replaceState(null, "", "/?mcp_oauth=ok");
    await render(<TeamsOAuthReturn booted />);
    expect(document.querySelector('[data-testid="teams-oauth-return"]')).toBeNull();
    expect(window.location.search).toBe("?mcp_oauth=ok");
  });
});
