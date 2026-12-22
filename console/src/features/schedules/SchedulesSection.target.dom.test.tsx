// The row menu's "Open target session" and the badge for a target that can no longer run (#5462).
// The shelf (GET api/sessions/archived) is faked at api(): it RESOLVES an error body for a stopped
// workspace instead of throwing, which is the case that must not read as "archived" or "gone".
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { t } from "../../lib/i18n/index.ts";

const scheduleList = vi.fn();
const scheduleRuns = vi.fn(async (..._a: unknown[]): Promise<unknown> => ({ runs: [] }));
vi.mock("./api.ts", () => ({
  teamsPermission: async () => null,
  scheduleList: (...a: unknown[]) => scheduleList(...a),
  scheduleRuns: (...a: unknown[]) => scheduleRuns(...a),
  schedulePause: vi.fn(),
  scheduleResume: vi.fn(),
  scheduleRunNow: vi.fn(),
  scheduleDelete: vi.fn(),
  scheduleUpdate: (...a: unknown[]) => scheduleUpdate(...a),
  scheduleApprove: vi.fn(),
}));
const scheduleUpdate = vi.fn(async (..._a: unknown[]): Promise<unknown> => ({}));
const chatList = vi.fn(async (): Promise<{ conversations: unknown[] }> => ({ conversations: [] }));
vi.mock("../chat/api.ts", () => ({ chatList: () => chatList() }));
const apiMock = vi.fn();
let liveNow: unknown[] = [];
// When set, what GET api/sessions answers instead of { sessions: liveNow } (a failure, or a throw).
let liveNowAnswer: (() => unknown) | null = null;
vi.mock("../../core/api/client.ts", async (orig) => ({ ...(await orig<object>()), api: (...a: unknown[]) => apiMock(...a) }));
const openFromList = vi.fn(() => true);
const openChatMock = vi.fn();
vi.mock("../sessions/open.ts", async (orig) => ({
  ...(await orig<object>()),
  openSessionFromList: (...a: unknown[]) => openFromList(...(a as [])),
  openSessionChat: vi.fn(),
}));
vi.mock("../chat/open.ts", () => ({ openChat: (...a: unknown[]) => openChatMock(...a) }));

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
  generation: 4,
  session_mode: "reuse",
  reuse_target: target,
  ...extra,
});

async function render(schedules: unknown[], sessions: unknown[], shelf: unknown = { sessions: [] }): Promise<void> {
  scheduleList.mockResolvedValue(schedules);
  // GET api/sessions answers with what the Agent has now (liveNow, by default what the store was seeded
  // with); everything else asked here is the archive shelf.
  liveNow = sessions;
  liveNowAnswer = null;
  apiMock.mockImplementation(async (url: unknown) => (url === "api/sessions" ? (liveNowAnswer ? liveNowAnswer() : { sessions: liveNow }) : shelf));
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
  openChatMock.mockClear();
  scheduleRuns.mockReset();
  scheduleRuns.mockResolvedValue({ runs: [] });
  scheduleUpdate.mockReset();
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

  it("badges a stopped retired target as not resuming automatically, and the menu still opens it", async () => {
    await render([reuse("sOne")], [sess("sOne", { retired: true })]);
    expect(badge()?.textContent).toBe(t("sched.target_retired"));
    expect(badge()?.getAttribute("title")).toBe(t("sched.target_retired_hint", { name: "sOne" }));
    // It opens as history or a terminal; the mark comes off only when the person resumes it from there.
    const item = await openMenu();
    expect(item.disabled).toBe(false);
    await act(async () => item.click());
    expect(openFromList).toHaveBeenCalledTimes(1);
  });

  it("drops the retired badge when the workspace stops while the list still holds the mark", async () => {
    await render([reuse("sOne")], [sess("sOne", { retired: true })]);
    expect(badge()?.textContent).toBe(t("sched.target_retired"));
    await act(async () => useWorkspaceStore.setState({ state: "stopped" }));
    expect(badge()).toBeNull();
  });

  it("does not badge a retired mark on a session that is running", async () => {
    await render([reuse("sOne")], [sess("sOne", { retired: true, alive: true })]);
    expect(badge()).toBeNull();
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
  const newMode = (extra: Record<string, unknown> = {}) => ({ ...reuse("x"), session_mode: "new", reuse_target: undefined, ...extra });
  const ran = { last_run: "2026-11-29T09:00:00Z" };
  const runsOf = (...r: { fired_at: string; session?: string }[]) => scheduleRuns.mockResolvedValue({ runs: r.map((x) => ({ status: "ok", ...x })) });
  const A = { fired_at: "2026-11-28T09:00:00Z", session: "sA" };
  const B = { fired_at: "2026-11-29T09:00:00Z", session: "sB" };

  it("is disabled for a new-mode schedule that has never run, without reading anything", async () => {
    await render([newMode()], []);
    const item = await openMenu();
    expect(item.disabled).toBe(true);
    expect(item.title).toBe(t("sched.target_none"));
    expect(scheduleRuns).not.toHaveBeenCalled();
  });

  it("reads the history when the menu opens and opens the newest run's session", async () => {
    runsOf(B, A); // newest first or last: the fired time decides
    await render([newMode(ran)], [sess("sA"), sess("sB")]);
    const item = await openMenu();
    expect(scheduleRuns).toHaveBeenCalledTimes(1);
    expect(item.disabled).toBe(false);
    await act(async () => item.click());
    expect(scheduleRuns).toHaveBeenCalledTimes(1);
    expect((openFromList.mock.calls[0] as unknown[])[0]).toMatchObject({ name: "sB" });
    expect(host.querySelector(".sched-runs")).toBeNull();
    expect(badge()).toBeNull();
  });

  it("is disabled with the reason when the newest run's session is archived, even though an older one is listed", async () => {
    runsOf(A, B);
    await render([newMode(ran)], [sess("sA")], { sessions: [sess("sB")] });
    const item = await openMenu();
    expect(item.disabled).toBe(true);
    expect(item.title).toBe(t("sched.target_run_archived", { name: "sB" }));
  });

  it("is disabled when the newest run started no session, and does not fall back to an older run's", async () => {
    runsOf(A, { fired_at: "2026-11-29T09:00:00Z" });
    await render([newMode(ran)], [sess("sA")]);
    const item = await openMenu();
    expect(item.disabled).toBe(true);
    expect(item.title).toBe(t("sched.target_run_no_session"));
  });

  it("is disabled when the newest run's session cannot be opened (stopped shell, workspace stopped)", async () => {
    useWorkspaceStore.setState({ state: "stopped" });
    runsOf(B);
    await render([newMode(ran)], [sess("sB", { kind: "shell" })]);
    const item = await openMenu();
    expect(item.disabled).toBe(true);
    expect(item.title).toBe(t("sched.target_not_openable", { name: "sB" }));
  });

  it("an error body from the history API is a failure, not 'no run yet'", async () => {
    scheduleRuns.mockResolvedValue({ error: { code: "http_503" } });
    await render([newMode(ran)], []);
    const item = await openMenu();
    expect(item.disabled).toBe(true);
    expect(item.title).toBe(t("sched.target_history_failed"));
  });

  it("a rejected history read is the same failure", async () => {
    scheduleRuns.mockRejectedValue(new Error("down"));
    await render([newMode(ran)], []);
    expect((await openMenu()).title).toBe(t("sched.target_history_failed"));
  });

  it("an answer that lands after a tenant switch opens nothing and says nothing", async () => {
    let answer!: (v: unknown) => void;
    scheduleRuns.mockReturnValue(new Promise((res) => (answer = res)));
    await render([newMode(ran)], [sess("sB")]);
    const item = await openMenu();
    expect(item.disabled).toBe(true);
    expect(item.title).toBe(t("sched.target_checking"));
    await act(async () => useTenantStore.setState({ tenant: "other" }));
    await act(async () => answer({ runs: [{ fired_at: B.fired_at, status: "ok", session: "sB" }] }));
    await act(async () => {
      await Promise.resolve();
    });
    expect(openFromList).not.toHaveBeenCalled();
    expect(document.body.textContent).not.toContain("sB");
  });

  it("is disabled for a listed session that would open nowhere (stopped shell, workspace stopped)", async () => {
    useWorkspaceStore.setState({ state: "stopped" });
    await render([reuse("sOne")], [sess("sOne", { kind: "shell" })]);
    const item = await openMenu();
    expect(item.disabled).toBe(true);
    expect(item.title).toBe(t("sched.target_not_openable", { name: "sOne" }));
  });

  it("is enabled for the same shell while the workspace runs (it opens as a terminal replay)", async () => {
    await render([reuse("sOne")], [sess("sOne", { kind: "shell" })]);
    expect((await openMenu()).disabled).toBe(false);
  });
});

describe("the latest-run read follows the row and the tenant", () => {
  const newMode = (extra: Record<string, unknown> = {}) => ({ ...reuse("x"), session_mode: "new", reuse_target: undefined, ...extra });
  const run = (id: string, at: string) => ({ fired_at: at, status: "ok", session: id });
  const itemNow = () => [...document.querySelectorAll<HTMLButtonElement>(".ui-menu-item")].find((b) => b.textContent?.includes(t("sched.target_open")))!;
  afterEach(() => vi.useRealTimers());
  const later = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));

  it("a first run that fires under an open menu is read, not left at 'checking'", async () => {
    vi.useFakeTimers();
    await render([newMode()], [sess("sB")]);
    await openMenu();
    expect(itemNow().title).toBe(t("sched.target_none"));
    expect(scheduleRuns).not.toHaveBeenCalled();
    scheduleRuns.mockResolvedValue({ runs: [run("sB", "2026-11-29T09:00:00Z")] });
    scheduleList.mockResolvedValue([newMode({ last_run: "2026-11-29T09:00:00Z" })]);
    await later(16_000);
    expect(scheduleRuns).toHaveBeenCalledTimes(1);
    expect(itemNow().disabled).toBe(false);
  });

  it("an item that opened run A does not open it once the schedule has run again, until B is read", async () => {
    vi.useFakeTimers();
    scheduleRuns.mockResolvedValue({ runs: [run("sA", "2026-11-28T09:00:00Z")] });
    await render([newMode({ last_run: "2026-11-28T09:00:00Z" })], [sess("sA"), sess("sB")]);
    await openMenu();
    expect(itemNow().disabled).toBe(false);
    let answer!: (v: unknown) => void;
    scheduleRuns.mockReturnValue(new Promise((res) => (answer = res)));
    scheduleList.mockResolvedValue([newMode({ last_run: "2026-11-29T09:00:00Z" })]);
    await later(16_000);
    expect(itemNow().disabled).toBe(true);
    expect(itemNow().title).toBe(t("sched.target_checking"));
    await act(async () => answer({ runs: [run("sA", "2026-11-28T09:00:00Z"), run("sB", "2026-11-29T09:00:00Z")] }));
    await act(async () => itemNow().click());
    expect((openFromList.mock.calls[0] as unknown[])[0]).toMatchObject({ name: "sB" });
  });

  it("a mode change to new under an open menu (same id, same last_run) reads the history", async () => {
    vi.useFakeTimers();
    const asReuse = reuse("sOne", { last_run: "2026-11-29T09:00:00Z" });
    await render([asReuse], [sess("sOne"), sess("sB")]);
    await openMenu();
    expect(scheduleRuns).not.toHaveBeenCalled();
    scheduleRuns.mockResolvedValue({ runs: [run("sB", "2026-11-29T09:00:00Z")] });
    scheduleList.mockResolvedValue([{ ...asReuse, session_mode: "new", reuse_target: undefined }]);
    await later(16_000);
    expect(scheduleRuns).toHaveBeenCalledTimes(1);
    expect(itemNow().disabled).toBe(false);
    await act(async () => itemNow().click());
    expect((openFromList.mock.calls[0] as unknown[])[0]).toMatchObject({ name: "sB" });
  });

  it("a slow failure of an earlier read does not undo a later success", async () => {
    const slow: { fail?: (e: unknown) => void } = {};
    scheduleRuns.mockReturnValueOnce(new Promise((_res, rej) => (slow.fail = rej)));
    await render([newMode({ last_run: "2026-11-29T09:00:00Z" })], [sess("sB")]);
    await openMenu();
    await act(async () => document.body.dispatchEvent(new MouseEvent("mousedown", { bubbles: true }))); // close
    scheduleRuns.mockResolvedValue({ runs: [run("sB", "2026-11-29T09:00:00Z")] });
    const item = await openMenu();
    expect(item.disabled).toBe(false);
    await act(async () => slow.fail!(new Error("late")));
    expect(itemNow().disabled).toBe(false);
  });

  it("a read begun under tenant A is dropped after A -> B -> A", async () => {
    let first!: (v: unknown) => void;
    scheduleRuns.mockReturnValueOnce(new Promise((res) => (first = res)));
    await render([newMode({ last_run: "2026-11-29T09:00:00Z" })], [sess("sB")]);
    await openMenu();
    await act(async () => document.body.dispatchEvent(new MouseEvent("mousedown", { bubbles: true })));
    await act(async () => useTenantStore.setState({ tenant: "other" }));
    await act(async () => useTenantStore.setState({ tenant: "" }));
    scheduleRuns.mockReturnValue(new Promise(() => {})); // the new read never answers
    await openMenu();
    await act(async () => first({ runs: [run("sB", "2026-11-29T09:00:00Z")] }));
    expect(itemNow().disabled).toBe(true);
    expect(itemNow().title).toBe(t("sched.target_checking"));
  });

  it("does not start a read from a row left over from the previous tenant", async () => {
    await render([newMode({ last_run: "2026-11-29T09:00:00Z" })], [sess("sB")]);
    scheduleList.mockReturnValue(new Promise(() => {})); // the new tenant's list has not arrived
    await act(async () => useTenantStore.setState({ tenant: "other" }));
    await openMenu();
    expect(scheduleRuns).not.toHaveBeenCalled();
  });

  it("asks the shelf about the latest session only while that row's menu is open", async () => {
    vi.useFakeTimers();
    scheduleRuns.mockResolvedValue({ runs: [run("sB", "2026-11-29T09:00:00Z")] });
    await render([newMode({ last_run: "2026-11-29T09:00:00Z" })], [], { sessions: [sess("sB")] });
    await openMenu();
    expect(apiMock).toHaveBeenCalledTimes(1);
    await act(async () => document.body.dispatchEvent(new MouseEvent("mousedown", { bubbles: true }))); // close
    await later(125_000);
    expect(apiMock).toHaveBeenCalledTimes(1);
  });
});

describe("row interaction", () => {
  const press = (el: Element, key: string) => el.dispatchEvent(new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true }));

  it("a key on a menu item does not toggle the run history through the row", async () => {
    await render([reuse("sOne")], [sess("sOne")]);
    const item = await openMenu();
    await act(async () => void press(item, "Enter"));
    expect(host.querySelector(".sched-runs")).toBeNull();
  });

  it("a key on the row itself still toggles it", async () => {
    await render([reuse("sOne")], [sess("sOne")]);
    await act(async () => void press(host.querySelector(".sched-main")!, "Enter"));
    expect(host.querySelector(".sched-runs")).not.toBeNull();
  });

  it("the successor link does not toggle the history; the rest of the warning does", async () => {
    await render([reuse("sOne")], [sess("sOne", { movedTo: "sTwo" }), sess("sTwo")]);
    await act(async () => host.querySelector<HTMLElement>(".sched-target-state .md-session-link")!.click());
    expect(host.querySelector(".sched-runs")).toBeNull();
    await act(async () => host.querySelector<HTMLElement>(".sched-target-badge")!.click());
    expect(host.querySelector(".sched-runs")).not.toBeNull();
  });
});

describe("what the shelf says over time", () => {
  afterEach(() => vi.useRealTimers());
  const later = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));

  it("retries a shelf read that failed once the workspace answers again", async () => {
    vi.useFakeTimers();
    await render([reuse("sOne")], [], { error: "503" });
    expect(badge()).toBeNull();
    apiMock.mockResolvedValue({ sessions: [sess("sOne")] });
    await later(61_000);
    expect(badge()?.textContent).toBe(t("sched.target_archived"));
  });

  it("drops 'archived' once the session is deleted from the shelf", async () => {
    vi.useFakeTimers();
    await render([reuse("sOne")], [], { sessions: [sess("sOne")] });
    expect(badge()?.textContent).toBe(t("sched.target_archived"));
    apiMock.mockResolvedValue({ sessions: [] });
    await later(61_000);
    expect(badge()?.textContent).toBe(t("sched.target_gone"));
  });

  it("a read slower than the refresh period still lands", async () => {
    vi.useFakeTimers();
    let answer!: (v: unknown) => void;
    await render([reuse("sOne")], [], new Promise((res) => (answer = res)));
    expect(badge()).toBeNull();
    await later(65_000); // the period has fired once more while the first read is still out
    await act(async () => answer({ sessions: [sess("sOne")] }));
    expect(badge()?.textContent).toBe(t("sched.target_archived"));
  });

  it("an older read that lands after a newer one does not replace it", async () => {
    vi.useFakeTimers();
    let first!: (v: unknown) => void;
    await render([reuse("sOne")], [], new Promise((res) => (first = res)));
    apiMock.mockResolvedValue({ sessions: [sess("sOne")] });
    await later(61_000);
    expect(badge()?.textContent).toBe(t("sched.target_archived"));
    await act(async () => first({ sessions: [] })); // the first, slow read answers last, with an older shelf
    expect(badge()?.textContent).toBe(t("sched.target_archived"));
  });

  it("after a stop and a restart the old answer is not shown while the new read is pending", async () => {
    await render([reuse("sOne")], [], { sessions: [sess("sOne")] });
    expect(badge()?.textContent).toBe(t("sched.target_archived"));
    await act(async () => useWorkspaceStore.setState({ state: "stopped" }));
    expect(badge()).toBeNull();
    apiMock.mockReturnValue(new Promise(() => {}));
    await act(async () => useWorkspaceStore.setState({ state: "running" }));
    expect(badge()).toBeNull();
  });

  it("never shows another tenant's shelf for a target of the same name", async () => {
    await render([reuse("sOne")], [], { sessions: [sess("sOne")] });
    expect(badge()?.textContent).toBe(t("sched.target_archived"));
    // The new tenant's shelf never answers: the old answer must not stand in for it.
    apiMock.mockReturnValue(new Promise(() => {}));
    await act(async () => useTenantStore.setState({ tenant: "other" }));
    await act(async () => {
      await Promise.resolve();
    });
    expect(badge()).toBeNull();
  });
});

describe("what a fire does with an archived target", () => {
  it("a managed reuse recreates even when the policy says fail", async () => {
    await render([{ ...reuse("x"), reuse_target: undefined, reuse_session: "sAdopted", missing_target_policy: "fail" }], [], {
      sessions: [sess("sAdopted")],
    });
    expect(badge()?.getAttribute("title")).toBe(t("sched.target_archived_recreate", { name: "sAdopted" }));
  });
});

describe("assistant target and the detail modal", () => {
  const uuid = "6f1c0a52-aaaa-bbbb-cccc-000000000001";
  const assistant = (extra: Record<string, unknown>) => ({ ...reuse("x"), session_mode: "assistant", reuse_target: undefined, ...extra });

  it("an assistant schedule without a reuse target resolves its owner conversation by id, and opens it", async () => {
    chatList.mockResolvedValue({ conversations: [{ id: uuid, slug: "abcdefg", title: "mine" }] });
    await render([assistant({ owner_conv: uuid })], []);
    expect(badge()).toBeNull();
    const item = await openMenu();
    expect(item.disabled).toBe(false);
    await act(async () => item.click());
    expect(openChatMock).toHaveBeenCalledWith(uuid);
  });

  it("a reuse target given as a slug opens the conversation's id", async () => {
    chatList.mockResolvedValue({ conversations: [{ id: uuid, slug: "abcdefg", title: "mine" }] });
    await render([assistant({ reuse_target: "abcdefg" })], []);
    await act(async () => (await openMenu()).click());
    expect(openChatMock).toHaveBeenCalledWith(uuid);
  });

  it("badges a conversation that is not in the list, in words about the conversation list", async () => {
    chatList.mockResolvedValue({ conversations: [{ id: "c1", slug: "azzzzzz", title: "other" }] });
    await render([assistant({ owner_conv: uuid })], []);
    expect(badge()?.textContent).toBe(t("sched.target_gone"));
    expect(badge()?.getAttribute("title")).toBe(t("sched.target_conv_gone_hint", { name: uuid }));
    expect((await openMenu()).disabled).toBe(true);
  });

  it("claims nothing about a conversation while the workspace is stopped", async () => {
    useWorkspaceStore.setState({ state: "stopped" });
    chatList.mockResolvedValue({ conversations: [] });
    await render([assistant({ owner_conv: uuid })], []);
    expect(badge()).toBeNull();
  });

  it("asks for the conversation list again after a failed first read", async () => {
    vi.useFakeTimers();
    chatList.mockRejectedValueOnce(new Error("502")).mockResolvedValue({ conversations: [{ id: uuid, slug: "abcdefg", title: "mine" }] });
    await render([assistant({ owner_conv: uuid })], []);
    expect(badge()).toBeNull();
    await act(async () => void (await vi.advanceTimersByTimeAsync(16_000)));
    expect(chatList).toHaveBeenCalledTimes(2);
    expect((await openMenu()).disabled).toBe(false);
    vi.useRealTimers();
  });

  it("an error body for the conversation list is not an empty list: nothing is called missing, and it recovers", async () => {
    vi.useFakeTimers();
    chatList.mockResolvedValueOnce({ error: { code: "rate_limited" } } as never).mockResolvedValue({ conversations: [{ id: uuid, slug: "abcdefg", title: "mine" }] });
    await render([assistant({ owner_conv: uuid })], []);
    expect(badge()).toBeNull();
    await act(async () => void (await vi.advanceTimersByTimeAsync(16_000)));
    expect(chatList).toHaveBeenCalledTimes(2);
    expect(badge()).toBeNull();
    const item = await openMenu();
    expect(item.disabled).toBe(false);
    await act(async () => item.click());
    expect(openChatMock).toHaveBeenCalledWith(uuid);
    vi.useRealTimers();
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

  it("judges the modal's target from the copy it shows, not from the row that moved on", async () => {
    vi.useFakeTimers();
    await render([reuse("sOne", { missing_target_policy: "fail" })], [sess("sTwo")], { sessions: [sess("sOne")] });
    await act(async () => host.querySelector<HTMLButtonElement>(".sched-menu-btn")!.click());
    const detail = [...document.querySelectorAll<HTMLButtonElement>(".ui-menu-item")].find((b) => b.textContent?.includes(t("sched.detail")))!;
    await act(async () => detail.click());
    // Another tab re-pins the schedule to a live session; the poll brings the new row in.
    scheduleList.mockResolvedValue([reuse("sTwo", { missing_target_policy: "fail" })]);
    await act(async () => void (await vi.advanceTimersByTimeAsync(16_000)));
    const modalBadge = document.querySelector(".sched-dl .sched-target-badge");
    expect(modalBadge?.getAttribute("title")).toBe(t("sched.target_archived_fail", { name: "sOne" }));
    vi.useRealTimers();
  });
});

describe("retarget a handed-over target", () => {
  const retargetBtn = () => host.querySelector<HTMLButtonElement>(".sched-retarget-btn");
  const detailItem = () =>
    [...document.querySelectorAll<HTMLButtonElement>(".sched-menu .ui-menu-item")].find((b) => b.textContent?.includes(t("sched.detail")))!;
  const confirmBtn = () => document.querySelector<HTMLButtonElement>(".ui-confirm-actions button:last-child");

  it("offers the successor and sends a PATCH of reuse_target alone once confirmed", async () => {
    scheduleUpdate.mockResolvedValue({ ...reuse("sTwo"), reuse_session: "" });
    await render([reuse("sOne")], [sess("sOne", { movedTo: "sTwo" }), sess("sTwo")]);
    expect(retargetBtn()?.textContent).toBe(t("sched.retarget", { name: "sTwo" }));
    expect(retargetBtn()?.disabled).toBe(false);
    await act(async () => retargetBtn()!.click());
    // Nothing is written before the member confirms.
    expect(scheduleUpdate).not.toHaveBeenCalled();
    await act(async () => confirmBtn()!.click());
    expect(scheduleUpdate).toHaveBeenCalledTimes(1);
    expect(scheduleUpdate).toHaveBeenCalledWith("sch_1", 4, { reuse_target: "sTwo" });
  });

  it("is refused when a second tab changed the schedule under the open confirmation, then works from the new version", async () => {
    // The CP as far as the precondition goes: one row, its generation, and 409 for any other one.
    let row = reuse("sOne");
    scheduleUpdate.mockImplementation(async (_id: unknown, generation: unknown, patch: unknown) => {
      if (generation !== row.generation) return { error: { code: "schedule_changed", message: "x" } };
      row = { ...row, ...(patch as object), generation: row.generation + 1 };
      return row;
    });
    await render([row], [sess("sOne", { movedTo: "sTwo" }), sess("sTwo")]);
    await act(async () => retargetBtn()!.click());
    // The second tab renames and bumps the version while the dialog is open here.
    await scheduleUpdate("sch_1", 4, { spec_label: "from the second tab" });
    let land!: (v: unknown) => void;
    scheduleList.mockReturnValue(new Promise((r) => (land = r)));
    const reads = scheduleList.mock.calls.length;
    await act(async () => confirmBtn()!.click());
    expect(scheduleUpdate).toHaveBeenLastCalledWith("sch_1", 4, { reuse_target: "sTwo" });
    expect(row).toMatchObject({ reuse_target: "sOne", spec_label: "from the second tab" });
    expect(document.body.textContent).toContain(t("sched.retarget_changed"));
    // The list is read at once, and the rejected copy cannot be retargeted until it lands.
    expect(scheduleList.mock.calls.length).toBe(reads + 1);
    expect(retargetBtn()!.disabled).toBe(true);
    await openMenu();
    expect(detailItem().disabled).toBe(true);
    await act(async () => land([row]));
    expect(host.textContent).toContain("from the second tab");
    expect(retargetBtn()!.disabled).toBe(false);
    expect(detailItem().disabled).toBe(false);
    await act(async () => host.querySelector<HTMLButtonElement>(".sched-menu-btn")!.click());
    await act(async () => retargetBtn()!.click());
    await act(async () => confirmBtn()!.click());
    expect(row).toMatchObject({ reuse_target: "sTwo", spec_label: "from the second tab" });
  });

  it("keeps a form parked behind an opened session on the version it was seeded from", async () => {
    vi.useFakeTimers();
    scheduleUpdate.mockResolvedValue({ error: { code: "schedule_changed", message: "x" } });
    const note = () => document.querySelector(".sched-outdated-note");
    const label = () => document.querySelector<HTMLInputElement>("#sched-label")!;
    const prompt = () => document.querySelector<HTMLTextAreaElement>("textarea")!;
    await render([reuse("sOne", { prompt: "p" })], [sess("sOne")]);
    await openMenu();
    await act(async () => detailItem().click());
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(prompt(), "typed here");
      prompt().dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => document.querySelector<HTMLElement>(".sched-dd a.md-session-link")!.click());
    expect(document.querySelector(".sched-return-to-edit")).not.toBeNull();
    // A second tab renames it; the poll brings the new row in and the member picks it again.
    scheduleList.mockResolvedValue([reuse("sOne", { prompt: "p", spec_label: "from the second tab", generation: 5 })]);
    await act(async () => void (await vi.advanceTimersByTimeAsync(16_000)));
    expect(host.textContent).toContain("from the second tab");
    await openMenu();
    await act(async () => detailItem().click());
    await act(async () => document.querySelector<HTMLButtonElement>(".sched-return-to-edit")!.click());
    await act(async () => document.querySelector<HTMLButtonElement>(".sched-detail-modal button[type=submit]")!.click());
    expect(scheduleUpdate).toHaveBeenCalledWith("sch_1", 4, { prompt: "typed here" });
    expect(note()).not.toBeNull();
    expect(prompt().value).toBe("typed here");
    // Closed and opened again, the form starts from the new version.
    const cancel = [...document.querySelectorAll<HTMLButtonElement>(".sched-detail-modal button")].find((b) => b.textContent === t("common.cancel"))!;
    await act(async () => cancel.click());
    await openMenu();
    await act(async () => detailItem().click());
    expect(note()).toBeNull();
    expect(label().value).toBe("from the second tab");
    vi.useRealTimers();
  });

  it("does not let a late answer close a form opened since", async () => {
    await render([reuse("sOne")], [sess("sOne", { movedTo: "sTwo" }), sess("sTwo")]);
    await openMenu();
    await act(async () => detailItem().click());
    let answer!: (v: unknown) => void;
    scheduleUpdate.mockReturnValue(new Promise((r) => (answer = r)));
    await act(async () => document.querySelector<HTMLButtonElement>(".sched-detail-modal .sched-retarget-btn")!.click());
    await act(async () => confirmBtn()!.click());
    expect(scheduleUpdate).toHaveBeenCalledTimes(1);
    // To another tenant and back before its list arrives: the row is still the same object.
    scheduleList.mockReturnValue(new Promise(() => {}));
    await act(async () => useTenantStore.setState({ tenant: "b" }));
    expect(document.querySelector(".sched-detail-modal")).toBeNull();
    await act(async () => useTenantStore.setState({ tenant: "" }));
    await openMenu();
    await act(async () => detailItem().click());
    expect(document.querySelector(".sched-detail-modal")).not.toBeNull();
    await act(async () => answer({ error: { code: "schedule_changed", message: "x" } }));
    expect(document.querySelector(".sched-detail-modal")).not.toBeNull();
  });

  it("sends the version the member confirmed on, not one a poll brought in under the dialog", async () => {
    vi.useFakeTimers();
    scheduleUpdate.mockResolvedValue({ error: { code: "schedule_changed", message: "x" } });
    await render([reuse("sOne")], [sess("sOne", { movedTo: "sTwo" }), sess("sTwo")]);
    await act(async () => retargetBtn()!.click());
    scheduleList.mockResolvedValue([reuse("sOne", { generation: 5, session_mode: "assistant" })]);
    await act(async () => void (await vi.advanceTimersByTimeAsync(16_000)));
    await act(async () => confirmBtn()!.click());
    expect(scheduleUpdate).toHaveBeenCalledWith("sch_1", 4, { reuse_target: "sTwo" });
    vi.useRealTimers();
  });

  it("reads the session list again after the confirmation and writes nothing if the successor went away meanwhile", async () => {
    await render([reuse("sOne")], [sess("sOne", { movedTo: "sTwo" }), sess("sTwo")]);
    await act(async () => retargetBtn()!.click());
    // The browser's list still has sTwo, but the Agent no longer lists it (archived in another tab).
    liveNow = [sess("sOne", { movedTo: "sTwo" })];
    await act(async () => confirmBtn()!.click());
    expect(scheduleUpdate).not.toHaveBeenCalled();
  });

  it("writes nothing when the list cannot be read after the confirmation", async () => {
    await render([reuse("sOne")], [sess("sOne", { movedTo: "sTwo" }), sess("sTwo")]);
    await act(async () => retargetBtn()!.click());
    // The store still holds the old list (sOne handed to sTwo); only the re-read fails.
    for (const failure of [{ error: { code: "http_503" } }, { sessions: "nope" }, { sessions: [null] }, { sessions: [{ kind: "claude" }] }, null]) {
      liveNowAnswer = () => failure;
      scheduleUpdate.mockClear();
      await act(async () => confirmBtn()!.click());
      expect(scheduleUpdate).not.toHaveBeenCalled();
      await act(async () => retargetBtn()!.click());
    }
    liveNowAnswer = () => {
      throw new Error("network");
    };
    await act(async () => confirmBtn()!.click());
    expect(scheduleUpdate).not.toHaveBeenCalled();
    expect(useSessionsStore.getState().sessions.map((x) => x.name)).toEqual(["sOne", "sTwo"]);
  });

  it("does not let a slow re-read bring back a successor that a newer list already removed", async () => {
    await render([reuse("sOne")], [sess("sOne", { movedTo: "sTwo" }), sess("sTwo")]);
    await act(async () => retargetBtn()!.click());
    // The re-read is held; it will answer with the list it read before sTwo was archived.
    let release!: (v: unknown) => void;
    liveNowAnswer = () => new Promise((r) => (release = r));
    await act(async () => confirmBtn()!.click());
    // A newer list is pushed meanwhile: sTwo is gone.
    await act(async () => useSessionsStore.setState({ sessions: [sess("sOne", { movedTo: "sTwo" })] as never }));
    await act(async () => release({ sessions: [sess("sOne", { movedTo: "sTwo" }), sess("sTwo")] }));
    expect(scheduleUpdate).not.toHaveBeenCalled();
    expect(useSessionsStore.getState().sessions.map((x) => x.name)).toEqual(["sOne"]);
  });

  it("writes nothing if the original session was resumed in another tab while the dialog was open", async () => {
    await render([reuse("sOne")], [sess("sOne", { movedTo: "sTwo" }), sess("sTwo")]);
    await act(async () => retargetBtn()!.click());
    // "Resume here" cleared sOne's movedTo; sTwo is still a live session.
    liveNow = [sess("sOne"), sess("sTwo")];
    await act(async () => confirmBtn()!.click());
    expect(scheduleUpdate).not.toHaveBeenCalled();
  });

  it("is disabled when the successor has itself been handed over", async () => {
    await render([reuse("sOne")], [sess("sOne", { movedTo: "sTwo" }), sess("sTwo", { movedTo: "sThree" })]);
    expect(retargetBtn()?.disabled).toBe(true);
    expect(retargetBtn()?.title).toBe(t("sched.retarget_moved_on", { name: "sTwo" }));
  });

  it("is disabled while the workspace is stopped, when the session list is only a mirror", async () => {
    useWorkspaceStore.setState({ state: "stopped" });
    await render([reuse("sOne")], [sess("sOne", { movedTo: "sTwo" }), sess("sTwo")], { error: "workspace stopped" });
    expect(retargetBtn()?.disabled).toBe(true);
    expect(retargetBtn()?.title).toBe(t("sched.retarget_stopped"));
  });

  it("writes nothing when the member declines", async () => {
    await render([reuse("sOne")], [sess("sOne", { movedTo: "sTwo" }), sess("sTwo")]);
    await act(async () => retargetBtn()!.click());
    await act(async () => document.querySelector<HTMLButtonElement>(".ui-confirm-actions button:first-child")!.click());
    expect(scheduleUpdate).not.toHaveBeenCalled();
  });

  it("offers nothing for a live, archived or managed target", async () => {
    await render([reuse("sOne")], [sess("sOne")]);
    expect(retargetBtn()).toBeNull();
  });

  it("offers nothing for a managed reuse schedule, which has no pin to move", async () => {
    await render([reuse("", { reuse_session: "sOne" })], [sess("sOne", { movedTo: "sTwo" }), sess("sTwo")]);
    expect(badge()?.textContent).toBe(t("sched.target_handed"));
    expect(retargetBtn()).toBeNull();
  });

  it("is disabled, with the reason, when the successor runs on another route than the schedule's", async () => {
    await render(
      [reuse("sOne", { route: "bedrock" })],
      [sess("sOne", { movedTo: "sTwo" }), sess("sTwo", { route: { route: "anthropic-subscription" } })],
    );
    expect(retargetBtn()?.disabled).toBe(true);
    expect(retargetBtn()?.title).toBe(t("sched.retarget_route_differs", { name: "sTwo" }));
  });
});
