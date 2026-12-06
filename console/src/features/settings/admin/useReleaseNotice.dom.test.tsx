// When a deployment administrator is told about a release: only a super admin asks at all,
// a switched-off or current deployment shows nothing, and one release is announced once per
// browser however many polls see it.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

const getReleaseNotice = vi.fn();
vi.mock("./adminApi.ts", () => ({ getReleaseNotice: (...a: unknown[]) => getReleaseNotice(...a) }));
const toast = vi.fn();
vi.mock("../../../ui/ToastProvider.tsx", () => ({ useToast: () => toast }));
const dismissToast = vi.fn();
vi.mock("../../../ui/toast.ts", () => ({ dismissToast: (...a: unknown[]) => dismissToast(...a) }));

const { useReleaseNotice, SEEN_KEY, TOAST_KEY } = await import("./useReleaseNotice.tsx");
const { useTenantStore } = await import("../../../core/store/tenant.ts");
const { clearLocalState } = await import("../../../core/api/client.ts");

function Probe() {
  useReleaseNotice();
  return null;
}

let root: Root | null = null;
let host: HTMLDivElement;

const status = (over: Record<string, unknown> = {}) => ({
  enabled: true,
  target: "compose",
  current: "0.54.0",
  latest: "0.55.0",
  url: "https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.55.0",
  ...over,
});

async function mount(superAdmin: boolean) {
  act(() => useTenantStore.setState({ superAdmin }));
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  await act(async () => {
    root!.render(<Probe />);
  });
}

// Runs every timer the hook set, up to the slow interval, and lets the awaited reads settle.
async function elapse(ms: number) {
  await act(async () => {
    await vi.advanceTimersByTimeAsync(ms);
  });
}

beforeEach(() => {
  vi.useFakeTimers();
  localStorage.clear();
  getReleaseNotice.mockReset();
  toast.mockReset();
  dismissToast.mockReset();
});

afterEach(async () => {
  await act(async () => root?.unmount());
  host.remove();
  root = null;
  vi.useRealTimers();
});

describe("useReleaseNotice", () => {
  it("toasts a newer release once, however many polls see it", async () => {
    getReleaseNotice.mockResolvedValue(status());
    await mount(true);
    await elapse(4_000);
    await elapse(30 * 60 * 1000 * 3);
    expect(getReleaseNotice.mock.calls.length).toBeGreaterThan(2);
    expect(toast).toHaveBeenCalledTimes(1);
    expect(JSON.parse(localStorage.getItem(SEEN_KEY) ?? "[]")).toEqual(["0.55.0"]);
  });

  it("remembers every announced version, so a moved-back latest is not announced again", async () => {
    getReleaseNotice
      .mockResolvedValueOnce(status({ latest: "0.55.0" }))
      .mockResolvedValueOnce(status({ latest: "0.56.0" }))
      .mockResolvedValue(status({ latest: "0.55.0" }));
    await mount(true);
    await elapse(4_000);
    await elapse(30_000);
    await elapse(30 * 60 * 1000 * 2);
    expect(toast).toHaveBeenCalledTimes(2);
    expect(JSON.parse(localStorage.getItem(SEEN_KEY) ?? "[]")).toEqual(["0.55.0", "0.56.0"]);
  });

  it("reads the single version an older build stored, and keeps it in the set", async () => {
    localStorage.setItem(SEEN_KEY, "0.54.1");
    getReleaseNotice.mockResolvedValue(status());
    await mount(true);
    await elapse(4_000);
    expect(toast).toHaveBeenCalledTimes(1);
    expect(JSON.parse(localStorage.getItem(SEEN_KEY) ?? "[]")).toEqual(["0.54.1", "0.55.0"]);
  });

  it("keeps only the newest 20 versions", async () => {
    const old = Array.from({ length: 20 }, (_, i) => `0.${i + 1}.0`);
    localStorage.setItem(SEEN_KEY, JSON.stringify(old));
    getReleaseNotice.mockResolvedValue(status({ latest: "0.99.0" }));
    await mount(true);
    await elapse(4_000);
    const stored = JSON.parse(localStorage.getItem(SEEN_KEY) ?? "[]");
    expect(stored).toHaveLength(20);
    expect(stored[0]).toBe("0.2.0");
    expect(stored[19]).toBe("0.99.0");
  });

  it("recovers from a corrupt stored value", async () => {
    localStorage.setItem(SEEN_KEY, "[broken");
    getReleaseNotice.mockResolvedValue(status());
    await mount(true);
    await elapse(4_000);
    expect(toast).toHaveBeenCalledTimes(1);
    expect(JSON.parse(localStorage.getItem(SEEN_KEY) ?? "[]").at(-1)).toBe("0.55.0");
  });

  it("ignores non-string entries in the stored array", async () => {
    localStorage.setItem(SEEN_KEY, JSON.stringify([123, null, "0.55.0"]));
    getReleaseNotice.mockResolvedValue(status());
    await mount(true);
    await elapse(60_000);
    expect(toast).not.toHaveBeenCalled();
  });

  it("survives sign-out", () => {
    localStorage.setItem(SEEN_KEY, JSON.stringify(["0.55.0"]));
    localStorage.setItem("af-draft-1", "text");
    clearLocalState();
    expect(localStorage.getItem(SEEN_KEY)).toBe(JSON.stringify(["0.55.0"]));
    expect(localStorage.getItem("af-draft-1")).toBeNull();
  });

  it("does not repeat a release this browser has already been told about", async () => {
    localStorage.setItem(SEEN_KEY, "0.55.0");
    getReleaseNotice.mockResolvedValue(status());
    await mount(true);
    await elapse(60_000);
    expect(toast).not.toHaveBeenCalled();
  });

  it("announces the next release even after an earlier one was seen", async () => {
    localStorage.setItem(SEEN_KEY, "0.54.1");
    getReleaseNotice.mockResolvedValue(status());
    await mount(true);
    await elapse(4_000);
    expect(toast).toHaveBeenCalledTimes(1);
  });

  it("picks up a release the Control Plane only learned of after the first poll", async () => {
    getReleaseNotice.mockResolvedValueOnce(status({ latest: "", url: "" })).mockResolvedValue(status());
    await mount(true);
    await elapse(4_000);
    expect(toast).not.toHaveBeenCalled();
    await elapse(30_000);
    expect(toast).toHaveBeenCalledTimes(1);
  });

  it("never asks for anyone who is not a deployment administrator", async () => {
    getReleaseNotice.mockResolvedValue(status());
    await mount(false);
    await elapse(60 * 60 * 1000);
    expect(getReleaseNotice).not.toHaveBeenCalled();
    expect(toast).not.toHaveBeenCalled();
  });

  it("shows nothing when the switch is off, nothing is newer, or the read fails", async () => {
    getReleaseNotice
      .mockResolvedValueOnce(status({ enabled: false, latest: "" }))
      .mockResolvedValueOnce(status({ latest: "", url: "" }))
      .mockRejectedValue(new Error("offline"));
    await mount(true);
    await elapse(4_000);
    await elapse(30_000);
    await elapse(30 * 60 * 1000);
    expect(getReleaseNotice).toHaveBeenCalled();
    expect(toast).not.toHaveBeenCalled();
  });

  it("shows the toast under a key, so it can be withdrawn", async () => {
    getReleaseNotice.mockResolvedValue(status());
    await mount(true);
    await elapse(4_000);
    expect(toast).toHaveBeenCalledWith(expect.anything(), expect.objectContaining({ key: TOAST_KEY, duration: 0 }));
    expect(dismissToast).not.toHaveBeenCalled();
  });

  it("withdraws the toast when a later poll says the switch is off", async () => {
    getReleaseNotice.mockResolvedValueOnce(status()).mockResolvedValue(status({ enabled: false, latest: "", url: "" }));
    await mount(true);
    await elapse(4_000);
    expect(toast).toHaveBeenCalledTimes(1);
    await elapse(30_000);
    expect(dismissToast).toHaveBeenCalledWith(TOAST_KEY);
  });

  it.each([
    ["the switch still on and nothing newer any more", { latest: "", url: "" }],
    ["no upgrade path for this deployment", { target: "" }],
  ])("withdraws the toast when a poll says %s", async (_name, over) => {
    getReleaseNotice.mockResolvedValueOnce(status()).mockResolvedValue(status(over));
    await mount(true);
    await elapse(4_000);
    expect(toast).toHaveBeenCalledTimes(1);
    await elapse(30_000);
    expect(dismissToast).toHaveBeenCalledWith(TOAST_KEY);
  });

  it.each([
    ["a rejected read", () => Promise.reject(new Error("offline"))],
    ["an error answer", () => Promise.resolve({ error: { code: "http_502", message: "bad gateway" } })],
    ["an empty 2xx, which the API client folds to {}", () => Promise.resolve({})],
    ["a null answer", () => Promise.resolve(null)],
    ["an answer without the whole status shape", () => Promise.resolve({ enabled: true })],
  ])("keeps the toast when a poll fails with %s", async (_name, next) => {
    getReleaseNotice.mockResolvedValueOnce(status()).mockImplementation(next);
    await mount(true);
    await elapse(4_000);
    expect(toast).toHaveBeenCalledTimes(1);
    await elapse(30_000);
    expect(getReleaseNotice.mock.calls.length).toBeGreaterThan(1);
    expect(dismissToast).not.toHaveBeenCalled();
  });

  it("withdraws the toast when the user stops being a deployment administrator", async () => {
    getReleaseNotice.mockResolvedValue(status());
    await mount(true);
    await elapse(4_000);
    expect(dismissToast).not.toHaveBeenCalled();
    await act(async () => useTenantStore.setState({ superAdmin: false }));
    expect(dismissToast).toHaveBeenCalledWith(TOAST_KEY);
    const calls = getReleaseNotice.mock.calls.length;
    await elapse(60 * 60 * 1000);
    expect(getReleaseNotice.mock.calls.length).toBe(calls);
  });
});
