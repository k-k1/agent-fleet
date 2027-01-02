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

  it("marks only the shown group as read", async () => {
    await click(filters()[2]);
    await click(host.querySelector(".notification-readall")!);
    expect(apiJSON.mock.calls).toEqual([["api/notifications/seen", "POST", { throughSeq: 3, group: "project" }]]);
    const s = useNotificationStore.getState();
    expect(s.items.map((n) => n.seen)).toEqual([true, false, false]);
    expect(unseenByGroup(s)).toEqual({ sessions: 7, project: 0, assistant: 1 });
    expect(s.unseenCount).toBe(8);
  });

  it("sends an older Control Plane the ids, since it would mark everything by seq", async () => {
    await act(async () => useNotificationStore.setState({ unseenCount: 3, unseenProject: undefined, unseenAssistant: undefined }));
    await click(filters()[1]);
    await click(host.querySelector(".notification-readall")!);
    expect(apiJSON.mock.calls).toEqual([["api/notifications/seen", "POST", { throughSeq: undefined, eventIds: ["e1"] }]]);
    expect(unseenByGroup(useNotificationStore.getState())).toEqual({ sessions: 0, project: 1, assistant: 1 });
  });
});
