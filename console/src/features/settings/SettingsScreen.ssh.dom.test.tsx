// Workspace SSH has its own page under Access from outside (#6624). Pinned: the tab is absent from the rail
// where the deployment answers the plain-text 404 for /api/ssh/devices (and a stale request for it
// lands on Display, not an empty pane), present everywhere else, the devices and the install block
// live in it, and the rail's question and the tab's own load are one request when they overlap.
import { describe, it, expect, afterEach, beforeEach, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

// Each test imports the whole dialog afresh (see open), which is slow the first time.
vi.setConfig({ testTimeout: 30_000 });

const api = vi.fn();
vi.mock("../../core/api/client.ts", async (importActual) => ({
  ...(await importActual<typeof import("../../core/api/client.ts")>()),
  api: (...args: unknown[]) => api(...args),
  apiJSON: () => Promise.resolve({}),
}));
vi.mock("../../ui/ToastProvider.tsx", () => ({ useToast: () => () => {} }));
vi.mock("../../ui/ConfirmProvider.tsx", () => ({ useConfirm: () => async () => true }));

const CHANNEL = "https://github.com/k-k1/agent-fleet-dist/releases/download/ssh-helper-channel";
const NOT_SERVED = { error: { code: "http_404", message: "404 page not found" } };
const laptop = {
  id: "dev-1", name: "work-laptop", os: "linux/amd64", helper_version: "0.3.1", fingerprint: "SHA256:abcd",
  created_at: 1, last_used_at: 0, last_addr: "", idle_expires_at: 0, abs_expires_at: 0, revoked: false,
};
const serve = (devicesReply: unknown) =>
  api.mockImplementation((path: string) =>
    Promise.resolve(path === "api/ssh/devices" ? devicesReply : path === "api/pat" ? { tokens: [{ id: "1", name: "ci" }] } : path === "api/ssh/helper" ? { channel_url: CHANNEL } : path === "api/ssh/workspace" ? NOT_SERVED : {}),
  );
const deviceCalls = () => api.mock.calls.filter((c) => c[0] === "api/ssh/devices").length;

let root: Root | null = null;
let host: HTMLDivElement | null = null;

// The probe's answer is kept for the life of the page, so every test starts from a fresh module set.
async function open(section: string) {
  vi.resetModules();
  const { SettingsScreen } = await import("./SettingsScreen.tsx");
  const { useSettingsUI } = await import("./store.ts");
  act(() => useSettingsUI.getState().openSettings(section));
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  await act(async () => root!.render(<SettingsScreen />));
  return useSettingsUI;
}
const railLabels = () => [...document.querySelectorAll(".settings-rail-item")].map((e) => e.textContent);
const railItem = (section: string) => document.querySelector<HTMLElement>(`.settings-rail-item[data-section=${section}]`);
const active = () => document.querySelector(".settings-rail-item--active")?.getAttribute("data-section");

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  api.mockReset();
});
afterEach(() => {
  act(() => root?.unmount());
  host?.remove();
  root = host = null;
});

describe("Workspace SSH tab", () => {
  it("is absent from the rail where the deployment does not serve SSH", async () => {
    serve(NOT_SERVED);
    await open("tokens");
    expect(railItem("ssh")).toBeNull();
    expect(railLabels().join()).not.toContain("Workspace SSH");
    // The entry beside it is unaffected.
    expect(railItem("tokens")).not.toBeNull();
  });

  it("sends a request for it to the first page of its scope rather than leaving an empty pane", async () => {
    serve(NOT_SERVED);
    const ui = await open("ssh");
    expect(active()).toBe("addconnection");
    expect(document.querySelector(".settings-content")!.textContent).not.toContain("SSH devices");
    expect(ui.getState().settingsSection).toBe("ssh"); // only the screen's own section moved
  });

  it("stays there for a link to one of its settings, and says why it is empty", async () => {
    serve(NOT_SERVED);
    const ui = await open("display");
    const { openSettingsItem } = await import("./items/link.ts");
    await act(async () => openSettingsItem("ssh.devices"));
    expect(document.querySelector(".settings-link-miss")?.textContent).toMatch(/deployment does not offer this page/);
    expect(document.querySelector('[data-settings-item^="ssh."]')).toBeNull();
    // Without the link it is the empty pane again.
    await act(async () => ui.getState().openSettings("ssh"));
    expect(active()).toBe("addconnection");
    expect(document.querySelector(".settings-link-miss")).toBeNull();
  });

  it("is in the list where SSH is served and a computer has signed in, in Access from outside", async () => {
    serve({ devices: [laptop] });
    await open("tokens");
    expect(railLabels()).toContain("Workspace SSH1 added");
    const group = railItem("ssh")!.closest(".settings-rail-group")!;
    expect(group.querySelector(".settings-rail-head")!.textContent).toBe("Access from outside");
  });

  it("keeps the tab when the probe fails for another reason, so the tab can say why", async () => {
    serve({ error: { code: "internal", message: "database down", status: 500 } });
    await open("tokens");
    expect(railItem("ssh")).not.toBeNull();
  });

  // The probe failed, so the tab was kept; its own load then learns the deployment serves no SSH.
  // The rail follows that answer instead of keeping an item that leads to an empty pane.
  it("drops the tab and lands on the scope's first page when a later load gets the plain-text 404 after a failed probe", async () => {
    let n = 0;
    api.mockImplementation((path: string) => {
      if (path !== "api/ssh/devices") return Promise.resolve(path === "api/pat" ? { tokens: [{ id: "1", name: "ci" }] } : {});
      return Promise.resolve(++n === 1 ? { error: { code: "internal", message: "database down", status: 500 } } : NOT_SERVED);
    });
    await open("tokens");
    expect(railItem("ssh")).not.toBeNull();
    await act(async () => railItem("ssh")!.click());
    await act(async () => void (await new Promise((r) => setTimeout(r, 1300)))); // the list asks again by itself
    expect(deviceCalls()).toBe(2);
    expect(active()).toBe("addconnection");
    expect(document.querySelector(".settings-content")!.textContent).not.toContain("SSH devices");
    await act(async () => document.querySelector<HTMLElement>('[data-scope="connections"]')!.click());
    expect(railItem("tokens")).not.toBeNull();
    expect(railItem("ssh")).toBeNull();
  });

  it("holds the devices and the install block, and the MCP tokens tab holds neither", async () => {
    serve({ devices: [laptop] });
    await open("tokens");
    await act(async () => railItem("ssh")!.click());
    const pane = document.querySelector(".settings-content")!.textContent ?? "";
    expect(pane).toContain("SSH devices");
    expect(pane).toContain("work-laptop");
    expect(pane).toContain("Install the helper");
    expect((document.querySelector(".ssh-install-cmd") as HTMLTextAreaElement).value).toContain(CHANNEL);

    await act(async () => railItem("tokens")!.click());
    const tokens = document.querySelector(".settings-content")!.textContent ?? "";
    expect(tokens).not.toContain("SSH devices");
    expect(tokens).not.toContain("Install the helper");
  });

  it("opens straight onto the page with one device request for the list and one of its own, and none for whether SSH is served", async () => {
    serve({ devices: [laptop] });
    await open("ssh");
    expect(active()).toBe("ssh");
    expect(document.querySelector(".settings-content")!.textContent).toContain("work-laptop");
    expect(deviceCalls()).toBe(2);
  });

  it("asks once each time the dialog opens, and keeps whether SSH is served", async () => {
    serve({ devices: [laptop] });
    await open("tokens");
    expect(deviceCalls()).toBe(1);
    act(() => root!.unmount());
    host!.remove();
    // Same module set, so the answer about SSH kept from the first open is used.
    const { SettingsScreen } = await import("./SettingsScreen.tsx");
    host = document.createElement("div");
    document.body.appendChild(host);
    root = createRoot(host);
    await act(async () => root!.render(<SettingsScreen />));
    expect(railItem("ssh")).not.toBeNull();
    expect(deviceCalls()).toBe(2); // the list of computers, which another tab may have changed
  });
});
