// Opening the notification center used to acknowledge everything in it (markSeen through the
// newest seq). That was harmless while the unseen flag only drove one number on the bell; it is
// not any more, because the same flag now draws the per-session dots on the rail rows and the
// background pane tabs. A glance at the bell would have cleared the dot of every session the
// user never opened — exactly what those dots exist to survive.
//
// So: opening reads nothing, and clearing in bulk is a press of its own.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

const apiJSON = vi.fn(async (..._args: unknown[]) => ({}));
const api = vi.fn(async (..._args: unknown[]): Promise<unknown> => ({}));
vi.mock("../../core/api/client.ts", async (orig) => ({
  ...(await orig<Record<string, unknown>>()),
  apiJSON: (...args: unknown[]) => apiJSON(...args),
  api: (...args: unknown[]) => api(...args),
}));

const { NotificationCenter } = await import("./NotificationCenter.tsx");
const { useNotificationStore } = await import("./store.ts");
type FleetNotification = import("./store.ts").FleetNotification;
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
const { useToastLog } = await import("../../lib/toastLog.ts");
const { t } = await import("../../lib/i18n/index.ts");

let root: Root | null = null;
let host: HTMLDivElement;

const unseenEvent = (): FleetNotification => ({
  seq: 7, id: "e7", kind: "answer-ready", target: { type: "session", id: "s1" },
  displayName: "s1", payload: {}, createdAt: "2026-09-22T00:00:00Z", seen: false,
});

const render = async () => {
  await act(async () => {
    root!.render(
      <ToastProvider>
        <NotificationCenter />
      </ToastProvider>,
    );
  });
};

const click = async (sel: string) => {
  const el = host.querySelector<HTMLElement>(sel);
  if (!el) throw new Error(`not in the DOM: ${sel}`);
  await act(async () => {
    el.click();
  });
};

const seenCalls = () => apiJSON.mock.calls.filter((c) => c[0] === "api/notifications/seen");

beforeEach(() => {
  localStorage.clear();
  apiJSON.mockClear();
  api.mockReset();
  api.mockImplementation(async () => ({}));
  useToastLog.setState({ items: [] });
  useNotificationStore.setState({ items: [unseenEvent()], maxSeq: 7, unseenCount: 1, sourceState: "ready", initialized: true });
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root?.unmount());
  host.remove();
  root = null;
});

describe("acknowledging notifications", () => {
  it("opening the center does not mark anything seen", async () => {
    await render();
    await click(".notification-btn");
    // The panel really did open — otherwise "nothing was acknowledged" would be vacuous.
    expect(host.querySelector(".notification-panel")).not.toBeNull();
    expect(seenCalls()).toEqual([]);
    expect(useNotificationStore.getState().items[0].seen).toBe(false);
    expect(useNotificationStore.getState().unseenCount).toBe(1);
  });

  it("mark-all-read clears the server rows and the local toast log in one press", async () => {
    useToastLog.setState({ items: [{ id: "l1", kind: "error", message: "boom", createdAt: "2026-09-22T00:00:00Z", seen: false }] });
    await render();
    await click(".notification-btn");
    await click(".notification-readall");
    expect(seenCalls()).toEqual([["api/notifications/seen", "POST", { throughSeq: 7, eventIds: undefined }]]);
    expect(useNotificationStore.getState().unseenCount).toBe(0);
    expect(useToastLog.getState().items[0].seen).toBe(true);
  });

  it("the button is there but inert once nothing is unread, instead of appearing and vanishing", async () => {
    useNotificationStore.setState({ items: [{ ...unseenEvent(), seen: true }], unseenCount: 0 });
    await render();
    await click(".notification-btn");
    const btn = host.querySelector<HTMLButtonElement>(".notification-readall");
    expect(btn?.disabled).toBe(true);
    expect(btn?.title).toBe(t("noti.mark_all_read"));
  });
});

describe("a handoff offer that is no longer pending (#2041)", () => {
  it("is marked read with its own reason, not the session warning", async () => {
    const offer: FleetNotification = {
      seq: 7, id: "handoff-offer-o1-m2", kind: "handoff-offer", target: { type: "shared-session", id: "cat-1" },
      displayName: "Carry on", payload: { offerId: "o1", catalogId: "cat-1" }, createdAt: "2026-09-22T00:00:00Z", seen: false,
    };
    useNotificationStore.setState({ items: [offer] });
    api.mockImplementation(async (path) => (path === "api/session-handoff-offers/received" ? { offers: [] } : {}));
    await render();
    await click(".notification-btn");
    await click(".notification-item");
    expect(seenCalls()).toEqual([["api/notifications/seen", "POST", { throughSeq: undefined, eventIds: ["handoff-offer-o1-m2"] }]]);
    expect(document.body.textContent).toContain(t("noti.handoff_closed"));
    expect(document.body.textContent).not.toContain(t("noti.session_not_in_list"));
  });
});

it("a failed watch wake shows the full workspace notice and acknowledges it on activation", async () => {
  const n: FleetNotification = {
    ...unseenEvent(), kind: "watch-wake-failed", target: { type: "workspace", id: "" }, displayName: "",
    payload: { at: "2026-09-22T00:00:00Z", reason: "quota" },
  };
  useNotificationStore.setState({ items: [n] });
  await render();
  await click(".notification-btn");
  expect(host.querySelector(".notification-item--watch-wake small")?.textContent).toContain(t("notif.watch_wake_failed.next_start"));
  await click(".notification-item--watch-wake");
  expect(seenCalls()).toEqual([["api/notifications/seen", "POST", { throughSeq: undefined, eventIds: [n.id] }]]);
  expect(document.body.textContent).not.toContain(t("noti.session_not_in_list"));
});

describe("controls", () => {
  // Every control here is a ui/Button (#1631): the bar's old element rule that styled raw
  // buttons is gone, so a raw one would fall back to the browser's own button chrome.
  it("are ui/Buttons with an accessible name, the row and its replay included", async () => {
    useToastLog.setState({ items: [{ id: "l1", kind: "error", message: "boom", createdAt: "2026-09-22T00:00:00Z", seen: false }] });
    await render();
    await click(".notification-btn");
    const buttons = Array.from(host.querySelectorAll<HTMLButtonElement>("button"));
    // bell, voice toggle, mark-all-read, the fleet row, its replay, the log row's dismiss
    // (the desktop-permission button only exists where Notification is defined).
    expect(buttons.length).toBeGreaterThanOrEqual(6);
    for (const b of buttons) {
      expect(b.classList.contains("ui-btn"), b.className).toBe(true);
      expect(b.type).toBe("button");
      const name = b.getAttribute("aria-label") || b.getAttribute("title") || b.textContent?.trim();
      expect(name, b.className).toBeTruthy();
    }
    expect(host.querySelector(".notification-btn")!.getAttribute("aria-label")).toBe(t("noti.notifications"));
    expect(host.querySelector(".notification-replay")!.getAttribute("aria-label")).toBe(t("noti.replay"));
    expect(host.querySelector(".notification-dismiss")!.getAttribute("aria-label")).toBe(t("noti.dismiss"));
    expect(host.querySelector<HTMLButtonElement>(".notification-readall")!.disabled).toBe(false);
  });
});
