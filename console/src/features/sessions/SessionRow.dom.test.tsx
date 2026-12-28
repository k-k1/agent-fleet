// Render test for the rail row's state chip. The rail is narrow, so every calm state collapses
// to an icon and only the states that want the user keep their text — which makes "does this
// chip show its text" a real behaviour, not styling: a handoff nobody has launched is the next
// step of the work, and as a bare icon in a list of bare icons it is not findable.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { scrollRail } from "../../test/scrollRail.ts";

const { SessionRow } = await import("./SessionRow.tsx");
const { t } = await import("../../lib/i18n/index.ts");
const { useNotificationStore } = await import("../notifications/store.ts");
type FleetNotification = import("../notifications/store.ts").FleetNotification;
type Session = import("../../types/session.ts").Session;

let root: Root | null = null;
let host: HTMLDivElement;

const render = async (over: Partial<Session>): Promise<void> => {
  const s: Session = { name: "s1", kind: "claude", alive: true, state: "idle", title: "作業", ...over };
  await act(async () => {
    root!.render(
      <ul>
        <SessionRow s={s} selected={false} opens={[]} multi={false} running readOnly />
      </ul>,
    );
  });
};

const chip = () => host.querySelector<HTMLElement>(".session-state");

const notify = (targetID: string, seen: boolean): FleetNotification => ({
  seq: 1, id: "e1", kind: "answer-ready", target: { type: "session", id: targetID },
  displayName: targetID, payload: {}, createdAt: "2026-09-22T00:00:00Z", seen,
});

const dot = () => host.querySelector<HTMLElement>(".unread-dot");

beforeEach(() => {
  localStorage.clear();
  useNotificationStore.setState({ items: [] });
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root?.unmount());
  host.remove();
  root = null;
});

describe("SessionRow state chip", () => {
  it("keeps waiting-for-input to an icon", async () => {
    await render({});
    expect(chip()?.className).toContain("mini");
    expect(chip()?.textContent?.trim()).toBe("");
  });

  it("shows the short wording when a handoff is waiting to be launched", async () => {
    await render({ handoffPending: true });
    expect(chip()?.className).not.toContain("mini");
    expect(chip()?.textContent?.trim()).toBe(t("state.handoff_short"));
    // The full wording — which run state, and what is waiting — stays on the tooltip, where
    // there is room for it.
    expect(chip()?.title).toBe(t("state.idle_handoff"));
    expect(host.querySelector<HTMLElement>(".sess-btn")?.title).toContain(t("state.idle_handoff"));
  });

  it("shows the short wording, with the full one on the tooltip, when the input was not delivered", async () => {
    await render({ kind: "copilot", inputNotDelivered: true });
    expect(chip()?.className).not.toContain("mini");
    expect(chip()?.textContent?.trim()).toBe(t("state.input_not_delivered_short"));
    expect(chip()?.title).toBe(t("state.input_not_delivered"));
  });

  it("is back to the plain waiting-for-input icon once the flag clears, and without it", async () => {
    await render({ kind: "copilot", inputNotDelivered: true });
    await render({ kind: "copilot", inputNotDelivered: false });
    expect(chip()?.className).toContain("mini");
    expect(chip()?.textContent?.trim()).toBe("");
    expect(chip()?.title).toBe(t("state.idle"));
  });

  it("shows it on a stopped row too", async () => {
    await render({ alive: false, handoffPending: true });
    expect(chip()?.textContent?.trim()).toBe(t("state.handoff_short"));
    expect(chip()?.title).toBe(t("state.stopped_handoff"));
  });

  // The states that were already loud must keep their own full text, not a short form they
  // never asked for.
  it("leaves a question showing its own wording", async () => {
    await render({ state: "question" });
    expect(chip()?.textContent?.trim()).toBe(t("state.question"));
  });
});

// The unread dot: a notification for this session that nobody has opened yet. It rides the kind
// icon's CORNER rather than a column of its own — a leading dot would indent the unread rows
// alone and break the icon alignment down a narrow rail — so the test pins where it sits, not
// just that it exists. It also has to survive the stopped-row dimming, which is an opacity on
// .sess-kic: a dot nested inside would fade with the icon it marks.
describe("SessionRow unread dot", () => {
  it("marks a session whose notification is still unseen", async () => {
    useNotificationStore.setState({ items: [notify("s1", false)] });
    await render({});
    expect(dot()).not.toBeNull();
    expect(dot()?.getAttribute("aria-label")).toBe(t("noti.unread_session"));
    expect(dot()?.parentElement?.className).toBe("sess-kic-wrap");
    expect(dot()?.closest(".sess-kic")).toBeNull();
  });

  it("shows nothing once the notification is seen, or when it belongs to another session", async () => {
    useNotificationStore.setState({ items: [notify("s1", true)] });
    await render({});
    expect(dot()).toBeNull();
    useNotificationStore.setState({ items: [notify("other", false)] });
    await render({});
    expect(dot()).toBeNull();
  });

  it("stays on a stopped row — a report that arrived as the session folded away is exactly the one to chase", async () => {
    useNotificationStore.setState({ items: [notify("s1", false)] });
    await render({ alive: false });
    expect(dot()).not.toBeNull();
  });
});

// "Needs you" (#1057): a ring for a session waiting on the user's answer, a bold title for one
// that only has unread news. They are separate classes because they clear differently — the
// ring by answering, the bold by looking — so a row can wear either, or both.
describe("SessionRow needs-you marks", () => {
  const row = () => host.querySelector<HTMLElement>(".sess-row");

  it("rings a live session waiting on a question, a plan or a permission", async () => {
    for (const state of ["question", "plan", "permission"]) {
      await render({ state });
      expect(row()?.classList.contains("sess-needs-you")).toBe(true);
    }
  });

  it("does not ring a working, idle or stopped-with-a-carried-question row", async () => {
    await render({ state: "working" });
    expect(row()?.classList.contains("sess-needs-you")).toBe(false);
    await render({});
    expect(row()?.classList.contains("sess-needs-you")).toBe(false);
    await render({ alive: false, state: "question", carried: "question" });
    expect(row()?.classList.contains("sess-needs-you")).toBe(false);
  });

  it("marks an unread row without ringing it", async () => {
    useNotificationStore.setState({ items: [notify("s1", false)] });
    await render({});
    expect(row()?.classList.contains("sess-unread")).toBe(true);
    expect(row()?.classList.contains("sess-needs-you")).toBe(false);
    useNotificationStore.setState({ items: [notify("s1", true)] });
    await render({});
    expect(row()?.classList.contains("sess-unread")).toBe(false);
  });
});

const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
const { ConfirmProvider } = await import("../../ui/ConfirmProvider.tsx");

describe("SessionRow merged tidy (#3131)", () => {
  const merged = { links: [{ provider: "github", key: "o/r#1", role: "working", state: "merged" }] } as Partial<Session>;
  const renderWith = async (over: Partial<Session>, opts: { readOnly?: boolean; running?: boolean } = {}) => {
    const calls: string[] = [];
    const actions = { archiveMerged: async (s: Session) => void calls.push(s.name) } as never;
    const s: Session = { name: "s1", kind: "claude", alive: true, state: "idle", title: "作業", ...over };
    await act(async () => {
      root!.render(
        <ToastProvider>
          <ConfirmProvider>
            <ul>
              <SessionRow s={s} selected={false} opens={[]} multi={false} running={opts.running ?? true} actions={actions} readOnly={opts.readOnly ?? false} />
            </ul>
          </ConfirmProvider>
        </ToastProvider>,
      );
    });
    return calls;
  };
  const tidy = () => host.querySelector<HTMLButtonElement>(".sess-tidy");

  it("offers to archive an idle session whose PRs all merged, through the confirming action", async () => {
    const calls = await renderWith(merged);
    expect(tidy()?.textContent).toContain(t("srow.prs_merged"));
    await act(async () => tidy()!.click());
    expect(calls).toEqual(["s1"]);
  });

  it("offers nothing while working, read-only, or with the workspace stopped", async () => {
    await renderWith({ ...merged, state: "working" });
    expect(tidy()).toBeNull();
    await renderWith(merged, { readOnly: true });
    expect(tidy()).toBeNull();
    await renderWith(merged, { running: false });
    expect(tidy()).toBeNull();
  });
});

describe("SessionRow menu under a scroll", () => {
  const menu = () => document.querySelector(".sess-menu");
  const row = () => host.querySelector<HTMLElement>(".sess-row")!;
  const open = async () => {
    const s: Session = { name: "s1", kind: "claude", alive: true, state: "idle" };
    await act(async () => {
      root!.render(
        <ToastProvider>
          <ul>
            <SessionRow s={s} selected={false} opens={[]} multi={false} running actions={{} as never} />
          </ul>
        </ToastProvider>,
      );
    });
    const btn = host.querySelector<HTMLElement>(".sess-btn")!;
    btn.focus();
    await act(async () => {
      btn.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true }));
    });
    expect(menu()).not.toBeNull();
    document.querySelector<HTMLElement>(".sess-menu .ui-menu-item")!.focus();
    return btn;
  };

  it("closes when a scroll moves the row, and hands focus back without scrolling to it", async () => {
    const btn = await open();
    const focus = vi.spyOn(btn, "focus");
    await scrollRail(host, row());
    expect(menu()).toBeNull();
    expect(focus).toHaveBeenCalledWith({ preventScroll: true });
  });

  it("stays open while the row does not move", async () => {
    await open();
    await scrollRail(host, row(), false);
    expect(menu()).not.toBeNull();
  });
});
