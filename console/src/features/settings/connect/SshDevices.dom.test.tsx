// The member's Workspace SSH devices (#6546). Pinned: the section is absent where the deployment
// serves no SSH (a plain-text 404), a device is listed with what the helper reported and what the
// Control Plane observed, a revoke asks first and says what it does not end, and a failed revoke
// or reload never blanks a list that is already shown.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { setLocale } from "../../../lib/i18n/index.ts";

const api = vi.fn(), raw = vi.fn(), confirm = vi.fn(), toast = vi.fn();
vi.mock("../../../core/api/client.ts", () => ({
  api: (...args: unknown[]) => api(...args),
  raw: (...args: unknown[]) => raw(...args),
  apiJSON: vi.fn(),
  errText: (e: { message: string }) => e.message,
}));
vi.mock("../../../ui/ConfirmProvider.tsx", () => ({ useConfirm: () => confirm }));
vi.mock("../../../ui/ToastProvider.tsx", () => ({ useToast: () => toast }));
import { SshDevices } from "./SshDevices.tsx";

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
  setLocale("en");
  host = document.createElement("div"); document.body.append(host); root = createRoot(host);
  confirm.mockResolvedValue(true);
  raw.mockResolvedValue({ ok: true, status: 204 });
});
afterEach(() => { act(() => root.unmount()); host.remove(); setLocale("ja"); });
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
    expect(toast).toHaveBeenCalledWith("Device revoked.");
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
    expect(toast).toHaveBeenCalledWith("Device revoked.");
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
