// The center's filter: each group has its own rows, unread count and "mark all read".
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

const apiJSON = vi.fn(async (..._args: unknown[]) => ({}));
vi.mock("../../core/api/client.ts", async (orig) => ({
  ...(await orig<Record<string, unknown>>()),
  apiJSON: (...args: unknown[]) => apiJSON(...args),
  api: async () => ({}),
}));

const { NotificationCenter } = await import("./NotificationCenter.tsx");
const { useNotificationStore, unseenByGroup } = await import("./store.ts");
type FleetNotification = import("./store.ts").FleetNotification;
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
const { useToastLog } = await import("../../lib/toastLog.ts");

let root: Root;
let host: HTMLDivElement;

const row = (seq: number, extra: Partial<FleetNotification> = {}): FleetNotification => ({
  seq, id: `e${seq}`, kind: "answer-ready", target: { type: "session", id: `s${seq}` },
  displayName: `name${seq}`, payload: {}, createdAt: "2026-09-22T00:00:00Z", seen: false, ...extra,
});
const items = () => [
  row(3, { originRoot: "project", originChild: true, originProject: "Fleet" }),
  // An older Agent's Assistant message carries no origin.
  row(2, { kind: "assistant-message", target: { type: "assistant", id: "" } }),
  row(1),
];

const click = async (el: Element) => act(async () => void (el as HTMLElement).click());
const filters = () => [...host.querySelectorAll(".notification-filter button")];
const rows = () => host.querySelectorAll(".notification-row").length;

beforeEach(async () => {
  localStorage.clear();
  apiJSON.mockClear();
  useToastLog.setState({ items: [] });
  // The counts reach past the loaded rows.
  useNotificationStore.setState({ items: items(), maxSeq: 3, unseenCount: 12, unseenProject: 4, unseenAssistant: 1, sourceState: "ready", initialized: true });
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  await act(async () => root.render(<ToastProvider><NotificationCenter /></ToastProvider>));
  await click(host.querySelector(".notification-btn")!);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("the notification center by group", () => {
  it("shows one group's rows and count, and names the project", async () => {
    expect(filters().map((b) => b.querySelector(".notification-filter-count")?.textContent)).toEqual(["12", "7", "4", "1"]);
    expect(rows()).toBe(3);
    await click(filters()[2]);
    expect(rows()).toBe(1);
    expect(host.querySelector(".notification-item small")?.textContent).toMatch(/^Fleet · name3 /);
    await click(filters()[3]);
    expect(rows()).toBe(1);
  });

  it("marks only the shown group's rows as read, by id", async () => {
    await click(filters()[2]);
    await click(host.querySelector(".notification-readall")!);
    // No seq and no group name: a Control Plane of any version marks these rows and no other.
    expect(apiJSON.mock.calls).toEqual([["api/notifications/seen", "POST", { throughSeq: undefined, eventIds: ["e3"] }]]);
    const s = useNotificationStore.getState();
    expect(s.items.map((n) => n.seen)).toEqual([true, false, false]);
    expect(unseenByGroup(s)).toEqual({ sessions: 7, project: 3, assistant: 1 });
    expect(s.unseenCount).toBe(11);
  });

  it("counts an older Control Plane's groups by its loaded rows, and keeps its total", async () => {
    await act(async () => useNotificationStore.setState({ items: [items()[1]], unseenCount: 52, unseenProject: undefined, unseenAssistant: undefined }));
    expect(filters().map((b) => b.querySelector(".notification-filter-count")?.textContent)).toEqual(["52", undefined, undefined, "1"]);
    await click(filters()[1]);
    expect(host.querySelector<HTMLButtonElement>(".notification-readall")!.disabled).toBe(true);
    await click(filters()[3]);
    await click(host.querySelector(".notification-readall")!);
    const s = useNotificationStore.getState();
    expect(unseenByGroup(s)).toEqual({ sessions: 0, project: 0, assistant: 0 });
    expect(s.unseenCount).toBe(51);
  });

  it("drops an answer that lands after the store was reset for another tenant", async () => {
    let answer!: (v: object) => void;
    apiJSON.mockImplementationOnce(() => new Promise((r) => (answer = r)));
    const pending = useNotificationStore.getState().markSeen(3);
    await act(async () => {
      useNotificationStore.getState().reset();
      useNotificationStore.setState({ items: [row(1)], maxSeq: 1, unseenCount: 1 });
      answer({});
      await pending;
    });
    expect(useNotificationStore.getState().items[0].seen).toBe(false);
    expect(useNotificationStore.getState().unseenCount).toBe(1);
  });

  it("leaves the focus on the filter that was pressed, and reads its count out", async () => {
    const frame = () => act(async () => void (await new Promise((r) => requestAnimationFrame(() => r(0)))));
    await frame();
    expect(document.activeElement?.classList.contains("notification-item")).toBe(true);
    const project = filters()[2] as HTMLButtonElement;
    expect(project.getAttribute("aria-label")).toBe("Projects, 4 unread");
    await act(async () => {
      project.focus();
      project.click();
    });
    await frame();
    expect(document.activeElement).toBe(project);
  });
});
