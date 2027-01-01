// A schedule's session rows and its "Finished N" fold (#7634): the ways into their menus, what the
// dialog sends, and what it refuses to send without the schedule list.
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import type { Session } from "../../types/session.ts";

const { raw, scheduleList } = vi.hoisted(() => ({
  raw: vi.fn(async (_url: string, _init?: RequestInit): Promise<unknown> => null),
  scheduleList: vi.fn(async (): Promise<unknown> => []),
}));
vi.mock("../../core/api/client.ts", async (orig) => ({
  ...(await orig<typeof import("../../core/api/client.ts")>()),
  api: async () => ({}),
  apiJSON: async () => ({}),
  raw,
}));
vi.mock("./api.ts", () => ({ scheduleList }));

const { ScheduledSessions, useScheduledRuns } = await import("./ScheduledSessions.tsx");
const { ArchiveFinishedHost, SCHEDULES_READ_MS } = await import("./ArchiveFinishedDialog.tsx");
const { useArchiveFinishedTarget } = await import("./archiveFinishedStore.ts");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
const { ConfirmProvider } = await import("../../ui/ConfirmProvider.tsx");
const { useSessionsStore } = await import("../sessions/store.ts");
const { useWorkspaceStore } = await import("../../core/store/workspace.ts");
const { foldScopeKey, setFoldScope } = await import("../../lib/foldStore.ts");
const { setSettings } = await import("../../lib/settings.ts");

let root: Root;
let host: HTMLDivElement;
const flush = () => act(async () => void (await new Promise((r) => setTimeout(r, 5))));

const run = (n: number, extra: Partial<Session> = {}): Session => ({
  name: "r" + n, kind: "claude", alive: false, origin: "schedule", createdAt: "2026-12-0" + n + "T00:00:00Z", ...extra,
});

function List() {
  return <ScheduledSessions runs={useScheduledRuns()} />;
}
async function render(sessions: Session[]) {
  useSessionsStore.setState({ sessions, loaded: true, owner: foldScopeKey(), refresh: async () => {} });
  await act(async () => root.render(<ToastProvider><ConfirmProvider><List /><ArchiveFinishedHost /></ConfirmProvider></ToastProvider>));
}

const fold = () => host.querySelector<HTMLButtonElement>(".sched-sess-ended")!;
const click = (el: Element) => act(async () => (el as HTMLElement).click());
const context = (el: Element) => act(async () => void el.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 5, clientY: 5 })));
const menuKey = (el: Element) => act(async () => void el.dispatchEvent(new KeyboardEvent("keydown", { key: "F10", shiftKey: true, bubbles: true, cancelable: true })));
const items = () => [...document.body.querySelectorAll<HTMLButtonElement>(".ui-menu .ui-menu-item")];
const dialog = () => document.body.querySelector<HTMLElement>(".act-arch");
const confirm = () => [...dialog()!.querySelectorAll<HTMLButtonElement>("footer button")].find((b) => /^Archive \d/.test(b.textContent || ""))!;
const sent = () => raw.mock.calls.map((c) => (JSON.parse(String(c[1]?.body)) as { names: string[] }).names.sort());
const answer = () =>
  raw.mockImplementation(async (_url, init) => ({
    ok: true,
    json: async () => ({ results: (JSON.parse(String(init?.body)) as { names: string[] }).names.map((name) => ({ name, outcome: "archived" })) }),
  }));

beforeEach(() => {
  localStorage.clear();
  raw.mockReset();
  scheduleList.mockReset().mockResolvedValue([]);
  setSettings({ workingSets: [], workingSetActive: "" });
  useWorkspaceStore.setState({ state: "running" });
  setFoldScope({ user: "u", tenant: "t1" });
  useArchiveFinishedTarget.getState().close();
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  document.body.innerHTML = "";
});

it("opens the session menu on a row by right click and by Shift+F10, with no ⋯ button", async () => {
  await render([run(1, { alive: true })]);
  const row = host.querySelector(".sched-sess-main")!;
  expect(host.querySelectorAll("button")).toHaveLength(1);
  await context(row);
  expect(document.body.textContent).toContain("Rename");
  await act(async () => void document.body.dispatchEvent(new MouseEvent("mousedown", { bubbles: true })));
  expect(items()).toHaveLength(0);
  await menuKey(row);
  expect(items().length).toBeGreaterThan(0);
});

it("archives the finished runs after asking, without the reused session", async () => {
  answer();
  scheduleList.mockResolvedValue([{ id: "a", session_mode: "reuse", reuse_target: "r2" }]);
  await render([run(1), run(2), run(3, { alive: true })]);
  await context(fold());
  expect(items().map((b) => b.disabled)).toEqual([false, true]);
  expect(document.body.querySelector(".ui-menu-caption")?.textContent).toBe("There are 5 or fewer finished runs.");
  await click(items()[0]);
  await flush();
  expect(dialog()!.textContent).toContain("1 session will be archived");
  expect(dialog()!.textContent).toContain("a schedule reuses it");
  expect(raw).not.toHaveBeenCalled();
  await click(confirm());
  await flush();
  expect(sent()).toEqual([["r1"]]);
  expect(dialog()!.textContent).toContain("Archived: 1 · Skipped: 1 · Failed: 0");
});

it("keeps the latest five, reachable by the Menu key", async () => {
  answer();
  await render([1, 2, 3, 4, 5, 6, 7].map((n) => run(n)));
  await menuKey(fold());
  await click(items()[1]);
  await flush();
  await click(confirm());
  await flush();
  expect(sent()).toEqual([["r1", "r2"]]);
});

it("sends nothing without the schedule list, and drops a session reused since it asked", async () => {
  answer();
  scheduleList.mockResolvedValueOnce({ error: { message: "down" } });
  await render([run(1), run(2)]);
  await context(fold());
  await click(items()[0]);
  await flush();
  expect(dialog()!.textContent).toContain("could not be read");
  expect(confirm().disabled).toBe(true);
  await click([...dialog()!.querySelectorAll("button")].find((b) => b.textContent === "Retry")!);
  await flush();
  scheduleList.mockResolvedValue([{ id: "a", session_mode: "reuse", reuse_target: "r1" }]);
  await click(confirm());
  await flush();
  expect(sent()).toEqual([["r2"]]);
});

it("opens both menus by a long press, without also opening or unfolding what was pressed", async () => {
  await render([run(1), run(2, { alive: true })]);
  vi.useFakeTimers();
  const press = async (el: Element) => {
    const touches = [{ clientX: 5, clientY: 5, identifier: 1, target: el }] as unknown as Touch[];
    const down = Object.assign(new MouseEvent("pointerdown", { bubbles: true }), { pointerType: "touch" });
    await act(async () => void el.dispatchEvent(down));
    await act(async () => void el.dispatchEvent(new TouchEvent("touchstart", { bubbles: true, cancelable: true, touches })));
    await act(async () => void (await vi.advanceTimersByTimeAsync(600)));
    await act(async () => void el.dispatchEvent(new TouchEvent("touchend", { bubbles: true, cancelable: true })));
    await click(el); // the click a browser may still send for the lift
  };
  await press(fold());
  expect(items()).toHaveLength(2);
  expect(fold().getAttribute("aria-expanded")).toBe("false");
  await act(async () => void document.body.dispatchEvent(new MouseEvent("mousedown", { bubbles: true })));
  await press(host.querySelector(".sched-sess-main")!);
  expect(items().length).toBeGreaterThan(2);
  vi.useRealTimers();
});

/** The schedule list, held until the test answers it. */
const held = () => {
  let answerList: (v: unknown) => void = () => {};
  scheduleList.mockImplementationOnce(() => new Promise((r) => (answerList = r)));
  return (v: unknown = []) => act(async () => answerList(v));
};
const child = (name: string, of: string, extra: Partial<Session> = {}) => run(9, { name, origin: "session", originSession: of, ...extra });
const openAll = async () => {
  await context(fold());
  await click(items()[0]);
  await flush();
};

it("leaves a run resumed while the schedules were read again", async () => {
  answer();
  await render([run(1), child("c1", "r1"), run(2)]);
  await openAll();
  const answerList = held();
  await click(confirm());
  await act(async () => useSessionsStore.setState({ sessions: [run(1), child("c1", "r1", { alive: true }), run(2)] }));
  await answerList();
  await flush();
  expect(sent()).toEqual([["r2"]]);
  expect(dialog()!.textContent).toContain("Archived: 1 · Skipped: 2 · Failed: 0");
});

it("sends nothing once cancelled during that read, or when the workspace stopped meanwhile", async () => {
  answer();
  await render([run(1)]);
  await openAll();
  let answerList = held();
  await click(confirm());
  await click([...dialog()!.querySelectorAll("button")].find((b) => b.textContent === "Cancel")!);
  expect(dialog()).toBeNull();
  await answerList();

  await openAll();
  answerList = held();
  await click(confirm());
  await act(async () => useWorkspaceStore.setState({ state: "stopped" }));
  await answerList();
  await flush();
  expect(raw).not.toHaveBeenCalled();
  expect(confirm().disabled).toBe(true);
});

it("gives up on a schedule list that never answers", async () => {
  await render([run(1)]);
  await openAll();
  held();
  vi.useFakeTimers();
  await click(confirm());
  await act(async () => void (await vi.advanceTimersByTimeAsync(SCHEDULES_READ_MS)));
  vi.useRealTimers();
  expect(dialog()!.textContent).toContain("could not be read");
  expect(raw).not.toHaveBeenCalled();
});

it("discards its menus on a stop, a switch and a row that left", async () => {
  await render([run(1, { alive: true }), run(2)]);
  for (const drop of [
    () => useWorkspaceStore.setState({ state: "stopped" }),
    () => setFoldScope({ user: "u", tenant: "t2" }),
  ]) {
    for (const opener of [() => host.querySelector(".sched-sess-main")!, fold]) {
      useWorkspaceStore.setState({ state: "running" });
      await flush();
      await context(opener());
      expect(items().length).toBeGreaterThan(0);
      await act(async () => void drop());
      await act(async () => useWorkspaceStore.setState({ state: "running" }));
      expect(items()).toHaveLength(0);
      await act(async () => setFoldScope({ user: "u", tenant: "t1" }));
    }
  }
  await context(host.querySelector(".sched-sess-main")!);
  await act(async () => useSessionsStore.setState({ sessions: [run(2)] }));
  await act(async () => useSessionsStore.setState({ sessions: [run(1, { alive: true }), run(2)] }));
  expect(items()).toHaveLength(0);
});

/** 101 finished runs, and the first request held until the test lets it go. */
async function twoRequests() {
  const names = Array.from({ length: 101 }, (_, i) => "n" + String(i).padStart(3, "0"));
  answer();
  const through = raw.getMockImplementation()!;
  let release: () => void = () => {};
  raw.mockImplementationOnce(async (url, init) => {
    await new Promise<void>((r) => (release = r));
    return through(url, init);
  });
  await render(names.map((name, i) => run(1, { name, createdAt: new Date(2026, 0, 1, 0, 200 - i).toISOString() })));
  await openAll();
  await click(confirm());
  await flush();
  expect(sent()[0]).toHaveLength(100);
  return () => act(async () => release());
}

it("reads the reused sessions again before the next request", async () => {
  const release = await twoRequests();
  scheduleList.mockResolvedValue([{ id: "a", session_mode: "reuse", reuse_target: "n100" }]);
  await release();
  await flush();
  expect(sent()).toHaveLength(1);
  expect(dialog()!.textContent).toContain("Archived: 100 · Skipped: 1 · Failed: 0");
});

it("sends no further request once the schedule list cannot be read", async () => {
  const release = await twoRequests();
  scheduleList.mockResolvedValue({ error: { message: "down" } });
  await release();
  await flush();
  expect(sent()).toHaveLength(1);
  expect(dialog()!.textContent).toContain("Archived: 100 · Skipped: 0 · Failed: 1");
  expect(dialog()!.textContent).toContain("so it was not sent");
});

it("leaves a run that gained a session since it was counted", async () => {
  answer();
  await render([run(1), run(2)]);
  await openAll();
  const answerList = held();
  await click(confirm());
  await act(async () => useSessionsStore.setState({ sessions: [run(1), child("late", "r1"), run(2)] }));
  await answerList();
  await flush();
  expect(sent()).toEqual([["r2"]]);
  expect(dialog()!.textContent).toContain("gained a session");
});

it("keeps a run that came to be among the latest five after it was counted", async () => {
  answer();
  const all = [1, 2, 3, 4, 5, 6, 7].map((n) => run(n));
  await render(all);
  await context(fold());
  await click(items()[1]);
  await flush();
  const answerList = held();
  await click(confirm());
  await act(async () => useSessionsStore.setState({ sessions: all.map((s) => (s.name === "r7" ? { ...s, alive: true } : s)) }));
  await answerList();
  await flush();
  expect(sent()).toEqual([["r1"]]);
  expect(dialog()!.textContent).toContain("among the latest finished runs");
});

it("offers no menu while the workspace is stopped", async () => {
  useWorkspaceStore.setState({ state: "stopped" });
  await render([run(1)]);
  await context(fold());
  expect(items()).toHaveLength(0);
});
