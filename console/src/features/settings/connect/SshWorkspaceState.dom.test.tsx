// What SSH does to the member's own Workspace (#6579). Pinned: each state of the idle-stop hold says
// why the Workspace is or is not held and offers only the actions that change it, a release and a
// host-key approval ask first, an approval names exactly the fingerprint that was on screen when the
// button was pressed, and a failed or late read never undoes a newer answer.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { setLocale } from "../../../lib/i18n/index.ts";
import { fmtDateTime } from "../../../lib/intl.ts";
import type { SshWorkspace } from "./connectApi.ts";

const get = vi.fn(), send = vi.fn(), confirm = vi.fn(), toast = vi.fn();
vi.mock("../../../core/api/client.ts", async (importActual) => ({
  ...(await importActual<typeof import("../../../core/api/client.ts")>()),
  api: (path: string, opts?: RequestInit) => (opts?.method ? send(opts.method, path) : get(path)),
  apiJSON: (path: string, method: string, body: unknown) => send(method, path, body),
}));
vi.mock("../../../ui/ConfirmProvider.tsx", () => ({ useConfirm: () => confirm }));
vi.mock("../../../ui/ToastProvider.tsx", () => ({ useToast: () => toast }));
import { SshWorkspaceState } from "./SshWorkspaceState.tsx";

let host: HTMLDivElement, root: Root;
const NOW = Math.floor(Date.now() / 1000);
const LATER = NOW + 5 * 3600;
const at = (sec: number) => fmtDateTime(sec * 1000);
const OLD = "SHA256:oldoldold", NEW = "SHA256:newnewnew";
const state = (hold: Partial<SshWorkspace["hold"]> = {}, key: Partial<SshWorkspace["host_key"]> = {}, open = true): SshWorkspace => ({
  open,
  hold: { active: false, until: 0, renewable: false, max_seconds: 28800, ...hold },
  host_key: { state: "trusted", fingerprint: OLD, pending_fingerprint: "", changed_at: NOW - 60, checked: true, ...key },
});
const ACTIVE = state({ active: true, until: LATER, renewable: true });
const RELEASED = state({ until: NOW - 1, renewable: true });
const HELD = state({}, { state: "held", pending_fingerprint: NEW });

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  vi.resetAllMocks();
  setLocale("en");
  confirm.mockResolvedValue(true);
  host = document.createElement("div"); document.body.append(host); root = createRoot(host);
});
afterEach(() => { act(() => root.unmount()); host.remove(); setLocale("ja"); vi.useRealTimers(); });
const mount = async () => { await act(async () => { root.render(<SshWorkspaceState />); }); };
const buttons = () => Array.from(host.querySelectorAll("button"));
const labels = () => buttons().map((b) => b.textContent);
const press = async (label: string) => { await act(async () => buttons().find((b) => b.textContent === label)!.click()); };
const holdText = () => host.querySelector("[data-ssh-hold]")!.textContent!;
const RENEW = "Renew for 8 hours from now", RELEASE = "Stop keeping awake", APPROVE = "Approve the new key";

describe("the idle-stop hold", () => {
  it("says an open connection holds the Workspace and until when, with renew and release", async () => {
    get.mockResolvedValue(ACTIVE);
    await mount();
    expect(get).toHaveBeenCalledWith("api/ssh/workspace");
    expect(holdText()).toContain("is keeping your Workspace from idle auto-stop");
    expect(holdText()).toContain(at(LATER));
    expect(labels()).toEqual([RENEW, RELEASE]);
  });
  it("tells the four other states apart, and offers only what changes them", async () => {
    const cases: [SshWorkspace, string, string[]][] = [
      [state({}, {}, false), "the Workspace is stopped, or it was started before Workspace SSH was turned on", []],
      [state(), "No SSH connection has been opened since the Workspace started. The first one keeps it from idle auto-stop for up to 8 hours.", []],
      [state({ until: LATER, renewable: true }), "No SSH connection is keeping your Workspace awake right now", [RENEW, RELEASE]],
      [RELEASED, "stopped keeping your Workspace awake at " + at(NOW - 1), [RENEW]],
    ];
    for (const [reply, text, actions] of cases) {
      get.mockResolvedValue(reply);
      await mount();
      expect(holdText()).toContain(text);
      expect(labels()).toEqual(actions);
      act(() => root.unmount());
      root = createRoot(host);
    }
  });
  it("renews at once and shows the answer", async () => {
    get.mockResolvedValue(RELEASED);
    send.mockResolvedValue(ACTIVE);
    await mount();
    await press(RENEW);
    expect(confirm).not.toHaveBeenCalled();
    expect(send).toHaveBeenCalledWith("POST", "api/ssh/workspace/hold");
    expect(toast).toHaveBeenCalledWith("Renewed. SSH connections can keep the Workspace awake until " + at(LATER) + ".", { kind: "success", persist: false });
    expect(holdText()).toContain("is keeping your Workspace from idle auto-stop");
    expect(get).toHaveBeenCalledTimes(1);
  });
  it("asks before a release, saying what stays open and what can stop", async () => {
    get.mockResolvedValue(ACTIVE);
    send.mockResolvedValue(RELEASED);
    confirm.mockResolvedValueOnce(false);
    await mount();
    await press(RELEASE);
    expect(send).not.toHaveBeenCalled();
    expect(confirm.mock.calls[0]![0].body).toContain("Open SSH connections stay open");
    expect(confirm.mock.calls[0]![0].body).toContain("ends the processes in it");
    // A second Enter must not confirm before the body is read.
    expect(confirm.mock.calls[0]![0]).toMatchObject({ safeFocus: true });
    await press(RELEASE);
    expect(send).toHaveBeenCalledWith("DELETE", "api/ssh/workspace/hold");
    expect(holdText()).toContain("stopped keeping your Workspace awake");
    expect(labels()).toEqual([RENEW]);
    // Something was cut off, so the outcome stays in the notification center.
    expect(toast).toHaveBeenCalledWith(expect.stringContaining("within about 20 seconds"), { kind: "success", persist: true });
  });
  it("explains a refused renewal in the member's words and reads the state again", async () => {
    get.mockResolvedValueOnce(ACTIVE).mockResolvedValue(state());
    send.mockResolvedValue({ error: { code: "ssh_no_hold", message: "no SSH connection has been opened", status: 409 } });
    await mount();
    await press(RENEW);
    expect(toast.mock.calls[0]![0]).toContain("There is nothing to renew");
    expect(holdText()).toContain("No SSH connection has been opened since the Workspace started");
  });
  it("reads again when the request itself throws, and the buttons work again", async () => {
    get.mockResolvedValue(ACTIVE);
    send.mockRejectedValue(new Error("offline"));
    await mount();
    await press(RENEW);
    expect(toast).toHaveBeenCalledWith("Network error");
    expect(get).toHaveBeenCalledTimes(2);
    expect(buttons().every((b) => !b.disabled)).toBe(true);
  });
});

describe("the host key", () => {
  it("shows the trusted fingerprint and the command that moves an old pin to it", async () => {
    get.mockResolvedValue(state());
    await mount();
    expect(host.textContent).toContain(OLD);
    expect(host.textContent).toContain("af-ssh-helper trust --replace " + OLD);
    expect(host.querySelector("[data-ssh-key=held]")).toBeNull();
    expect(host.textContent).not.toContain("has not been checked yet");
  });
  it("says when none is recorded, and when this start's key is not checked yet", async () => {
    get.mockResolvedValue(state({}, { state: "none", fingerprint: "" }));
    await mount();
    expect(host.textContent).toContain("No host key is recorded yet");
    expect(host.textContent).not.toContain("af-ssh-helper");
    act(() => root.unmount());
    root = createRoot(host);
    get.mockResolvedValue(state({}, { checked: false }));
    await mount();
    expect(host.textContent).toContain("has not been checked yet");
    act(() => root.unmount());
    root = createRoot(host);
    // Started, but nothing recorded yet: not "when it starts", which has already happened.
    get.mockResolvedValue(state({}, { state: "none", fingerprint: "", checked: false }));
    await mount();
    expect(host.textContent).toContain("has not been checked yet");
    expect(host.textContent).not.toContain("No host key is recorded yet");
  });
  it("offers no approval while the held key is the previous start's, and offers it once checked", async () => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
    get.mockResolvedValueOnce(state({}, { state: "held", pending_fingerprint: NEW, checked: false })).mockResolvedValue(HELD);
    await mount();
    const approveButton = () => buttons().find((b) => b.textContent === APPROVE)!;
    expect(host.querySelector("[data-ssh-key=held]")!.textContent).toContain("has not been checked yet");
    expect(approveButton().disabled).toBe(true);
    await press(APPROVE);
    expect(confirm).not.toHaveBeenCalled();
    await act(async () => { vi.advanceTimersByTime(20_000); });
    expect(approveButton().disabled).toBe(false);
    expect(host.textContent).not.toContain("has not been checked yet");
  });
  it("still shows a held key, with its approval, while the Workspace is stopped", async () => {
    get.mockResolvedValue(state({}, { state: "held", pending_fingerprint: NEW }, false));
    await mount();
    expect(holdText()).toContain("the Workspace is stopped");
    expect(Array.from(host.querySelectorAll("dd")).map((d) => d.textContent)).toEqual([OLD, NEW]);
    expect(labels()).toEqual([APPROVE]);
    expect(buttons()[0]!.disabled).toBe(false);
  });
  it("shows both fingerprints of a held key and approves the new one only after a confirmation", async () => {
    get.mockResolvedValue(HELD);
    send.mockResolvedValue(state({}, { fingerprint: NEW }));
    confirm.mockResolvedValueOnce(false);
    await mount();
    const held = host.querySelector("[data-ssh-key=held]")!;
    expect(held.textContent).toContain("New SSH connections are refused until you approve the new key.");
    expect(Array.from(held.querySelectorAll("dd")).map((d) => d.textContent)).toEqual([OLD, NEW]);
    // No replace command for a key nobody has approved.
    expect(host.textContent).not.toContain("trust --replace");
    await press(APPROVE);
    expect(send).not.toHaveBeenCalled();
    const asked = confirm.mock.calls[0]![0];
    expect(asked.body).toContain(NEW);
    expect(asked.body).toContain("only if you know why the key changed");
    expect(asked).toMatchObject({ danger: true, safeFocus: true });
    await press(APPROVE);
    expect(send).toHaveBeenCalledWith("POST", "api/ssh/workspace/host-key", { fingerprint: NEW });
    expect(toast).toHaveBeenCalledWith("New host key approved.", { kind: "success", persist: true });
    expect(host.querySelector("[data-ssh-key=held]")).toBeNull();
    expect(host.textContent).toContain("af-ssh-helper trust --replace " + NEW);
  });
  it("sends the fingerprint that was shown, even if the key changes behind the open dialog", async () => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
    const THIRD = "SHA256:third";
    get.mockResolvedValueOnce(HELD).mockResolvedValue(state({}, { state: "held", pending_fingerprint: THIRD }));
    send.mockResolvedValue({ error: { code: "ssh_host_key_not_held", message: "no host key with that fingerprint", status: 409 } });
    let answer!: (ok: boolean) => void;
    confirm.mockReturnValue(new Promise<boolean>((r) => { answer = r; }));
    await mount();
    await press(APPROVE);
    await act(async () => { vi.advanceTimersByTime(20_000); });
    expect(host.textContent).toContain(THIRD);
    await act(async () => answer(true));
    expect(send).toHaveBeenCalledWith("POST", "api/ssh/workspace/host-key", { fingerprint: NEW });
    expect(toast.mock.calls[0]![0]).toContain("not waiting for approval any more");
    expect(host.querySelector("[data-ssh-key=held]")!.textContent).toContain(THIRD);
  });
});

describe("reading the state", () => {
  it("draws nothing where the route is not served, and stops asking", async () => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
    get.mockResolvedValue({ error: { code: "http_404", message: "404 page not found" } });
    await mount();
    await act(async () => { vi.advanceTimersByTime(60_000); });
    expect(host.textContent).toBe("");
    expect(get).toHaveBeenCalledTimes(1);
  });
  it("does not let a late 404 from an older read hide a newer state", async () => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
    let late!: (v: unknown) => void;
    get.mockReturnValueOnce(new Promise((r) => { late = r; })).mockResolvedValue(ACTIVE);
    await mount();
    await act(async () => { vi.advanceTimersByTime(20_000); });
    await act(async () => late({ error: { code: "http_404", message: "404 page not found" } }));
    expect(holdText()).toContain("is keeping your Workspace");
  });
  it("reports a failed first load, and an answer without a state", async () => {
    for (const [reply, text] of [
      [{ error: { code: "internal_x", message: "database down", status: 500 } }, "database down"],
      [{}, "Could not load the SSH state of your Workspace."],
    ] as const) {
      get.mockResolvedValue(reply);
      await mount();
      expect(host.querySelector("[role=alert]")!.textContent).toBe(text);
      act(() => root.unmount());
      root = createRoot(host);
    }
  });
  it("follows the state on its own, and a failed refresh keeps what is shown", async () => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
    get.mockResolvedValueOnce(ACTIVE).mockRejectedValueOnce(new Error("offline")).mockResolvedValue(RELEASED);
    await mount();
    await act(async () => { vi.advanceTimersByTime(20_000); });
    expect(host.querySelector("[role=alert]")!.textContent).toBe("Could not load the SSH state of your Workspace.");
    expect(holdText()).toContain("is keeping your Workspace");
    await act(async () => { vi.advanceTimersByTime(20_000); });
    expect(host.querySelector("[role=alert]")).toBeNull();
    expect(holdText()).toContain("stopped keeping your Workspace awake");
  });
  it("does not let a read that began before an action undo its answer", async () => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
    let late!: (v: SshWorkspace) => void;
    get.mockResolvedValueOnce(ACTIVE).mockReturnValueOnce(new Promise((r) => { late = r; }));
    send.mockResolvedValue(RELEASED);
    await mount();
    await act(async () => { vi.advanceTimersByTime(20_000); });
    await press(RELEASE);
    await act(async () => late(ACTIVE));
    expect(holdText()).toContain("stopped keeping your Workspace awake");
  });
  it("speaks Japanese, the confirmation included", async () => {
    setLocale("ja");
    get.mockResolvedValue(HELD);
    await mount();
    expect(host.textContent).toContain("新しい鍵を承認するまで、新しい SSH 接続は拒否されます");
    await press("新しい鍵を承認");
    expect(confirm.mock.calls[0]![0].body).toContain("理由がわかっているときだけ承認してください");
  });
});
