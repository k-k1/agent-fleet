// The activity bar's vertical scrub, end to end through the component: steps views, persists
// via showView, never also fires a tap, and stays out of the way of an overflowing column.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

const { api } = vi.hoisted(() => ({ api: vi.fn((..._args: unknown[]) => Promise.resolve({})) }));
vi.mock("../core/api/client.ts", async (importOriginal) => ({
  ...(await importOriginal<Record<string, unknown>>()),
  api: (...args: unknown[]) => api(...args),
}));

const device = vi.hoisted(() => ({ coarse: false }));
vi.mock("../lib/device.ts", async (importOriginal) => ({
  ...(await importOriginal<Record<string, unknown>>()),
  coarsePointer: () => device.coarse,
}));

import { ActivityBar } from "./ActivityBar.tsx";
import { useLeftRail } from "../core/store/leftRail.ts";
import { setSettings } from "../lib/settings.ts";
import type { RailView } from "../core/store/leftRail.ts";
import { BAR_STEP_DIST, BAR_SWIPE_UP_IS_NEXT } from "./barSwipe.ts";
import { LONG_PRESS_MS } from "./swipeGestures.ts";

// Past the 400ms click-swallow window.
const CLICK_WAIT = 500;

const g = globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean };
g.IS_REACT_ACT_ENVIRONMENT = true;
let root: Root | null = null;
let host: HTMLDivElement | null = null;

function touch(type: string, target: Element, x: number, y: number, extra: [number, number][] = []) {
  const e = new Event(type, { bubbles: true, cancelable: true });
  const all = type === "touchend" || type === "touchcancel" ? [] : [{ clientX: x, clientY: y }, ...extra.map(([a, b]) => ({ clientX: a, clientY: b }))];
  Object.defineProperty(e, "touches", { value: all });
  target.dispatchEvent(e);
}
const bar = () => host!.querySelector<HTMLElement>(".actbar")!;
const btn = (v: RailView) => host!.querySelector<HTMLButtonElement>(`.actbar-btn[data-rail-view="${v}"]`)!;
// "toward next": up when BAR_SWIPE_UP_IS_NEXT, otherwise down.
const toward = (next: boolean) => (next === BAR_SWIPE_UP_IS_NEXT ? -1 : 1) * (BAR_STEP_DIST + 10);

async function swipe(from: Element, next: boolean, dx = 0) {
  await act(async () => {
    touch("touchstart", from, 20, 200);
    touch("touchmove", from, 20 + dx, 200 + toward(next));
    touch("touchend", from, 20 + dx, 200 + toward(next));
  });
}

// The finger's y after travelling `steps` step distances (plus `px`) toward next from y0.
const Y0 = 300;
const at = (steps: number, px = 0) => Y0 + (BAR_SWIPE_UP_IS_NEXT ? -1 : 1) * (BAR_STEP_DIST * steps + px);

const down = (from: Element) => act(async () => touch("touchstart", from, 20, Y0));
// Each move gets its own act(), so React has re-rendered between them as it does in a browser.
const move = (from: Element, y: number, x = 20) => act(async () => touch("touchmove", from, x, y));
const lift = (from: Element) => act(async () => touch("touchend", from, 20, Y0));
const view = () => useLeftRail.getState().view;

function stubVibrate() {
  const vibrate = vi.fn(() => true);
  Object.defineProperty(navigator, "vibrate", { value: vibrate, configurable: true });
  return vibrate;
}

type BarProps = Partial<Parameters<typeof ActivityBar>[0]>;
const Shell = (props: BarProps) => {
  const view = useLeftRail((s) => s.view);
  return <ActivityBar view={view} shown foldable={false} schedulerEnabled {...props} />;
};
// Re-render the same Shell (same element type), so the bar and its listeners stay mounted.
const rerender = (props: BarProps) => act(async () => root!.render(<Shell {...props} />));
async function mount(props: BarProps = {}) {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  await rerender(props);
}

beforeEach(() => {
  device.coarse = false;
  localStorage.clear();
  setSettings({ railViewsOff: [], swipeSwitch: "auto" });
  useLeftRail.setState({ open: true, view: "assistant", swipeOverlay: false });
});
afterEach(async () => {
  vi.useRealTimers();
  delete (navigator as { vibrate?: unknown }).vibrate;
  if (root) await act(async () => root!.unmount());
  host?.remove();
  root = host = null;
});

describe("activity bar swipe", () => {
  it("steps to the next and previous view and persists the choice", async () => {
    await mount();
    await swipe(bar(), true);
    expect(useLeftRail.getState().view).toBe("workitems");
    expect(localStorage.getItem("af-left-view")).toBe("workitems");
    expect(btn("workitems").getAttribute("aria-pressed")).toBe("true");
    await swipe(bar(), false);
    expect(useLeftRail.getState().view).toBe("assistant");
  });

  it("moves the selection with the finger: down is the view below", async () => {
    // The shipped default of BAR_SWIPE_UP_IS_NEXT. Flip this together with the constant.
    await mount();
    await down(bar());
    await move(bar(), Y0 + BAR_STEP_DIST);
    expect(view()).toBe("workitems");
  });

  it("keeps stepping while the finger stays down, one view per step distance", async () => {
    useLeftRail.setState({ view: "sessions" });
    await mount();
    await down(bar());
    await move(bar(), at(1));
    expect(view()).toBe("active");
    await move(bar(), at(1, BAR_STEP_DIST - 1));
    expect(view()).toBe("active");
    await move(bar(), at(2));
    expect(view()).toBe("shared");
    await move(bar(), at(3, 5));
    expect(view()).toBe("terminals");
    // The leftover travel counts toward the next step.
    await move(bar(), at(4));
    expect(view()).toBe("assistant");
  });

  it("steps several views for one move that covers several distances", async () => {
    useLeftRail.setState({ view: "sessions" });
    await mount();
    await down(bar());
    await move(bar(), at(3, 10));
    expect(view()).toBe("terminals");
    expect(localStorage.getItem("af-left-view")).toBe("terminals");
  });

  it("steps again from where it is when moves arrive before a re-render", async () => {
    useLeftRail.setState({ view: "sessions" });
    await mount();
    await act(async () => {
      touch("touchstart", bar(), 20, Y0);
      touch("touchmove", bar(), 20, at(1));
      touch("touchmove", bar(), 20, at(2));
    });
    expect(view()).toBe("shared");
  });

  it("steps back when the finger moves back", async () => {
    useLeftRail.setState({ view: "sessions" });
    await mount();
    await down(bar());
    await move(bar(), at(2));
    expect(view()).toBe("shared");
    await move(bar(), at(1));
    expect(view()).toBe("active");
    await move(bar(), at(0));
    expect(view()).toBe("sessions");
  });

  it("ignores sideways drift once a step was taken", async () => {
    useLeftRail.setState({ view: "sessions" });
    await mount();
    await down(bar());
    await move(bar(), at(1));
    await move(bar(), at(2), 200);
    expect(view()).toBe("shared");
  });

  it("outlasts the long-press window once a step was taken", async () => {
    vi.useFakeTimers();
    useLeftRail.setState({ view: "sessions" });
    await mount();
    await down(bar());
    await move(bar(), at(1));
    vi.advanceTimersByTime(LONG_PRESS_MS * 3);
    await move(bar(), at(2));
    expect(view()).toBe("shared");
  });

  it("stops at the end, buzzes once, and answers a reversal after one step distance", async () => {
    const vibrate = stubVibrate();
    useLeftRail.setState({ view: "memory" });
    await mount();
    await down(bar());
    await move(bar(), at(3));
    expect(view()).toBe("files");
    expect(vibrate).toHaveBeenCalledTimes(1);
    await move(bar(), at(5));
    await move(bar(), at(5, 20));
    await move(bar(), at(8));
    expect(view()).toBe("files");
    expect(vibrate).toHaveBeenCalledTimes(1);
    await move(bar(), at(8, -(BAR_STEP_DIST - 1)));
    expect(view()).toBe("files");
    await move(bar(), at(7));
    expect(view()).toBe("schedules");
    expect(vibrate).toHaveBeenCalledTimes(1);
    // Reaching the end again is a new arrival.
    await move(bar(), at(8));
    expect(view()).toBe("files");
    expect(vibrate).toHaveBeenCalledTimes(2);
  });

  it("forgets the overshoot even when it is shorter than a step", async () => {
    useLeftRail.setState({ view: "schedules" });
    await mount();
    await down(bar());
    await move(bar(), at(1));
    expect(view()).toBe("files");
    await move(bar(), at(1, 30));
    await move(bar(), at(0, 30));
    expect(view()).toBe("schedules");
  });

  it("buzzes once when a scrub starts at an end and pushes outward", async () => {
    const vibrate = stubVibrate();
    useLeftRail.setState({ view: "files" });
    await mount();
    await down(bar());
    await move(bar(), at(1));
    await move(bar(), at(2));
    await move(bar(), at(3));
    expect(view()).toBe("files");
    expect(vibrate).toHaveBeenCalledTimes(1);
    await move(bar(), at(2));
    expect(view()).toBe("schedules");
  });

  it("clamps at the top end too", async () => {
    const vibrate = stubVibrate();
    useLeftRail.setState({ view: "active" });
    await mount();
    await down(bar());
    await move(bar(), at(-4));
    expect(view()).toBe("sessions");
    expect(vibrate).toHaveBeenCalledTimes(1);
    await move(bar(), at(-3));
    expect(view()).toBe("active");
  });

  it("does not tap after a multi-step scrub that returns to its start", async () => {
    await mount();
    const onClick = vi.fn();
    host!.addEventListener("click", onClick);
    const files = btn("files");
    await down(files);
    await move(files, at(-3));
    await move(files, at(0));
    await lift(files);
    await act(async () => files.click()); // the click a browser would add after touchend
    expect(onClick).not.toHaveBeenCalled();
    expect(view()).toBe("assistant");
  });

  it("goes on when the button it started on leaves the bar mid-gesture", async () => {
    // Memo is turned off but on screen: its icon goes as soon as the scrub leaves it.
    setSettings({ railViewsOff: ["memo"] });
    useLeftRail.setState({ view: "memo" });
    await mount();
    const memo = btn("memo");
    await down(memo);
    await move(memo, at(1));
    expect(view()).toBe("autorun");
    expect(memo.isConnected).toBe(false);
    await move(memo, at(2));
    expect(view()).toBe("memory");
    await lift(memo);
    await move(memo, at(3));
    expect(view()).toBe("memory");
  });

  it("stops stepping when the gesture goes off mid-scrub", async () => {
    await mount();
    await down(bar());
    await move(bar(), at(1));
    await rerender({ shown: false });
    await move(bar(), at(3));
    expect(view()).toBe("workitems");
  });

  it("stops stepping once a second finger lands", async () => {
    await mount();
    await down(bar());
    await move(bar(), at(1));
    await act(async () => touch("touchmove", bar(), 20, at(1), [[200, 200]]));
    await move(bar(), at(3));
    expect(view()).toBe("workitems");
  });

  it("stops when a second finger lands outside the bar, even if the first holds still", async () => {
    await mount();
    await down(bar());
    await move(bar(), at(1));
    await act(async () => touch("touchstart", document.body, 200, 200, [[20, at(1)]]));
    await act(async () => touch("touchend", document.body, 200, 200));
    await move(bar(), at(3));
    expect(view()).toBe("workitems");
  });

  it("does not open the menu when the pressed button leaves the bar before the first step", async () => {
    vi.useFakeTimers();
    await mount({ schedulerEnabled: true });
    const sched = btn("schedules");
    await act(async () => {
      const press = new Event("pointerdown", { bubbles: true });
      Object.defineProperty(press, "pointerType", { value: "touch" });
      sched.dispatchEvent(press);
      touch("touchstart", sched, 20, Y0);
    });
    await rerender({ schedulerEnabled: false });
    expect(sched.isConnected).toBe(false);
    await move(sched, at(1));
    await act(async () => vi.advanceTimersByTime(LONG_PRESS_MS * 2));
    expect(view()).toBe("workitems");
    expect(document.querySelector(".actbar-menu")).toBeNull();
  });

  it("goes on past an end once an icon comes back beyond it", async () => {
    const vibrate = stubVibrate();
    setSettings({ railViewsOff: ["sessions"] });
    useLeftRail.setState({ view: "shared" });
    await mount();
    await down(bar());
    await move(bar(), at(-1));
    expect(view()).toBe("active");
    await move(bar(), at(-2));
    expect(view()).toBe("active");
    await act(async () => setSettings({ railViewsOff: [] }));
    await move(bar(), at(-3));
    expect(view()).toBe("sessions");
    expect(vibrate).toHaveBeenCalledTimes(2);
  });

  it("slides the selection mark to the view it lands on, and hides it with no view on screen", async () => {
    await mount();
    const mark = () => host!.querySelector<HTMLElement>(".actbar-indicator")!;
    const buttons = [...host!.querySelectorAll<HTMLElement>(".actbar-btn")];
    buttons.forEach((b, i) => Object.defineProperty(b, "offsetTop", { value: i * 44, configurable: true }));
    await down(bar());
    await move(bar(), at(1));
    expect(mark().hidden).toBe(false);
    expect(mark().style.transform).toBe(`translateY(${buttons.indexOf(btn("workitems")) * 44}px)`);
    await move(bar(), at(2));
    expect(mark().style.transform).toBe(`translateY(${buttons.indexOf(btn("memo")) * 44}px)`);
    await rerender({ shown: false });
    expect(mark().hidden).toBe(true);
  });

  it("steps Sessions, Active, Shared, Terminals, Assistants in that order", async () => {
    useLeftRail.setState({ view: "sessions" });
    await mount();
    await swipe(bar(), true);
    expect(useLeftRail.getState().view).toBe("active");
    await swipe(bar(), true);
    expect(useLeftRail.getState().view).toBe("shared");
    await swipe(bar(), true);
    expect(useLeftRail.getState().view).toBe("terminals");
    await swipe(bar(), true);
    expect(useLeftRail.getState().view).toBe("assistant");
  });

  it("clamps at the ends", async () => {
    useLeftRail.setState({ view: "files" });
    await mount();
    await swipe(bar(), true);
    expect(useLeftRail.getState().view).toBe("files");
  });

  it("skips Schedules when the scheduler is off", async () => {
    useLeftRail.setState({ view: "memory" });
    await mount({ schedulerEnabled: false });
    await swipe(bar(), true);
    expect(useLeftRail.getState().view).toBe("files");
  });

  it("starts from a launcher button too, but never targets it", async () => {
    await mount();
    const home = host!.querySelector<HTMLElement>('[data-launch="home"]')!;
    await swipe(home, true);
    expect(useLeftRail.getState().view).toBe("workitems");
  });

  it("does not fire the tap of the button the swipe started on", async () => {
    await mount();
    const onClick = vi.fn();
    host!.addEventListener("click", onClick);
    const files = btn("files");
    await swipe(files, true);
    await act(async () => files.click()); // the click a browser would add after touchend
    expect(onClick).not.toHaveBeenCalled();
    expect(useLeftRail.getState().view).toBe("workitems");
  });

  it("lets the next, unrelated tap through (suppression does not leak)", async () => {
    await mount();
    await swipe(btn("files"), true);
    await act(async () => touch("touchstart", btn("memo"), 20, 100));
    await act(async () => btn("memo").click());
    expect(useLeftRail.getState().view).toBe("memo");
  });

  it("lets a late click through once the swallow window has passed", async () => {
    vi.useFakeTimers();
    await mount();
    await swipe(btn("files"), true);
    vi.advanceTimersByTime(1000);
    await act(async () => btn("memo").click());
    expect(useLeftRail.getState().view).toBe("memo");
  });

  it("still taps normally", async () => {
    await mount();
    await act(async () => {
      touch("touchstart", btn("files"), 20, 200);
      touch("touchmove", btn("files"), 21, 203);
      touch("touchend", btn("files"), 21, 203);
      btn("files").click();
    });
    expect(useLeftRail.getState().view).toBe("files");
  });

  it("leaves an overflowing column to native scrolling", async () => {
    await mount();
    Object.defineProperty(bar(), "scrollHeight", { value: 500, configurable: true });
    Object.defineProperty(bar(), "clientHeight", { value: 300, configurable: true });
    await swipe(bar(), true);
    expect(useLeftRail.getState().view).toBe("assistant");
  });

  it("ignores a mostly horizontal drag", async () => {
    await mount();
    await swipe(bar(), true, 80);
    expect(useLeftRail.getState().view).toBe("assistant");
  });

  it("is off on a mouse machine (foldable, not coarse) or while the left pane is closed", async () => {
    await mount({ foldable: true });
    await swipe(bar(), true);
    expect(useLeftRail.getState().view).toBe("assistant");
    await act(async () => root!.unmount());
    host!.remove();
    root = host = null;
    await mount({ shown: false });
    await swipe(bar(), true);
    expect(useLeftRail.getState().view).toBe("assistant");
  });

  it("works on a touch tablet while the left pane is shown, and a lift does not fold the pane", async () => {
    device.coarse = true;
    await mount({ foldable: true });
    expect(bar().hasAttribute("data-fits")).toBe(true);
    await swipe(btn("assistant"), true);
    expect(view()).toBe("workitems");
    await act(async () => btn("workitems").click());
    expect(useLeftRail.getState().open).toBe(true);
    await rerender({ foldable: true, shown: false });
    await swipe(bar(), true);
    expect(view()).toBe("workitems");
  });

  it("follows the setting over what the device reports, without a remount", async () => {
    await mount({ foldable: true });
    await swipe(bar(), true);
    expect(view()).toBe("assistant");
    await act(async () => setSettings({ swipeSwitch: "on" }));
    await swipe(bar(), true);
    expect(view()).toBe("workitems");
    device.coarse = true;
    await act(async () => setSettings({ swipeSwitch: "off" }));
    expect(bar().hasAttribute("data-fits")).toBe(false);
    await swipe(bar(), true);
    expect(view()).toBe("workitems");
    await rerender({ foldable: false });
    await swipe(bar(), true);
    expect(view()).toBe("workitems");
  });

  it("drops the candidate on a second finger or after the long-press window", async () => {
    vi.useFakeTimers();
    await mount();
    await act(async () => {
      touch("touchstart", bar(), 20, 300);
      touch("touchmove", bar(), 20, 300 + toward(true), [[200, 200]]);
    });
    expect(useLeftRail.getState().view).toBe("assistant");
    await act(async () => {
      touch("touchstart", bar(), 20, 300);
      vi.advanceTimersByTime(LONG_PRESS_MS + 10);
      touch("touchmove", bar(), 20, 300 + toward(true));
    });
    expect(useLeftRail.getState().view).toBe("assistant");
  });

  it("marks a fitting column for touch-action and announces the new view", async () => {
    await mount();
    expect(bar().hasAttribute("data-fits")).toBe(true);
    await swipe(bar(), true);
    expect(host!.querySelector(".actbar-live")!.textContent).not.toBe("");
  });

  it("does not swallow a mouse click that lands after a committed swipe", async () => {
    await mount();
    await swipe(btn("files"), true);
    const ev = new MouseEvent("click", { bubbles: true, cancelable: true });
    Object.defineProperty(ev, "pointerType", { value: "mouse" });
    await act(async () => btn("memo").dispatchEvent(ev));
    expect(useLeftRail.getState().view).toBe("memo");
  });

  it("does not swallow a click once the gesture is off (width grew past a phone)", async () => {
    await mount();
    await swipe(btn("files"), true);
    await rerender({ foldable: true });
    await act(async () => btn("memo").click());
    expect(useLeftRail.getState().view).toBe("memo");
  });

  it("releases the suppression when the swipe's start button is removed mid-gesture", async () => {
    vi.useFakeTimers();
    await mount({ schedulerEnabled: true });
    const sched = btn("schedules");
    await act(async () => {
      touch("touchstart", sched, 20, 300);
      touch("touchmove", sched, 20, 300 + toward(true));
    });
    await rerender({ schedulerEnabled: false });
    expect(sched.isConnected).toBe(false);
    // The detached button's touchend does not bubble to the bar.
    await act(async () => touch("touchend", sched, 0, 0));
    vi.advanceTimersByTime(CLICK_WAIT);
    await act(async () => btn("memo").click());
    expect(useLeftRail.getState().view).toBe("memo");
  });

  it("releases the suppression on touchcancel", async () => {
    await mount();
    await act(async () => {
      touch("touchstart", bar(), 20, 300);
      touch("touchmove", bar(), 20, 300 + toward(true));
      touch("touchcancel", bar(), 0, 0);
    });
    await act(async () => btn("memo").click());
    expect(useLeftRail.getState().view).toBe("memo");
  });

  it("does nothing while the page is pinch-zoomed", async () => {
    await mount();
    const vv = { width: window.innerWidth / 2 } as VisualViewport;
    Object.defineProperty(window, "visualViewport", { value: vv, configurable: true });
    await swipe(bar(), true);
    delete (window as { visualViewport?: unknown }).visualViewport;
    expect(useLeftRail.getState().view).toBe("assistant");
  });

  it("only marks the column for touch-action while the gesture is live and the column fits", async () => {
    await mount({ foldable: true });
    expect(bar().hasAttribute("data-fits")).toBe(false);
    await act(async () => root!.unmount());
    host!.remove();
    root = host = null;
    await mount({ shown: false });
    expect(bar().hasAttribute("data-fits")).toBe(false);
    await act(async () => root!.unmount());
    host!.remove();
    root = host = null;
    await mount();
    expect(bar().hasAttribute("data-fits")).toBe(true);
    Object.defineProperty(bar(), "scrollHeight", { value: 500, configurable: true });
    Object.defineProperty(bar(), "clientHeight", { value: 300, configurable: true });
    await act(async () => window.dispatchEvent(new Event("resize")));
    expect(bar().hasAttribute("data-fits")).toBe(false);
  });

  it("re-announces a repeat swipe to the same view and clears the text afterwards", async () => {
    vi.useFakeTimers();
    await mount();
    const live = () => host!.querySelector(".actbar-live")!.textContent;
    await swipe(bar(), true);
    expect(live()).not.toBe("");
    await act(async () => vi.advanceTimersByTime(1100));
    expect(live()).toBe("");
    await act(async () => btn("sessions").click());
    await swipe(bar(), true);
    expect(live()).not.toBe("");
    await act(async () => vi.advanceTimersByTime(CLICK_WAIT));
    await act(async () => btn("files").click());
    expect(live()).toBe("");
  });
});
