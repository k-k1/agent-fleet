// The row menu's "Open target session" and the badge for a target that can no longer run (#5462).
// The shelf (GET api/sessions/archived) is faked at api(): it RESOLVES an error body for a stopped
// workspace instead of throwing, which is the case that must not read as "archived" or "gone".
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { t } from "../../lib/i18n/index.ts";

const scheduleList = vi.fn();
vi.mock("./api.ts", () => ({
  scheduleList: (...a: unknown[]) => scheduleList(...a),
  scheduleRuns: vi.fn(async () => ({ runs: [] })),
  schedulePause: vi.fn(),
  scheduleResume: vi.fn(),
  scheduleRunNow: vi.fn(),
  scheduleDelete: vi.fn(),
  scheduleUpdate: vi.fn(),
  scheduleApprove: vi.fn(),
}));
const chatList = vi.fn(async (): Promise<{ conversations: unknown[] }> => ({ conversations: [] }));
vi.mock("../chat/api.ts", () => ({ chatList: () => chatList() }));
const apiMock = vi.fn();
vi.mock("../../core/api/client.ts", async (orig) => ({ ...(await orig<object>()), api: (...a: unknown[]) => apiMock(...a) }));
const openFromList = vi.fn(() => true);
vi.mock("../sessions/open.ts", async (orig) => ({ ...(await orig<object>()), openSessionFromList: (...a: unknown[]) => openFromList(...(a as [])) }));

const { SchedulesSection } = await import("./SchedulesSection.tsx");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
const { ConfirmProvider } = await import("../../ui/ConfirmProvider.tsx");
const { useTenantStore } = await import("../../core/store/tenant.ts");
const { useWorkspaceStore } = await import("../../core/store/workspace.ts");
const { useSessionsStore } = await import("../sessions/store.ts");
const { useChatStore } = await import("../chat/store.ts");

let root: Root | null = null;
let host: HTMLDivElement;

const sess = (name: string, extra: Record<string, unknown> = {}) => ({ name, kind: "claude", alive: false, ...extra });
const reuse = (target: string, extra: Record<string, unknown> = {}) => ({
  id: "sch_1",
  spec_kind: "cron",
  spec: "0 9 * * *",
  spec_label: "morning review",
  enabled: true,
  session_mode: "reuse",
  reuse_target: target,
  ...extra,
});

async function render(schedules: unknown[], sessions: unknown[], shelf: unknown = { sessions: [] }): Promise<void> {
  scheduleList.mockResolvedValue(schedules);
  apiMock.mockResolvedValue(shelf);
  useSessionsStore.setState({ sessions: sessions as never, loaded: true });
  await act(async () => {
    root!.render(
      <ToastProvider>
        <ConfirmProvider>
          <SchedulesSection />
        </ConfirmProvider>
      </ToastProvider>,
    );
  });
  await act(async () => {
    await Promise.resolve();
  });
  await act(async () => {
    await Promise.resolve();
  });
}

const badge = () => host.querySelector(".sched-target-badge");
async function openMenu(): Promise<HTMLButtonElement> {
  await act(async () => host.querySelector<HTMLButtonElement>(".sched-menu-btn")!.click());
  return [...document.querySelectorAll<HTMLButtonElement>(".ui-menu-item")].find((b) => b.textContent?.includes(t("sched.target_open")))!;
}

beforeEach(() => {
  scheduleList.mockReset();
  apiMock.mockReset();
  openFromList.mockClear();
  chatList.mockClear();
  useChatStore.setState({ convs: null });
  useTenantStore.setState({ tenant: "" });
  useWorkspaceStore.setState({ state: "running" });
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root?.unmount());
  root = null;
  host.remove();
  document.body.querySelectorAll(".sched-menu").forEach((m) => m.remove());
  useSessionsStore.setState({ sessions: [], loaded: false });
});

describe("target state badge", () => {
  it("shows nothing for a live target, and the menu item opens it", async () => {
    await render([reuse("sOne")], [sess("sOne")]);
    expect(badge()).toBeNull();
    // A live target is not on the shelf: it is never asked about.
    expect(apiMock).not.toHaveBeenCalled();
    const item = await openMenu();
    expect(item.disabled).toBe(false);
    await act(async () => item.click());
    expect(openFromList).toHaveBeenCalledTimes(1);
    expect((openFromList.mock.calls[0] as unknown[])[0]).toMatchObject({ name: "sOne" });
  });

  it("badges an archived target, by policy, and disables the menu item with the reason", async () => {
    await render([reuse("sOne", { missing_target_policy: "fail" })], [], { sessions: [sess("sOne")] });
    expect(apiMock).toHaveBeenCalledWith("api/sessions/archived");
    expect(badge()?.textContent).toBe(t("sched.target_archived"));
    expect(badge()?.getAttribute("title")).toBe(t("sched.target_archived_fail", { name: "sOne" }));
    const item = await openMenu();
    expect(item.disabled).toBe(true);
    expect(item.title).toBe(t("sched.target_archived_fail", { name: "sOne" }));
  });

  it("badges a target on neither list as missing", async () => {
    await render([reuse("sOne")], [], { sessions: [] });
    expect(badge()?.textContent).toBe(t("sched.target_gone"));
    expect((await openMenu()).disabled).toBe(true);
  });

  it("names the successor of a handed-over target, still openable", async () => {
    await render([reuse("sOne")], [sess("sOne", { movedTo: "sTwo" }), sess("sTwo")]);
    expect(badge()?.textContent).toBe(t("sched.target_handed"));
    expect(host.querySelector(".sched-target-state")?.textContent).toContain("sTwo");
    expect(host.querySelector(".sched-target-state .md-session-link")).not.toBeNull();
    expect((await openMenu()).disabled).toBe(false);
  });

  it("claims nothing while the workspace is stopped", async () => {
    useWorkspaceStore.setState({ state: "stopped" });
    await render([reuse("sOne")], [], { error: "workspace stopped" });
    expect(apiMock).not.toHaveBeenCalled();
    expect(badge()).toBeNull();
    const item = await openMenu();
    expect(item.disabled).toBe(true);
    expect(item.title).toBe(t("sched.target_unknown"));
  });

  it("does not take an unreadable shelf for an empty one", async () => {
    await render([reuse("sOne")], [], { error: "unavailable" });
    expect(badge()).toBeNull();
  });
});

describe("Open target session menu item", () => {
  it("is disabled for a new-mode schedule that has not run, with the reason", async () => {
    await render([{ ...reuse("x"), session_mode: "new", reuse_target: undefined }], []);
    const item = await openMenu();
    expect(item.disabled).toBe(true);
    expect(item.title).toBe(t("sched.target_none"));
  });

  it("opens a new-mode schedule's latest run session, and badges nothing", async () => {
    const run = sess("sRun", { origin: "schedule", scheduleId: "sch_1", createdAt: "2026-11-29T09:00:00Z" });
    await render([{ ...reuse("x"), session_mode: "new", reuse_target: undefined }], [run]);
    expect(badge()).toBeNull();
    const item = await openMenu();
    expect(item.disabled).toBe(false);
    await act(async () => item.click());
    expect((openFromList.mock.calls[0] as unknown[])[0]).toMatchObject({ name: "sRun" });
  });
});

describe("assistant target and the detail modal", () => {
  const assistant = (slug: string) => ({ ...reuse("x"), session_mode: "assistant", reuse_target: slug });

  it("badges a conversation that is no longer in the list, once the list has loaded", async () => {
    chatList.mockResolvedValue({ conversations: [{ id: "c1", slug: "azzzzzz", title: "other" }] });
    await render([assistant("abcdefg")], []);
    expect(badge()?.textContent).toBe(t("sched.target_gone"));
  });

  it("shows nothing for a conversation that exists", async () => {
    chatList.mockResolvedValue({ conversations: [{ id: "c1", slug: "abcdefg", title: "mine" }] });
    await render([assistant("abcdefg")], []);
    expect(badge()).toBeNull();
    expect((await openMenu()).disabled).toBe(false);
  });

  it("repeats the state in the detail modal next to the target", async () => {
    await render([reuse("sOne", { missing_target_policy: "fail" })], [], { sessions: [sess("sOne")] });
    await act(async () => host.querySelector<HTMLButtonElement>(".sched-menu-btn")!.click());
    const detail = [...document.querySelectorAll<HTMLButtonElement>(".ui-menu-item")].find((b) => b.textContent?.includes(t("sched.detail")))!;
    await act(async () => detail.click());
    const dl = document.querySelector(".sched-dl")!;
    expect(dl.textContent).toContain(t("sched.f_target_state"));
    expect(dl.querySelector(".sched-target-badge")?.textContent).toBe(t("sched.target_archived"));
  });
});
