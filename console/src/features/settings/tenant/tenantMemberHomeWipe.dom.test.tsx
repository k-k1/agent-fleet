// The administrator's half of the home operations in the member detail: Clean home (the
// offboarding step) and deleting the backup copies Clean home leaves.
//   - Clean home is offered only where the runtime can reach the home (whoami.home_erase).
//   - A refusal must reach the administrator. Closing the dialog as if it had worked is how
//     an offboarding gets recorded as done while the home is still there.
//   - The backups are shown, and deletable, only where the runtime keeps them
//     (whoami.home_backups) and only when there are some.
import { describe, it, expect, afterEach, beforeEach, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

const api = vi.fn();
const apiJSON = vi.fn();
const toast = vi.fn();
let whoami: { home_erase?: boolean; home_backups?: boolean } | null = null;

vi.mock("../../../core/api/client.ts", () => ({
  api: (...args: unknown[]) => api(...args),
  apiJSON: (...args: unknown[]) => apiJSON(...args),
  rawJSON: () => Promise.resolve(new Response("")),
  errText: (e: { message?: string; code?: string }) => e?.message || e?.code || "",
  rel: (p: string) => p,
}));
vi.mock("../../../core/store/tenant.ts", () => ({
  useTenantStore: (sel: (s: { whoami: typeof whoami }) => unknown) => sel({ whoami }),
}));
vi.mock("../../../ui/ToastProvider.tsx", () => ({ useToast: () => toast }));

import { MemberView } from "./tenantMemberDetail.tsx";
import { setLocale } from "../../../lib/i18n/index.ts";

setLocale("ja"); // importing settings.ts resolves the jsdom browser language to en

const MEMBER = { user_key: "a-x-com", email: "a@x.com", role: "member", max_sessions: 2, status: "removed", state: "stopped" };
const BACKUPS = "api/admin/tenants/acme/members/a-x-com/home-backups";

let root: Root | null = null;
let host: HTMLDivElement | null = null;

async function mount(member: typeof MEMBER = MEMBER) {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  await act(async () => {
    root!.render(<MemberView slug="acme" member={member} isSuper={false} onChanged={() => {}} onRemoved={() => {}} />);
  });
  await act(async () => {
    await Promise.resolve();
  });
}

const buttonWith = (text: string) =>
  Array.from(document.querySelectorAll<HTMLButtonElement>("button")).find((b) => (b.textContent || "").trim() === text);
const inDangerZone = (text: string) =>
  Array.from(document.querySelectorAll(".danger-zone button")).some((b) => (b.textContent || "").trim() === text);

let backupCount = 0;
let homeExists = true;
beforeEach(() => {
  apiJSON.mockReset();
  toast.mockReset();
  api.mockReset();
  backupCount = 2;
  homeExists = true;
  api.mockImplementation((p: string) =>
    p === BACKUPS
      ? Promise.resolve({ count: backupCount, newest: "2026-09-29T04:00:00Z", home_exists: homeExists })
      : Promise.resolve({ running: false, sessions: [] }),
  );
});

afterEach(() => {
  act(() => root?.unmount());
  host?.remove();
  root = null;
  host = null;
});

describe("member detail: Clean home", () => {
  it("is not offered where the runtime cannot reach the home, and says why", async () => {
    whoami = { home_erase: false };
    await mount();
    expect(inDangerZone("ホームのクリーンアップ")).toBe(false);
    expect(document.querySelector(".danger-zone")!.textContent).toContain("このデプロイメントではホームをクリーンアップできません");
  });

  it("keeps the dialog open and says so when the CP refuses", async () => {
    whoami = { home_erase: true };
    apiJSON.mockResolvedValue({ error: { code: "home_wipe_unsupported", message: "clean home is not available" } });
    await mount();
    await act(async () => buttonWith("ホームのクリーンアップ")!.click());
    await act(async () => buttonWith("クリーンアップする")!.click());
    expect(apiJSON).toHaveBeenCalledWith("api/admin/clean-home", "POST", { tenant_slug: "acme", user_key: "a-x-com" });
    expect(toast).toHaveBeenCalledWith("clean home is not available");
    expect(buttonWith("クリーンアップする")).toBeDefined();
  });

  it("closes the dialog once the home was cleaned", async () => {
    whoami = { home_erase: true };
    apiJSON.mockResolvedValue({ cleaned: "a-x-com", tenant: "acme" });
    await mount();
    await act(async () => buttonWith("ホームのクリーンアップ")!.click());
    await act(async () => buttonWith("クリーンアップする")!.click());
    expect(toast).not.toHaveBeenCalled();
    expect(buttonWith("クリーンアップする")).toBeUndefined();
  });
});

// On Fargate the erase is a task that takes minutes: the CP answers 202 {pending} once the
// workspace is stopped. The dialog closes (nothing more to decide), and the administrator is
// told it is under way and where the outcome lands, not that it is done.
describe("member detail: Clean home in the background", () => {
  it("says the erase is under way and where its outcome goes", async () => {
    whoami = { home_erase: true };
    apiJSON.mockResolvedValue({ cleaned: "a-x-com", tenant: "acme", pending: true });
    await mount();
    await act(async () => buttonWith("ホームのクリーンアップ")!.click());
    await act(async () => buttonWith("クリーンアップする")!.click());
    expect(toast).toHaveBeenCalledWith(expect.stringContaining("監査ログ"), { kind: "success", persist: true });
    expect(buttonWith("クリーンアップする")).toBeUndefined();
  });
});

describe("member detail: backups", () => {
  it("never asks for backups on a runtime that keeps none", async () => {
    whoami = { home_erase: true, home_backups: false };
    await mount();
    expect(api.mock.calls.some((c) => c[0] === BACKUPS)).toBe(false);
    expect(document.body.textContent).not.toContain("バックアップを削除");
  });

  it("shows how many copies Clean home leaves, and deletes them on request", async () => {
    whoami = { home_erase: true, home_backups: true };
    await mount();
    await act(async () => buttonWith("ホームのクリーンアップ")!.click());
    expect(document.body.textContent).toContain("この home のバックアップ 2 件は残ります");
    await act(async () => buttonWith("キャンセル")!.click());

    expect(inDangerZone("バックアップを削除（2 件）")).toBe(true);
    apiJSON.mockResolvedValue({ deleted: 2, tenant: "acme" });
    await act(async () => buttonWith("バックアップを削除（2 件）")!.click());
    backupCount = 0;
    await act(async () => buttonWith("削除する")!.click());
    expect(apiJSON).toHaveBeenCalledWith(BACKUPS, "DELETE", {});
    expect(toast).toHaveBeenCalledWith("バックアップを 2 件削除しました", { kind: "success", persist: true });
    await act(async () => {
      await Promise.resolve();
    });
    expect(document.body.textContent).not.toContain("バックアップを削除");
  });

  it.each([null, {}])("closes the dialog, claims nothing and re-reads the copies when the reply is %j", async (reply) => {
    whoami = { home_erase: true, home_backups: true };
    await mount();
    apiJSON.mockResolvedValue(reply);
    await act(async () => buttonWith("バックアップを削除（2 件）")!.click());
    const reads = () => api.mock.calls.filter((c) => c[0] === BACKUPS).length;
    const before = reads();
    await act(async () => buttonWith("削除する")!.click());
    expect(toast.mock.calls).toEqual([[expect.stringContaining("確認できませんでした"), { kind: "error" }]]);
    expect(buttonWith("削除する")).toBeUndefined();
    expect(reads()).toBe(before + 1);
    // The retry stays on the panel while the copies are still there.
    expect(inDangerZone("バックアップを削除（2 件）")).toBe(true);
  });

  it("offers no deletion when there is nothing to delete", async () => {
    whoami = { home_erase: true, home_backups: true };
    backupCount = 0;
    await mount();
    expect(document.body.textContent).not.toContain("バックアップを削除");
  });
});

// A request that got no answer may have gone either way, so it is reported and the member
// is read again — never left as an unhandled rejection with the dialog silently open.
describe("member detail: no answer from the CP", () => {
  it("reports a clean home that got no answer and reads the member again", async () => {
    whoami = { home_erase: true, home_backups: true };
    await mount();
    apiJSON.mockRejectedValue(new TypeError("Failed to fetch"));
    const backupReadsBefore = api.mock.calls.filter((c) => c[0] === BACKUPS).length;
    await act(async () => buttonWith("ホームのクリーンアップ")!.click());
    await act(async () => buttonWith("クリーンアップする")!.click());
    expect(toast).toHaveBeenCalledWith("network");
    expect(buttonWith("クリーンアップする")).toBeDefined();
    expect(api.mock.calls.filter((c) => c[0] === BACKUPS).length).toBeGreaterThan(backupReadsBefore);
  });

  it("reports a backup deletion that got no answer and shows what is left", async () => {
    whoami = { home_erase: true, home_backups: true };
    await mount();
    apiJSON.mockRejectedValue(new TypeError("Failed to fetch"));
    await act(async () => buttonWith("バックアップを削除（2 件）")!.click());
    backupCount = 1;
    await act(async () => buttonWith("削除する")!.click());
    expect(toast).toHaveBeenCalledWith("network");
    await act(async () => {
      await Promise.resolve();
    });
    expect(inDangerZone("バックアップを削除（1 件）")).toBe(true);
  });
});

// Deleting the copies does not stop the schedule while the home exists, so the dialog says
// so until the home has been cleaned.
describe("member detail: backups of a home that still exists", () => {
  it("warns that the schedule goes on while the home exists", async () => {
    whoami = { home_erase: true, home_backups: true };
    await mount();
    await act(async () => buttonWith("バックアップを削除（2 件）")!.click());
    expect(document.body.textContent).toContain("この人の home はまだ残っています");
  });

  it("does not warn once the CP says there is no home", async () => {
    whoami = { home_erase: true, home_backups: true };
    homeExists = false;
    await mount();
    await act(async () => buttonWith("バックアップを削除（2 件）")!.click());
    expect(document.body.textContent).not.toContain("この人の home はまだ残っています");
  });

  // Without a fresh answer the dialog does not open: its warning would rest on a stale one.
  it("does not open the dialog when the CP cannot be asked", async () => {
    whoami = { home_erase: true, home_backups: true };
    await mount();
    api.mockImplementation((p: string) =>
      p === BACKUPS ? Promise.reject(new TypeError("Failed to fetch")) : Promise.resolve({ running: false, sessions: [] }),
    );
    await act(async () => buttonWith("バックアップを削除（2 件）")!.click());
    await act(async () => {
      await Promise.resolve();
    });
    expect(toast).toHaveBeenCalledWith("network");
    expect(buttonWith("削除する")).toBeUndefined();
  });

  // The roster card is a snapshot: a home cleaned here, or started again elsewhere, is only
  // known to the CP. Opening the dialog asks again, and the warning follows the answer.
  it("asks the CP again when the dialog opens", async () => {
    whoami = { home_erase: true, home_backups: true };
    homeExists = false;
    await mount();
    homeExists = true; // started again from somewhere else since this view loaded
    await act(async () => buttonWith("バックアップを削除（2 件）")!.click());
    await act(async () => {
      await Promise.resolve();
    });
    expect(document.body.textContent).toContain("この人の home はまだ残っています");
  });
});
