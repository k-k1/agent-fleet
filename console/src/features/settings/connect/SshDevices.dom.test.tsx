// The member's Workspace SSH devices (#6546). Pinned: the section is absent where the deployment
// serves no SSH (a plain-text 404), a device is listed with what the helper reported and what the
// Control Plane observed, a revoke asks first and says what it does not end, and a failed revoke
// or reload never blanks a list that is already shown.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { setLocale } from "../../../lib/i18n/index.ts";
import { useTenantStore } from "../../../core/store/tenant.ts";

const api = vi.fn(), raw = vi.fn(), confirm = vi.fn(), toast = vi.fn();
// The install block asks its own route; keeping it apart leaves `api` for the device list, whose
// call counts the tests below pin.
const helperApi = vi.fn();
// So does the Workspace's own state, whose tests are in SshWorkspaceState.dom.test.tsx. Here it is not
// served (nothing drawn) unless a test says otherwise.
const workspaceApi = vi.fn();
vi.mock("../../../core/api/client.ts", () => ({
  api: (...args: unknown[]) =>
    (args[0] === "api/ssh/helper" ? helperApi : args[0] === "api/ssh/workspace" ? workspaceApi : api)(...args),
  raw: (...args: unknown[]) => raw(...args),
  apiJSON: vi.fn(),
  errText: (e: { message: string }) => e.message,
  // The install block reads the tenant store, which imports these.
  getTenant: () => "", getUser: () => "", isTransientErr: () => false, setTenant: vi.fn(), setUser: vi.fn(),
}));
vi.mock("../../../ui/ConfirmProvider.tsx", () => ({ useConfirm: () => confirm }));
vi.mock("../../../ui/ToastProvider.tsx", () => ({ useToast: () => toast }));
import { SshDevices } from "./SshDevices.tsx";

const PROJECT_CHANNEL = "https://github.com/k-k1/agent-fleet-dist/releases/download/ssh-helper-channel";
let host: HTMLDivElement, root: Root;
const NOW = Math.floor(Date.now() / 1000);
const laptop = {
  id: "dev/1", name: "work-laptop", os: "linux/amd64", helper_version: "0.3.1", fingerprint: "SHA256:abcd",
  created_at: NOW - 86400, last_used_at: NOW - 3600, last_addr: "203.0.113.7",
  idle_expires_at: NOW + 86400, abs_expires_at: NOW + 30 * 86400, revoked: false,
};
const old = { ...laptop, id: "dev-2", name: "old-desktop", os: "windows/amd64", last_used_at: 0, last_addr: "", idle_expires_at: NOW - 10 };
const gone = { ...laptop, id: "dev-3", name: "lost-phone", revoked: true };

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  vi.clearAllMocks();
  helperApi.mockResolvedValue({ channel_url: PROJECT_CHANNEL });
  workspaceApi.mockResolvedValue({ error: { code: "http_404", message: "404 page not found" } });
  setLocale("en");
  host = document.createElement("div"); document.body.append(host); root = createRoot(host);
  confirm.mockResolvedValue(true);
  raw.mockResolvedValue({ ok: true, status: 204 });
});
afterEach(() => { act(() => root.unmount()); host.remove(); setLocale("ja"); useTenantStore.setState({ tenant: "", showPicker: false }); });
const mount = async () => { await act(async () => { root.render(<SshDevices />); }); };
const click = async (button: HTMLElement) => { await act(async () => button.click()); };
const revokeButtons = () => Array.from(host.querySelectorAll<HTMLButtonElement>("tbody button"));

describe("SSH devices", () => {
  it("is absent, with no alert, where the deployment serves no SSH (plain-text 404)", async () => {
    api.mockResolvedValue({ error: { code: "http_404", message: "404 page not found" } });
    await mount();
    expect(api).toHaveBeenCalledWith("api/ssh/devices");
    expect(host.textContent).toBe("");
    expect(host.querySelector("[role=alert]")).toBeNull();
  });
  // A JSON 404 (unknown tenant, missing membership) is a fault, not "SSH is not served".
  it("reports a JSON 404 as an alert instead of hiding the section", async () => {
    api.mockResolvedValue({ error: { code: "not_found", message: "no such tenant", status: 404 } });
    await mount();
    expect(host.querySelector("[role=alert]")!.textContent).toBe("no such tenant");
  });
  it("lists the devices with what each one reported and last did", async () => {
    api.mockResolvedValue({ devices: [laptop, old, gone] });
    await mount();
    const rows = Array.from(host.querySelectorAll("tbody tr")).map((r) => r.textContent ?? "");
    expect(rows).toHaveLength(3);
    for (const text of ["work-laptop", "SHA256:abcd", "linux/amd64", "0.3.1", "203.0.113.7", "Active"]) expect(rows[0]).toContain(text);
    expect(rows[1]).toContain("Never used");
    expect(rows[1]).toContain("Expired");
    expect(rows[2]).toContain("Revoked");
    // A revoked device has nothing left to revoke; the other two do.
    expect(revokeButtons()).toHaveLength(2);
    expect(host.querySelector("tr[data-device='dev-3'] button")).toBeNull();
  });
  it("says so when no computer has signed in", async () => {
    api.mockResolvedValue({ devices: [] });
    await mount();
    expect(host.textContent).toContain("SSH devices");
    expect(host.textContent).toContain("No computers have signed in.");
    expect(host.querySelector("table")).toBeNull();
  });
  it("shows the computers first, then the way to add one and the Workspace's own SSH state", async () => {
    api.mockResolvedValue({ devices: [] });
    workspaceApi.mockResolvedValue({
      open: false,
      hold: { active: false, until: 0, renewable: false, max_seconds: 28800 },
      host_key: { state: "none", fingerprint: "", pending_fingerprint: "", changed_at: 0, checked: true },
    });
    await mount();
    expect(Array.from(host.querySelectorAll("h4")).map((h) => h.textContent)).toEqual([
      "SSH devices", "Install the helper", "SSH and your Workspace", "Host key",
    ]);
  });
  it("reports a failed load instead of an empty list", async () => {
    api.mockResolvedValue({ error: { code: "internal", message: "database down", status: 500 } });
    await mount();
    expect(host.querySelector("[role=alert]")!.textContent).toBe("database down");
    expect(host.textContent).not.toContain("No computers");
  });
  it("reports a thrown load, and a reply with no list, as failures", async () => {
    api.mockRejectedValue(new Error("offline"));
    await mount();
    expect(host.querySelector("[role=alert]")!.textContent).toBe("Could not load SSH devices.");
    act(() => root.unmount());
    root = createRoot(host);
    api.mockResolvedValue({});
    await mount();
    expect(host.querySelector("[role=alert]")!.textContent).toBe("Could not load SSH devices.");
    expect(host.textContent).not.toContain("No computers");
  });
  it("asks first, saying what closes and what does not, then revokes by the encoded id and reloads", async () => {
    api.mockResolvedValueOnce({ devices: [laptop] }).mockResolvedValueOnce({ devices: [{ ...laptop, revoked: true }] });
    confirm.mockResolvedValueOnce(false);
    await mount();
    await click(revokeButtons()[0]!);
    expect(raw).not.toHaveBeenCalled();
    expect(confirm.mock.calls[0]![0].body).toContain("work-laptop");
    expect(confirm.mock.calls[0]![0].body).toContain("within about 60 seconds");
    expect(confirm.mock.calls[0]![0].body).toContain("Processes it already started in your Workspace keep running");
    expect(confirm.mock.calls[0]![0].danger).toBe(true);
    await click(revokeButtons()[0]!);
    expect(raw).toHaveBeenCalledWith("api/ssh/devices/dev%2F1", { method: "DELETE" });
    expect(api).toHaveBeenCalledTimes(2);
    expect(toast).toHaveBeenCalledWith("Device revoked.", { kind: "success", persist: true });
    expect(host.querySelector("tr[data-device='dev/1']")!.textContent).toContain("Revoked");
    expect(revokeButtons()).toHaveLength(0);
  });
  it("keeps the device and says so when the revoke fails", async () => {
    api.mockResolvedValue({ devices: [laptop] });
    raw.mockResolvedValue({ ok: false, status: 500 });
    await mount();
    await click(revokeButtons()[0]!);
    expect(toast).toHaveBeenCalledWith("Could not revoke the device. Try again.");
    expect(api).toHaveBeenCalledTimes(1);
    expect(host.querySelector("tr[data-device='dev/1']")!.textContent).toContain("Active");
    // The button is usable again for a retry.
    expect(revokeButtons()[0]!.disabled).toBe(false);
  });
  it("keeps the device and says so when the request itself throws", async () => {
    api.mockResolvedValue({ devices: [laptop] });
    raw.mockRejectedValue(new Error("offline"));
    await mount();
    await click(revokeButtons()[0]!);
    expect(toast).toHaveBeenCalledWith("Could not revoke the device. Try again.");
    expect(host.textContent).toContain("work-laptop");
  });
  it("treats a 404 as already gone: reloads without an error", async () => {
    api.mockResolvedValueOnce({ devices: [laptop] }).mockResolvedValueOnce({ devices: [] });
    raw.mockResolvedValue({ ok: false, status: 404 });
    await mount();
    await click(revokeButtons()[0]!);
    expect(toast).not.toHaveBeenCalled();
    expect(host.textContent).toContain("No computers have signed in.");
  });
  it("keeps the list, with the device shown as revoked, when the reload after a revoke fails", async () => {
    api.mockResolvedValueOnce({ devices: [laptop, old] }).mockResolvedValueOnce({ error: { code: "internal", message: "database down", status: 500 } });
    await mount();
    await click(revokeButtons()[0]!);
    expect(toast).toHaveBeenCalledWith("Device revoked.", { kind: "success", persist: true });
    expect(host.querySelector("[role=alert]")!.textContent).toBe("database down");
    // The confirmed revoke is not undone by the failed reload; the other row is untouched.
    expect(host.querySelector("tr[data-device='dev/1']")!.textContent).toContain("Revoked");
    expect(host.querySelector("tr[data-device='dev/1'] button")).toBeNull();
    expect(host.querySelector("tr[data-device='dev-2']")!.textContent).toContain("Expired");
    expect(revokeButtons()).toHaveLength(1);
  });
  it("keeps the device shown as revoked when the reload after a revoke throws", async () => {
    api.mockResolvedValueOnce({ devices: [laptop] }).mockRejectedValueOnce(new Error("offline"));
    await mount();
    await click(revokeButtons()[0]!);
    expect(host.querySelector("tr[data-device='dev/1']")!.textContent).toContain("Revoked");
    expect(revokeButtons()).toHaveLength(0);
  });
  it("speaks Japanese, including the revoke warning", async () => {
    setLocale("ja");
    api.mockResolvedValue({ devices: [laptop] });
    await mount();
    expect(host.textContent).toContain("SSH 接続用の端末");
    await click(revokeButtons()[0]!);
    expect(confirm.mock.calls[0]![0].body).toContain("約 60 秒以内");
    expect(confirm.mock.calls[0]![0].body).toContain("プロセスは終了しません");
  });
});

describe("Install the helper", () => {
  const tabs = () => Array.from(host.querySelectorAll<HTMLButtonElement>("[role=tab]"));
  const selected = () => tabs().filter((t) => t.getAttribute("aria-selected") === "true").map((t) => t.textContent);
  const box = () => host.querySelector<HTMLTextAreaElement>("textarea[readonly]")!;
  const loginBoxes = () => Array.from(host.querySelectorAll<HTMLTextAreaElement>("textarea[readonly]")).slice(1);
  const buttonNamed = (name: string) => Array.from(host.querySelectorAll("button")).find((b) => b.textContent === name)!;
  const writeText = vi.fn();
  const platform = (p: string) => vi.spyOn(navigator, "platform", "get").mockReturnValue(p);
  beforeEach(() => {
    api.mockResolvedValue({ devices: [] });
    writeText.mockReset().mockResolvedValue(undefined);
    Object.defineProperty(navigator, "clipboard", { value: { writeText }, configurable: true });
  });
  const ORIGIN = "https://af.example.com";
  const stubOrigin = (origin: string) => vi.stubGlobal("location", { ...window.location, origin });
  beforeEach(() => stubOrigin(ORIGIN));
  afterEach(() => { vi.restoreAllMocks(); vi.unstubAllGlobals(); });

  const UNIX = `curl -q --proto '=https' --tlsv1.2 --retry 3 --retry-delay 2 -fsSL ${PROJECT_CHANNEL}/install.sh | sh`;
  const WINDOWS = `irm ${PROJECT_CHANNEL}/install.ps1 | iex`;
  const UNIX_LOGIN = `"$HOME/.local/bin/af-ssh-helper" login '${ORIGIN}'`;
  const WINDOWS_LOGIN = `& "$env:LOCALAPPDATA\\af-ssh-helper\\bin\\af-ssh-helper.exe" login '${ORIGIN}'`;

  it("offers both OS families and shows the macOS/Linux command first when the platform is unknown", async () => {
    platform("MacIntel");
    await mount();
    expect(helperApi).toHaveBeenCalledWith("api/ssh/helper");
    expect(tabs().map((t) => t.textContent)).toEqual(["macOS / Linux", "Windows (PowerShell)"]);
    expect(selected()).toEqual(["macOS / Linux"]);
    expect(box().value).toBe(UNIX);
    expect(box().readOnly).toBe(true);
  });
  it("preselects Windows on a Windows browser, and a click switches the command", async () => {
    platform("Win32");
    await mount();
    expect(selected()).toEqual(["Windows (PowerShell)"]);
    expect(box().value).toBe(WINDOWS);
    await click(tabs()[0]!);
    expect(selected()).toEqual(["macOS / Linux"]);
    expect(box().value).toBe(UNIX);
  });
  it("tells WSL users to pick macOS / Linux and to open the printed address in the Windows browser, in both languages", async () => {
    platform("Win32");
    await mount();
    expect(host.textContent).toContain("Using WSL on Windows? Pick macOS / Linux and run the commands in your WSL terminal.");
    expect(host.textContent).toContain("open the address it prints in your Windows browser");
    // The line sits between the tabs and the install box, so it is read before the command.
    const note = Array.from(host.querySelectorAll("p")).find((p) => p.textContent!.startsWith("Using WSL"))!;
    expect(note.previousElementSibling!.getAttribute("role")).toBe("tablist");
    expect(note.nextElementSibling).toBe(box());
    act(() => root.unmount());
    root = createRoot(host);
    setLocale("ja");
    await mount();
    expect(host.textContent).toContain("Windows で WSL を使っているときは、macOS / Linux のタブを選び");
    expect(host.textContent).toContain("Windows のブラウザーで開いてください");
    expect(tabs().map((t) => t.textContent)).toEqual(["macOS / Linux", "Windows (PowerShell)"]);
  });
  it("falls back to macOS/Linux when the browser names no platform", async () => {
    platform("");
    await mount();
    expect(selected()).toEqual(["macOS / Linux"]);
  });
  it("copies exactly the command on screen, for the tab that is chosen", async () => {
    platform("MacIntel");
    await mount();
    const copy = () => Array.from(host.querySelectorAll("button")).find((b) => b.textContent === "Copy command")!;
    await click(copy());
    expect(writeText).toHaveBeenLastCalledWith(UNIX);
    expect(toast).toHaveBeenCalledWith("Command copied.", { kind: "success" });
    await click(tabs()[1]!);
    await click(copy());
    expect(writeText).toHaveBeenLastCalledWith(WINDOWS);
    expect(writeText).toHaveBeenCalledTimes(2);
  });
  it("says so when the clipboard refuses", async () => {
    writeText.mockRejectedValue(new Error("denied"));
    await mount();
    await click(Array.from(host.querySelectorAll("button")).find((b) => b.textContent === "Copy command")!);
    expect(toast).toHaveBeenCalledWith("Failed to copy");
    expect(toast.mock.calls.map((c) => c[0])).not.toContain("Command copied.");
  });
  it("writes a mirror's URL into the command", async () => {
    platform("Win32");
    helperApi.mockResolvedValue({ channel_url: "https://mirror.example/ssh-helper" });
    await mount();
    expect(box().value).toBe("irm https://mirror.example/ssh-helper/install.ps1 | iex");
    expect(host.textContent).not.toContain("agent-fleet-dist");
  });
  it("tells where to run it, and links the guide", async () => {
    await mount();
    expect(host.textContent).toContain("on the computer you are sitting at, not in a remote shell.");
    // The sentence no longer carries the command: it is in its own box.
    expect(host.querySelector("code")).toBeNull();
    expect(host.textContent).not.toContain("af-ssh-helper login");
    const link = host.querySelector<HTMLAnchorElement>("a[href*='user/workspace/ssh']")!;
    expect(link.getAttribute("href")).toBe("https://agent-fleet.org/docs/user/workspace/ssh/");
    expect(link.target).toBe("_blank");
  });
  it("shows the sign-in command in its own box, with this Console's own address, under the install box", async () => {
    platform("MacIntel");
    await mount();
    expect(loginBoxes()).toHaveLength(1);
    expect(loginBoxes()[0]!.value).toBe(UNIX_LOGIN);
    expect(loginBoxes()[0]!.readOnly).toBe(true);
    expect(loginBoxes()[0]!.getAttribute("aria-label")).toBe("Sign-in command");
    expect(host.textContent).toContain("The next step is to sign in");
  });
  it("keeps the plain sign-in command for a member of one tenant", async () => {
    platform("MacIntel");
    useTenantStore.setState({ tenant: "team-b", showPicker: false });
    await mount();
    expect(loginBoxes()[0]!.value).toBe(UNIX_LOGIN);
    expect(host.textContent).not.toContain("belong to more than one tenant");
  });
  it("names the tenant on screen in the sign-in command for a member of several tenants", async () => {
    platform("MacIntel");
    useTenantStore.setState({ tenant: "team-b", showPicker: true });
    await mount();
    expect(loginBoxes()[0]!.value).toBe(UNIX_LOGIN + " --tenant 'team-b'");
    expect(host.textContent).toContain("belong to more than one tenant");
    await click(tabs()[1]!);
    expect(loginBoxes()[0]!.value).toBe(WINDOWS_LOGIN + " --tenant 'team-b'");
  });
  it("never writes an odd tenant into the command", async () => {
    platform("MacIntel");
    useTenantStore.setState({ tenant: "x';id;'", showPicker: true });
    await mount();
    expect(loginBoxes()[0]!.value).toBe(UNIX_LOGIN);
  });
  it("switches the install box and the sign-in box together with the OS tab", async () => {
    platform("MacIntel");
    await mount();
    expect([box().value, loginBoxes()[0]!.value]).toEqual([UNIX, UNIX_LOGIN]);
    await click(tabs()[1]!);
    expect([box().value, loginBoxes()[0]!.value]).toEqual([WINDOWS, WINDOWS_LOGIN]);
    await click(tabs()[0]!);
    expect([box().value, loginBoxes()[0]!.value]).toEqual([UNIX, UNIX_LOGIN]);
    // Still one install box and one sign-in box; a tab switch adds and removes nothing.
    expect(host.querySelectorAll("textarea[readonly]")).toHaveLength(2);
  });
  it("starts both boxes on Windows on a Windows browser", async () => {
    platform("Win32");
    await mount();
    expect([box().value, loginBoxes()[0]!.value]).toEqual([WINDOWS, WINDOWS_LOGIN]);
  });
  it("copies exactly the text of the box whose button is pressed, for the tab that is chosen", async () => {
    platform("MacIntel");
    await mount();
    await click(buttonNamed("Copy sign-in command"));
    expect(writeText).toHaveBeenLastCalledWith(UNIX_LOGIN);
    expect(toast).toHaveBeenLastCalledWith("Sign-in command copied.", { kind: "success" });
    await click(buttonNamed("Copy command"));
    expect(writeText).toHaveBeenLastCalledWith(UNIX);
    expect(toast).toHaveBeenLastCalledWith("Command copied.", { kind: "success" });
    await click(tabs()[1]!);
    await click(buttonNamed("Copy sign-in command"));
    expect(writeText).toHaveBeenLastCalledWith(WINDOWS_LOGIN);
    await click(buttonNamed("Copy command"));
    expect(writeText).toHaveBeenLastCalledWith(WINDOWS);
    expect(writeText).toHaveBeenCalledTimes(4);
  });
  it("says so when the clipboard refuses the sign-in command, or is absent", async () => {
    writeText.mockRejectedValue(new Error("denied"));
    await mount();
    await click(buttonNamed("Copy sign-in command"));
    expect(toast).toHaveBeenCalledWith("Failed to copy");
    expect(toast.mock.calls.map((c) => c[0])).not.toContain("Sign-in command copied.");
    toast.mockClear();
    Object.defineProperty(navigator, "clipboard", { value: undefined, configurable: true });
    await click(buttonNamed("Copy sign-in command"));
    expect(toast).toHaveBeenCalledWith("Failed to copy");
    expect(toast.mock.calls.map((c) => c[0])).not.toContain("Sign-in command copied.");
  });
  it("speaks Japanese in the sign-in box too", async () => {
    setLocale("ja");
    platform("MacIntel");
    await mount();
    expect(loginBoxes()[0]!.getAttribute("aria-label")).toBe("サインインコマンド");
    await click(buttonNamed("サインインコマンドをコピー"));
    expect(writeText).toHaveBeenLastCalledWith(UNIX_LOGIN);
    expect(toast).toHaveBeenLastCalledWith("サインインコマンドをコピーしました。", { kind: "success" });
  });
  it("names no login command, only the guide, for an origin a shell cannot take as it is", async () => {
    for (const origin of ["http://localhost:3000", "https://[1:2:3]", "https://127.1", "https://af.example.com:99999"]) {
      stubOrigin(origin);
      await mount();
      expect(host.querySelector("code")).toBeNull();
      // No sign-in box and no copy button for it: only the install box remains.
      expect(host.querySelectorAll("textarea[readonly]")).toHaveLength(1);
      expect(Array.from(host.querySelectorAll("button")).some((b) => b.textContent === "Copy sign-in command")).toBe(false);
      expect(host.textContent).toContain("followed by the address of this Console");
      expect(host.textContent).not.toContain(origin);
      expect(host.querySelector("a[href*='user/workspace/ssh']")).not.toBeNull();
      expect(box().value).toBe(`curl -q --proto '=https' --tlsv1.2 --retry 3 --retry-delay 2 -fsSL ${PROJECT_CHANNEL}/install.sh | sh`);
      act(() => root.unmount());
      root = createRoot(host);
    }
  });
  it("writes an IPv6 origin, in single quotes, as the login command", async () => {
    stubOrigin("https://[2001:db8::1]:8443");
    await mount();
    expect(loginBoxes()[0]!.value).toBe(`"$HOME/.local/bin/af-ssh-helper" login 'https://[2001:db8::1]:8443'`);
    expect(host.textContent).not.toContain("followed by the address of this Console");
  });
  it("is Japanese in the Japanese Console", async () => {
    setLocale("ja");
    await mount();
    expect(host.textContent).toContain("ヘルパーのインストール");
    expect(host.textContent).toContain("コマンドをコピー");
    expect(loginBoxes()[0]!.value).toBe(UNIX_LOGIN);
    expect(host.querySelector<HTMLAnchorElement>("a[href*='user/workspace/ssh']")!.getAttribute("href")).toBe(
      "https://agent-fleet.org/docs/ja/user/workspace/ssh/");
  });
  it("is absent with the rest of the section, and never asks, where SSH is not served", async () => {
    api.mockResolvedValue({ error: { code: "http_404", message: "404 page not found" } });
    await mount();
    expect(host.textContent).toBe("");
    expect(helperApi).not.toHaveBeenCalled();
  });
  it("writes a good mirror and refuses a malformed one that merely starts with https://", async () => {
    platform("MacIntel");
    for (const good of ["https://mirror.example:8443/ssh-helper", "https://10.0.0.5/x"]) {
      helperApi.mockResolvedValue({ channel_url: good });
      await mount();
      expect(box().value).toBe(`curl -q --proto '=https' --tlsv1.2 --retry 3 --retry-delay 2 -fsSL ${good}/install.sh | sh`);
      act(() => root.unmount());
      root = createRoot(host);
    }
    const bad = ["https://mirror.example/a b", "https://user:pw@mirror.example/x", "https://mirror.example/x\n", "https://mirror.example/x;id",
      "https://mirror.example/$(id)", "https://a'b.example", "https://mirror..example/x", "https://127.1/x", "https://mirror.example:99999/x",
      "https://mirror.example/../a", "https://mirror.example/" + "a".repeat(512), "https://mirror.example/x\" | sh #"];
    for (const channel_url of bad) {
      helperApi.mockResolvedValue({ channel_url });
      await mount();
      expect(host.querySelector("textarea"), channel_url).toBeNull();
      expect(Array.from(host.querySelectorAll("button")).some((b) => b.textContent === "Copy command"), channel_url).toBe(false);
      expect(host.textContent).toContain("Could not load the install command.");
      act(() => root.unmount());
      root = createRoot(host);
    }
  });
  it("shows no command, only a note, when the channel cannot be read or is not https", async () => {
    for (const reply of [{ channel_url: "http://mirror.example/x" }, {}, { error: { code: "http_404", message: "404 page not found" } }]) {
      helperApi.mockResolvedValue(reply);
      await mount();
      expect(host.querySelector("textarea")).toBeNull();
      expect(host.textContent).toContain("Could not load the install command.");
      expect(host.textContent).toContain("SSH devices");
      act(() => root.unmount());
      root = createRoot(host);
    }
    helperApi.mockRejectedValue(new Error("offline"));
    await mount();
    expect(host.querySelector("textarea")).toBeNull();
    expect(host.textContent).toContain("Could not load the install command.");
  });
});
