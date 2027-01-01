// Render test for the schedules rail section's LOAD-FAILURE branch. api() resolves a CP
// error as {error} rather than throwing, and the section used to fold that into an empty
// array — so a 401/5xx rendered as "no scheduled runs yet" and the schedule the user
// had just created looked deleted. This fixes the three states apart: real empty, load
// failed (rows kept), and recovery.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { scrollRail } from "../../test/scrollRail.ts";
import { t } from "../../lib/i18n/index.ts";

const scheduleList = vi.fn();
const scheduleApprove = vi.fn();
const scheduleRuns = vi.fn(async () => ({ runs: [] }));
const schedulePause = vi.fn();
const scheduleRunNow = vi.fn();
const scheduleDelete = vi.fn();
const shelf = vi.fn((): unknown => ({ sessions: null, pending: false }));
vi.mock("../sessions/useShelf.ts", () => ({ useShelf: () => null, useShelfRead: () => shelf() }));
vi.mock("./api.ts", () => ({
  teamsPermission: async () => null,
  scheduleList: (...a: unknown[]) => scheduleList(...a),
  scheduleRuns: (...a: unknown[]) => scheduleRuns(...(a as [])),
  schedulePause: (...a: unknown[]) => schedulePause(...a),
  scheduleResume: vi.fn(),
  scheduleRunNow: (...a: unknown[]) => scheduleRunNow(...a),
  scheduleDelete: (...a: unknown[]) => scheduleDelete(...a),
  scheduleUpdate: vi.fn(),
  scheduleApprove: (...a: unknown[]) => scheduleApprove(...a),
}));
// The conversation list is only needed to resolve working-set slugs — keep it off the network.
vi.mock("../chat/api.ts", () => ({ chatList: vi.fn(async () => ({ conversations: [] })) }));

const { SchedulesSection } = await import("./SchedulesSection.tsx");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
const { ConfirmProvider } = await import("../../ui/ConfirmProvider.tsx");
const { useTenantStore } = await import("../../core/store/tenant.ts");
const { useSessionsStore } = await import("../sessions/store.ts");

let root: Root | null = null;
let host: HTMLDivElement;

async function render(): Promise<void> {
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
}

const text = () => host.textContent || "";
const rows = () => host.querySelectorAll(".sched-row").length;
const failed = () => !!host.querySelector(".sched-load-err");
const ids = () => [...host.querySelectorAll<HTMLElement>(".sched-row")].map((r) => r.dataset.schedId);

beforeEach(() => {
  scheduleList.mockReset();
  scheduleApprove.mockReset();
  useTenantStore.setState({ tenant: "" });
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root?.unmount());
  root = null;
  host.remove();
  vi.useRealTimers();
});

const sched = { id: "sch_1", spec_kind: "cron", spec: "0 9 * * *", spec_label: "morning review", enabled: true };

describe("SchedulesSection reuse editor", () => {
  const pinned = "saaaaaa";
  const reuse = { ...sched, approval_pending: true, session_mode: "reuse", reuse_target: pinned };
  const returnButton = () => document.querySelector(".sched-return-to-edit");

  async function parkEditor() {
    useSessionsStore.setState({ sessions: [{ name: pinned, kind: "codex", alive: false }] });
    await render();
    await act(async () => host.querySelector<HTMLButtonElement>(".sched-approve-btn")!.click());
    const label = document.querySelector<HTMLInputElement>("#sched-label")!;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(label, "Unsaved");
      label.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => document.querySelector<HTMLElement>(".sched-dd .md-session-link")!.click());
    expect(returnButton()).not.toBeNull();
  }

  afterEach(() => useSessionsStore.setState({ sessions: [] }));

  it("clears the parked editor on tenant switch even while the new list is pending", async () => {
    scheduleList.mockResolvedValueOnce([reuse]).mockReturnValue(new Promise(() => {}));
    await parkEditor();

    await act(async () => useTenantStore.setState({ tenant: "other" }));
    expect(returnButton()).toBeNull();
    expect(document.querySelector(".sched-detail-modal")).toBeNull();
    const staleReview = host.querySelector<HTMLButtonElement>(".sched-approve-btn");
    await act(async () => staleReview?.click());
    expect(document.querySelector(".sched-detail-modal")).toBeNull();
  });

  it("starts a different schedule's editor with its own fields", async () => {
    scheduleList.mockResolvedValue([reuse, { ...reuse, id: "sch_2", spec_label: "Second schedule" }]);
    await parkEditor();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-sched-id="sch_2"] .sched-approve-btn')!.click());
    expect(returnButton()).toBeNull();
    expect(document.querySelector<HTMLInputElement>("#sched-label")?.value).toBe("Second schedule");
  });
});

describe("SchedulesSection load failures", () => {
  it("shows the empty message only for a genuinely empty list", async () => {
    scheduleList.mockResolvedValue([]);
    await render();
    expect(failed()).toBe(false);
    expect(text()).toContain(t("sched.empty"));
  });

  it("never renders a CP error as 'no schedules'", async () => {
    scheduleList.mockResolvedValue({ error: { code: "unauthenticated", message: "no gateway identity" } });
    await render();
    expect(failed()).toBe(true);
    expect(text()).not.toContain(t("sched.empty"));
  });

  it("keeps the rows it already had when a later poll fails", async () => {
    vi.useFakeTimers();
    scheduleList.mockResolvedValue([sched]);
    await render();
    expect(rows()).toBe(1);
    expect(failed()).toBe(false);

    scheduleList.mockResolvedValue({ error: { code: "http_502", message: "bad gateway" } });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(15000); // the next poll
    });
    expect(failed()).toBe(true);
    expect(rows()).toBe(1); // the rows on screen a moment ago are kept

    scheduleList.mockResolvedValue([sched]);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(15000);
    });
    expect(failed()).toBe(false); // once it recovers the banner just goes away
    expect(rows()).toBe(1);
  });

  it("retries on demand from the failure row", async () => {
    scheduleList.mockResolvedValue({ error: { code: "http_502", message: "bad gateway" } });
    await render();
    expect(scheduleList).toHaveBeenCalledTimes(1);

    scheduleList.mockResolvedValue([sched]);
    await act(async () => {
      host.querySelector<HTMLButtonElement>(".sched-retry")?.click();
    });
    await act(async () => {
      await Promise.resolve();
    });
    expect(scheduleList).toHaveBeenCalledTimes(2);
    expect(failed()).toBe(false);
    expect(rows()).toBe(1);
  });
});

// A tenant switch no longer restarts the poll period, so a tick can fire right after the switch.
// Its read must not keep the switch's own first read from replacing the previous tenant's rows
// when it fails first and the first read then succeeds (#4815).
describe("SchedulesSection tenant switch at a tick", () => {
  it("shows the new tenant's rows when the tick's read fails before the switch's first read answers", async () => {
    vi.useFakeTimers();
    useTenantStore.setState({ tenant: "t1" });
    scheduleList.mockResolvedValue([sched]);
    await render();
    expect(ids()).toEqual(["sch_1"]);

    const pending: ((v: unknown) => void)[] = [];
    scheduleList.mockImplementation(() => new Promise((resolve) => pending.push(resolve)));
    await act(async () => {
      await vi.advanceTimersByTimeAsync(14000);
    });
    await act(async () => {
      useTenantStore.setState({ tenant: "t2" });
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1000); // the tick, on the period started at mount
    });
    expect(pending).toHaveLength(2); // the switch's first read, then the tick's

    await act(async () => pending[1]!({ error: { code: "http_502", message: "bad gateway" } }));
    expect(failed()).toBe(true);
    await act(async () => pending[0]!([{ ...sched, id: "sch_t2" }]));
    expect(ids()).toEqual(["sch_t2"]);
    // The banner still reports the newest read, which failed.
    expect(failed()).toBe(true);
  });

  it("drops a read of the previous tenant that answers after the switch", async () => {
    useTenantStore.setState({ tenant: "t1" });
    const pending: ((v: unknown) => void)[] = [];
    scheduleList.mockImplementation(() => new Promise((resolve) => pending.push(resolve)));
    await render();
    await act(async () => {
      useTenantStore.setState({ tenant: "t2" });
    });
    expect(pending).toHaveLength(2);
    // The previous tenant's read answers first, while nothing for t2 has landed yet.
    await act(async () => pending[0]!([{ ...sched, id: "sch_t1" }]));
    expect(ids()).toEqual([]);
    await act(async () => pending[1]!([{ ...sched, id: "sch_t2" }]));
    expect(ids()).toEqual(["sch_t2"]);
  });

  it("keeps the newer list when an older read of the same tenant answers last", async () => {
    vi.useFakeTimers();
    const pending: ((v: unknown) => void)[] = [];
    scheduleList.mockImplementation(() => new Promise((resolve) => pending.push(resolve)));
    await render();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(15000);
    });
    expect(pending).toHaveLength(2);
    await act(async () => pending[1]!([{ ...sched, id: "newer" }]));
    await act(async () => pending[0]!([{ ...sched, id: "older" }]));
    expect(ids()).toEqual(["newer"]);
  });
});

// The route in from the notification centre (docs/log/38). A failed scheduled run shows up
// only in a notification, and WHY it did not run is only in that row's run history — so
// reveal must open the section and the history, not merely select the row.
describe("SchedulesSection reveal", () => {
  it("opens the section even when collapsed and loads that row's run history", async () => {
    localStorage.setItem("af-section-schedules", "0"); // the user had it collapsed
    scheduleList.mockResolvedValue([sched]);
    scheduleRuns.mockClear();
    await render();
    expect(host.querySelector(".sched-list")).toBeNull(); // collapsed = no body rendered

    const { useSchedulesStore } = await import("./store.ts");
    await act(async () => {
      useSchedulesStore.getState().revealSchedule("sch_1");
    });
    await act(async () => {
      await Promise.resolve();
    });
    expect(host.querySelector(".sched-list")).not.toBeNull();
    expect(scheduleRuns).toHaveBeenCalledWith("sch_1");
    expect(host.querySelector('[data-sched-id="sch_1"]')).not.toBeNull();
    localStorage.removeItem("af-section-schedules");
  });

  it("lists a row outside the active working set when it is asked for, and scrolls to it once it is there", async () => {
    const { setSetting } = await import("../../lib/settings.ts");
    const { useSchedulesStore } = await import("./store.ts");
    useSchedulesStore.setState({ reveal: { id: null, n: 0 } });
    const scrolled: string[] = [];
    Element.prototype.scrollIntoView = function (this: Element) {
      scrolled.push(this.getAttribute("data-sched-id") ?? "");
    };
    setSetting("workingSets", [{ id: "w1", name: "w1", repos: ["elsewhere"], convs: [], sessions: [], schedules: [] }]);
    setSetting("workingSetActive", "w1");
    scheduleList.mockResolvedValue([sched]);
    await render();
    expect(host.querySelector('[data-sched-id="sch_1"]')).toBeNull();
    await act(async () => useSchedulesStore.getState().revealSchedule("sch_1"));
    await act(async () => await new Promise((r) => setTimeout(r, 40)));
    expect(host.querySelector('[data-sched-id="sch_1"]')).not.toBeNull();
    expect(scrolled).toContain("sch_1");
    await act(async () => setSetting("workingSetActive", ""));
    await act(async () => setSetting("workingSetActive", "w1"));
    expect(host.querySelector('[data-sched-id="sch_1"]')).toBeNull();
    setSetting("workingSets", []);
    setSetting("workingSetActive", "");
  });
});

it("owes no scroll once another working set is chosen", async () => {
  const { setSetting } = await import("../../lib/settings.ts");
  const { useSchedulesStore } = await import("./store.ts");
  useSchedulesStore.setState({ reveal: { id: null, n: 0 } });
  const scrolled: string[] = [];
  Element.prototype.scrollIntoView = function (this: Element) {
    scrolled.push(this.getAttribute("data-sched-id") ?? "");
  };
  const set = (id: string) => ({ id, name: id, repos: [], convs: [], sessions: [], schedules: ["sch_1"] });
  setSetting("workingSets", [set("w1"), set("w2")]);
  setSetting("workingSetActive", "w1");
  let list!: (v: (typeof sched)[]) => void;
  scheduleList.mockReturnValue(new Promise<(typeof sched)[]>((r) => (list = r)));
  await render();
  await act(async () => useSchedulesStore.getState().revealSchedule("sch_1"));
  await act(async () => setSetting("workingSetActive", "w2"));
  await act(async () => list([sched]));
  await act(async () => await new Promise((r) => setTimeout(r, 40)));
  expect(host.querySelector('[data-sched-id="sch_1"]')).not.toBeNull();
  expect(scrolled).toEqual([]);
  setSetting("workingSets", []);
  setSetting("workingSetActive", "");
});

it("drops a scroll that was already booked when the tenant changes", async () => {
  const { useSchedulesStore } = await import("./store.ts");
  const { useTenantStore } = await import("../../core/store/tenant.ts");
  useSchedulesStore.setState({ reveal: { id: null, n: 0 } });
  const scrolled: string[] = [];
  Element.prototype.scrollIntoView = function (this: Element) {
    scrolled.push(this.getAttribute("data-sched-id") ?? "");
  };
  const frames = new Map<number, FrameRequestCallback>();
  let n = 0;
  vi.stubGlobal("requestAnimationFrame", (f: FrameRequestCallback) => (frames.set(++n, f), n));
  vi.stubGlobal("cancelAnimationFrame", (id: number) => frames.delete(id));
  const before = useTenantStore.getState().tenant;
  scheduleList.mockResolvedValue([sched]);
  await render();
  await act(async () => useSchedulesStore.getState().revealSchedule("sch_1"));
  expect(frames.size).toBeGreaterThan(0);
  scheduleList.mockReturnValue(new Promise(() => {}));
  await act(async () => useTenantStore.setState({ tenant: "other" }));
  await act(async () => frames.forEach((f) => f(0)));
  expect(scrolled).toEqual([]);
  vi.unstubAllGlobals();
  await act(async () => useTenantStore.setState({ tenant: before }));
});

// Sessions a schedule started are not in the repository tree; this view lists them.
describe("SchedulesSection scheduled sessions", () => {
  it("lists live scheduled runs with their spawned sessions, folds finished ones, and leaves others out", async () => {
    const { useSessionsStore } = await import("../sessions/store.ts");
    const s = (name: string, extra: Record<string, unknown>) => ({ name, title: name, kind: "claude", alive: true, ...extra });
    useSessionsStore.setState({
      sessions: [
        s("cron-live", { origin: "schedule", createdAt: "2026-11-02T00:00:00Z" }),
        s("cron-rev", { origin: "session", originSession: "cron-live", createdAt: "2026-11-02T01:00:00Z" }),
        s("cron-old", { origin: "schedule", alive: false, createdAt: "2026-11-01T00:00:00Z" }),
        s("mine", { origin: "user" }),
      ] as never,
    });
    scheduleList.mockResolvedValue([sched]);
    await render();
    const row = (n: string) => host.querySelector(`[data-sched-session="${n}"]`);
    // No schedule id: the group of their own, not under a row.
    expect(host.querySelector("[data-sched-sessions]")?.contains(row("cron-live"))).toBe(true);
    expect(row("cron-live")?.querySelectorAll(".sched-sess-kids li")).toHaveLength(1);
    expect(row("cron-old")).toBeNull();
    expect(row("mine")).toBeNull();
    await act(async () => host.querySelector<HTMLButtonElement>(".sched-sess-ended")!.click());
    expect(row("cron-old")).not.toBeNull();
    useSessionsStore.setState({ sessions: [] });
  });
});

describe("SchedulesSection late schedule list", () => {
  it("keeps a finished run's fold open when the late list moves it under its schedule row", async () => {
    const { useSessionsStore } = await import("../sessions/store.ts");
    useSessionsStore.setState({
      sessions: [{ name: "cron-old", title: "cron-old", kind: "claude", alive: false, origin: "schedule", scheduleId: "sch_1", createdAt: "2026-11-01T00:00:00Z" }] as never,
    });
    let answer: (v: unknown) => void = () => {};
    scheduleList.mockReturnValue(new Promise((r) => (answer = r)));
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    try {
      await render();
      await act(async () => {
        vi.advanceTimersByTime(5100); // the first-read wait ends: the run shows in the unscheduled group
      });
      const group = () => host.querySelector("[data-sched-sessions]");
      expect(group()).not.toBeNull();
      await act(async () => host.querySelector<HTMLButtonElement>(".sched-sess-ended")!.click());
      expect(group()!.querySelector('[data-sched-session="cron-old"]')).not.toBeNull();
      await act(async () => answer([sched]));
      const under = host.querySelector('[data-sched-sessions-of="sch_1"]');
      expect(group()).toBeNull();
      expect(under!.querySelector('[data-sched-session="cron-old"]')).not.toBeNull();
      expect(under!.querySelector(".sched-sess-ended")!.getAttribute("aria-expanded")).toBe("true");
    } finally {
      useSessionsStore.setState({ sessions: [] });
    }
  });
});

describe("SchedulesSection fold state across groups", () => {
  const ended = (name: string, scheduleId?: string) => ({ name, title: name, kind: "claude", alive: false, origin: "schedule", ...(scheduleId ? { scheduleId } : {}), createdAt: "2026-11-01T00:00:00Z" });
  const setup = async (sessions: unknown[]) => {
    const { useSessionsStore } = await import("../sessions/store.ts");
    useSessionsStore.setState({ sessions: sessions as never });
    scheduleList.mockResolvedValue([sched]);
    await render();
    return useSessionsStore;
  };
  const ariaOf = (sel: string) => host.querySelector(`${sel} .sched-sess-ended`)?.getAttribute("aria-expanded");

  it("keeps the row's fold closed when the unscheduled fold was closed", async () => {
    const store = await setup([ended("a")]);
    expect(ariaOf("[data-sched-sessions]")).toBe("false");
    store.setState({ sessions: [ended("a", "sch_1")] as never });
    await act(async () => {});
    expect(ariaOf('[data-sched-sessions-of="sch_1"]')).toBe("false");
    store.setState({ sessions: [] });
  });

  it("does not open a row's own finished runs because the unscheduled fold is open", async () => {
    const store = await setup([ended("a"), ended("b", "sch_1")]);
    await act(async () => host.querySelector<HTMLButtonElement>("[data-sched-sessions] .sched-sess-ended")!.click());
    expect(ariaOf('[data-sched-sessions-of="sch_1"]')).toBe("false");
    store.setState({ sessions: [] });
  });

  it("lets the member close the carried fold", async () => {
    const store = await setup([ended("a")]);
    await act(async () => host.querySelector<HTMLButtonElement>(".sched-sess-ended")!.click());
    store.setState({ sessions: [ended("a", "sch_1")] as never });
    await act(async () => {});
    const btn = () => host.querySelector<HTMLButtonElement>('[data-sched-sessions-of="sch_1"] .sched-sess-ended')!;
    expect(btn().getAttribute("aria-expanded")).toBe("true");
    await act(async () => btn().click());
    expect(btn().getAttribute("aria-expanded")).toBe("false");
    store.setState({ sessions: [] });
  });

  it("starts a new unscheduled fold closed after the group emptied", async () => {
    const store = await setup([ended("a")]);
    await act(async () => host.querySelector<HTMLButtonElement>(".sched-sess-ended")!.click());
    store.setState({ sessions: [] });
    await act(async () => {});
    expect(host.querySelector("[data-sched-sessions]")).toBeNull();
    store.setState({ sessions: [ended("c")] as never });
    await act(async () => {});
    expect(ariaOf("[data-sched-sessions]")).toBe("false");
    store.setState({ sessions: [] });
  });
});

describe("SchedulesSection fold state lifetime", () => {
  const ended = (name: string, extra: Record<string, unknown> = {}) => ({ name, title: name, kind: "claude", alive: false, origin: "schedule", createdAt: "2026-11-01T00:00:00Z", ...extra });
  const live = (name: string) => ended(name, { alive: true });
  const aria = () => host.querySelector("[data-sched-sessions] .sched-sess-ended")?.getAttribute("aria-expanded");

  it("keeps the fold open while a live run holds the group through ended -> live -> ended", async () => {
    const { useSessionsStore } = await import("../sessions/store.ts");
    useSessionsStore.setState({ sessions: [ended("a")] as never });
    scheduleList.mockResolvedValue([sched]);
    await render();
    await act(async () => host.querySelector<HTMLButtonElement>(".sched-sess-ended")!.click());
    useSessionsStore.setState({ sessions: [live("a")] as never });
    await act(async () => {});
    useSessionsStore.setState({ sessions: [ended("a")] as never });
    await act(async () => {});
    expect(aria()).toBe("true");
    useSessionsStore.setState({ sessions: [] });
  });

  it("keeps the fold open after a data update when the section is solo and its stored fold is closed", async () => {
    const { useSessionsStore } = await import("../sessions/store.ts");
    const { SoloSection } = await import("../../ui/Section.tsx");
    localStorage.setItem("af-section-schedules", "false");
    useSessionsStore.setState({ sessions: [ended("a")] as never });
    scheduleList.mockResolvedValue([sched]);
    await act(async () => {
      root!.render(
        <ToastProvider>
          <ConfirmProvider>
            <SoloSection>
              <SchedulesSection />
            </SoloSection>
          </ConfirmProvider>
        </ToastProvider>,
      );
    });
    await act(async () => {});
    await act(async () => host.querySelector<HTMLButtonElement>(".sched-sess-ended")!.click());
    useSessionsStore.setState({ sessions: [ended("a"), ended("b")] as never });
    await act(async () => {});
    expect(aria()).toBe("true");
    localStorage.removeItem("af-section-schedules");
    useSessionsStore.setState({ sessions: [] });
  });

  it("resets the folds when the section closes and reopens", async () => {
    const { useSessionsStore } = await import("../sessions/store.ts");
    useSessionsStore.setState({ sessions: [ended("a")] as never });
    scheduleList.mockResolvedValue([sched]);
    await render();
    await act(async () => host.querySelector<HTMLButtonElement>(".sched-sess-ended")!.click());
    const head = () => host.querySelector<HTMLButtonElement>(".ui-section-toggle")!;
    await act(async () => head().click());
    expect(host.querySelector("[data-sched-sessions]")).toBeNull();
    await act(async () => head().click());
    expect(aria()).toBe("false");
    localStorage.removeItem("af-section-schedules");
    useSessionsStore.setState({ sessions: [] });
  });
});

describe("SchedulesSection late list racing a section close", () => {
  // The list answer is delivered from inside the click that closes the section, through a
  // thenable that calls back synchronously: both updates take the click's lane and land in ONE
  // commit. (A promise answer, or two separate acts, commit the close first and the list second:
  // the carry then sees an already-reset fold and the race is never exercised.)
  it("does not carry a fold into a row when the section closes in the same commit as the late list", async () => {
    const { useSessionsStore } = await import("../sessions/store.ts");
    useSessionsStore.setState({
      sessions: [{ name: "cron-old", title: "cron-old", kind: "claude", alive: false, origin: "schedule", scheduleId: "sch_1", createdAt: "2026-11-01T00:00:00Z" }] as never,
    });
    const waiting: ((v: unknown) => void)[] = [];
    const thenable = { then: (cb: (v: unknown) => void) => (waiting.push(cb), { catch: () => {} }) };
    scheduleList.mockReturnValue(thenable);
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    try {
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
        vi.advanceTimersByTime(5100);
      });
      await act(async () => host.querySelector<HTMLButtonElement>(".sched-sess-ended")!.click());
      expect(host.querySelector(".sched-sess-ended")!.getAttribute("aria-expanded")).toBe("true");
      const toggle = host.querySelector<HTMLButtonElement>(".ui-section-toggle")!;
      toggle.addEventListener("click", () => waiting.forEach((cb) => cb([sched])));
      await act(async () => toggle.click());
      expect(host.querySelector(".sched-list")).toBeNull();
      await act(async () => toggle.click());
      expect(host.querySelector('[data-sched-sessions-of="sch_1"] .sched-sess-ended')!.getAttribute("aria-expanded")).toBe("false");
    } finally {
      localStorage.removeItem("af-section-schedules");
      useSessionsStore.setState({ sessions: [] });
    }
  });
});

describe("SchedulesSection scheduled sessions under a working set", () => {
  it("shows a root outside the set as a heading without a state or an open button", async () => {
    const { useSessionsStore } = await import("../sessions/store.ts");
    const { useReposStore } = await import("../repos/store.ts");
    const { createWorkingSet, setActiveWorkingSet, toggleWorkingSetMember, deleteWorkingSet } = await import("../../lib/workingSetsStore.ts");
    const s = (name: string, extra: Record<string, unknown>) => ({ name, title: name, kind: "claude", alive: true, ...extra });
    useReposStore.setState({ repos: [{ name: "a" }, { name: "b" }] as never });
    useSessionsStore.setState({
      sessions: [
        s("cron", { origin: "schedule", repo: "a", state: "question", createdAt: "2026-11-02T00:00:00Z" }),
        s("rev", { origin: "session", originSession: "cron", repo: "b", state: "working", createdAt: "2026-11-02T01:00:00Z" }),
      ] as never,
    });
    scheduleList.mockResolvedValue([sched]);
    const id = createWorkingSet("only B");
    toggleWorkingSetMember(id, "repos", "b");
    setActiveWorkingSet(id);
    try {
      await render();
      const root = host.querySelector('[data-sched-session="cron"]')!;
      expect(root.querySelector(":scope > .sched-sess-anchor")).not.toBeNull();
      expect(root.querySelector(":scope > .sched-sess-main")).toBeNull(); // nothing to open, no waiting dot
      expect(root.querySelectorAll(".sched-sess-kids .sched-sess-main")).toHaveLength(1);
    } finally {
      setActiveWorkingSet("");
      deleteWorkingSet(id);
      useSessionsStore.setState({ sessions: [] });
      useReposStore.setState({ repos: [] });
    }
  });
});

describe("SchedulesSection scheduled sessions under their schedule", () => {
  it("lists a run under the row of the schedule that started it, and the rest in the group", async () => {
    const { useSessionsStore } = await import("../sessions/store.ts");
    const s = (name: string, extra: Record<string, unknown>) => ({ name, title: name, kind: "claude", alive: true, ...extra });
    useSessionsStore.setState({
      sessions: [
        s("mine-run", { origin: "schedule", scheduleId: sched.id, createdAt: "2026-11-02T00:00:00Z" }),
        s("mine-kid", { origin: "session", originSession: "mine-run", createdAt: "2026-11-02T01:00:00Z" }),
        s("gone-run", { origin: "schedule", scheduleId: "deleted", createdAt: "2026-11-02T02:00:00Z" }),
        s("old-run", { origin: "schedule", createdAt: "2026-11-01T00:00:00Z" }),
      ] as never,
    });
    scheduleList.mockResolvedValue([sched]);
    await render();
    const under = host.querySelector(`[data-sched-sessions-of="${sched.id}"]`);
    expect(under?.querySelector('[data-sched-session="mine-run"]')?.querySelectorAll(".sched-sess-kids li")).toHaveLength(1);
    expect(under?.querySelector('[data-sched-session="gone-run"]')).toBeNull();
    // A deleted schedule's run and one without an id keep the group of their own.
    const group = host.querySelector("[data-sched-sessions]");
    expect(group?.querySelector('[data-sched-session="gone-run"]')).not.toBeNull();
    expect(group?.querySelector('[data-sched-session="old-run"]')).not.toBeNull();
    expect(group?.querySelector('[data-sched-session="mine-run"]')).toBeNull();
    useSessionsStore.setState({ sessions: [] });
  });
});

describe("SchedulesSection scheduled sessions before the schedule list has loaded", () => {
  const s = (name: string, extra: Record<string, unknown>) => ({ name, title: name, kind: "claude", alive: true, ...extra });
  const seed = async () => {
    const { useSessionsStore } = await import("../sessions/store.ts");
    useSessionsStore.setState({
      sessions: [
        s("mine-run", { origin: "schedule", scheduleId: sched.id, createdAt: "2026-11-02T00:00:00Z" }),
        s("old-run", { origin: "schedule", createdAt: "2026-11-01T00:00:00Z" }),
      ] as never,
    });
    return useSessionsStore;
  };

  it("holds back a run that names a schedule until the list settles, then files it under its row without a group flash", async () => {
    const store = await seed();
    let resolve: (v: unknown) => void = () => {};
    scheduleList.mockReturnValue(new Promise((r) => (resolve = r)));
    await render();
    const group = () => host.querySelector("[data-sched-sessions]");
    expect(host.querySelector('[data-sched-session="mine-run"]')).toBeNull();
    expect(group()?.querySelector('[data-sched-session="old-run"]')).not.toBeNull();
    await act(async () => resolve([sched]));
    await act(async () => {});
    expect(host.querySelector(`[data-sched-sessions-of="${sched.id}"] [data-sched-session="mine-run"]`)).not.toBeNull();
    expect(group()?.querySelector('[data-sched-session="mine-run"]')).toBeNull();
    store.setState({ sessions: [] });
  });

  it("shows the run in the group when the first read fails", async () => {
    const store = await seed();
    scheduleList.mockResolvedValue({ error: { code: "http_502", message: "bad gateway" } });
    await render();
    expect(host.querySelector("[data-sched-sessions]")?.querySelector('[data-sched-session="mine-run"]')).not.toBeNull();
    store.setState({ sessions: [] });
  });

  it("ends the wait when the first read never answers", async () => {
    vi.useFakeTimers();
    try {
      const store = await seed();
      scheduleList.mockReturnValue(new Promise(() => {}));
      await render();
      expect(host.querySelector('[data-sched-session="mine-run"]')).toBeNull();
      await act(async () => {
        vi.advanceTimersByTime(6000);
      });
      expect(host.querySelector("[data-sched-sessions]")?.querySelector('[data-sched-session="mine-run"]')).not.toBeNull();
      store.setState({ sessions: [] });
    } finally {
      vi.useRealTimers();
    }
  });

  it("does not let another tenant's failed read end this tenant's wait", async () => {
    const { useTenantStore } = await import("../../core/store/tenant.ts");
    const store = await seed();
    scheduleList.mockResolvedValue({ error: { code: "http_502", message: "bad gateway" } });
    await act(async () => useTenantStore.setState({ tenant: "A" } as never));
    await render();
    expect(host.querySelector('[data-sched-session="mine-run"]')).not.toBeNull(); // A failed: shown in the group
    scheduleList.mockReturnValue(new Promise(() => {}));
    await act(async () => useTenantStore.setState({ tenant: "B" } as never));
    await act(async () => {});
    expect(host.querySelector('[data-sched-session="mine-run"]')).toBeNull(); // B is still reading
    store.setState({ sessions: [] });
    await act(async () => useTenantStore.setState({ tenant: "" } as never));
  });

  it("waits again for a first read when the member returns to a tenant after another one expired", async () => {
    vi.useFakeTimers();
    const { useTenantStore } = await import("../../core/store/tenant.ts");
    try {
      const store = await seed();
      scheduleList.mockResolvedValue([sched]);
      await act(async () => useTenantStore.setState({ tenant: "A" } as never));
      await render();
      await act(async () => {
        vi.advanceTimersByTime(6000); // A's own wait expires
      });
      scheduleList.mockResolvedValue([{ ...sched, id: "sch_other" }]); // B lists another schedule
      await act(async () => useTenantStore.setState({ tenant: "B" } as never));
      await act(async () => {});
      scheduleList.mockReturnValue(new Promise(() => {}));
      await act(async () => useTenantStore.setState({ tenant: "A" } as never));
      await act(async () => {});
      expect(host.querySelector("[data-sched-sessions]")?.querySelector('[data-sched-session="mine-run"]') ?? null).toBeNull(); // A is reading again
      store.setState({ sessions: [] });
    } finally {
      vi.useRealTimers();
      await act(async () => useTenantStore.setState({ tenant: "" } as never));
    }
  });

  it("waits again when the member returns to a tenant whose first read had failed", async () => {
    const { useTenantStore } = await import("../../core/store/tenant.ts");
    try {
      const store = await seed();
      scheduleList.mockResolvedValue({ error: { code: "http_502", message: "bad gateway" } });
      await act(async () => useTenantStore.setState({ tenant: "A" } as never));
      await render();
      expect(host.querySelector('[data-sched-session="mine-run"]')).not.toBeNull(); // A failed: shown in the group
      scheduleList.mockReturnValue(new Promise(() => {})); // B and the second A never answer
      await act(async () => useTenantStore.setState({ tenant: "B" } as never));
      await act(async () => useTenantStore.setState({ tenant: "A" } as never));
      await act(async () => {});
      expect(host.querySelector("[data-sched-sessions]")?.querySelector('[data-sched-session="mine-run"]') ?? null).toBeNull();
      store.setState({ sessions: [] });
    } finally {
      await act(async () => useTenantStore.setState({ tenant: "" } as never));
    }
  });
});

// Poll ordering on useInterval (#4786): a slow older read must not overwrite a newer one, and an
// answer slower than the period must still show.
describe("SchedulesSection poll guards", () => {
  const defer = () => {
    let resolve!: (v: unknown) => void;
    const p = new Promise((r) => (resolve = r));
    return { p, resolve };
  };

  it("keeps the newest read when the slow initial read lands after a poll", async () => {
    vi.useFakeTimers();
    const first = defer();
    const second = defer();
    scheduleList.mockReturnValueOnce(first.p).mockReturnValueOnce(second.p);
    await render();
    await act(async () => void vi.advanceTimersByTime(15000));
    expect(scheduleList).toHaveBeenCalledTimes(2);
    await act(async () => second.resolve([{ ...sched, id: "sch_new", spec_label: "newer" }]));
    await act(async () => first.resolve([{ ...sched, id: "sch_old", spec_label: "older" }]));
    expect(text()).toContain("newer");
    expect(text()).not.toContain("older");
  });

  it("still shows an answer that takes longer than the poll period", async () => {
    vi.useFakeTimers();
    const first = defer();
    scheduleList.mockReturnValueOnce(first.p).mockReturnValue(new Promise(() => {}));
    await render();
    await act(async () => void vi.advanceTimersByTime(15000));
    expect(scheduleList).toHaveBeenCalledTimes(2); // the tick fired while the first read is still out
    await act(async () => first.resolve([sched]));
    expect(text()).toContain("morning review");
  });

  it("keeps a newer failure on screen when the older read succeeds afterwards", async () => {
    vi.useFakeTimers();
    const first = defer();
    scheduleList.mockReturnValueOnce(first.p).mockResolvedValueOnce({ error: { code: "http_502", message: "bad gateway" } });
    await render();
    await act(async () => void vi.advanceTimersByTime(15000));
    expect(failed()).toBe(true);
    await act(async () => first.resolve([sched]));
    expect(failed()).toBe(true);
  });
});

describe("SchedulesSection held schedules (#4631)", () => {
  it("marks a held row, offers the review action and hides its next run", async () => {
    scheduleList.mockResolvedValue([
      { ...sched, id: "sch_held", approval_pending: true, generation: 2, next_run_local: "tomorrow 09:00" },
      { ...sched, id: "sch_ok" },
    ]);
    await render();
    const held = host.querySelector('[data-sched-id="sch_held"]')!;
    const ok = host.querySelector('[data-sched-id="sch_ok"]')!;
    expect(held.textContent).toContain(t("sched.held_tag"));
    expect(held.querySelector(".sched-approve-btn")).not.toBeNull();
    expect(held.querySelector(".sched-next")).toBeNull();
    expect(ok.textContent).not.toContain(t("sched.held_tag"));
    expect(ok.querySelector(".sched-approve-btn")).toBeNull();
  });

  it("keeps Enter on the review button from toggling the run history", async () => {
    scheduleList.mockResolvedValue([{ ...sched, id: "sch_held", approval_pending: true, generation: 2 }]);
    await render();
    const btn = host.querySelector<HTMLButtonElement>(".sched-approve-btn")!;
    const main = host.querySelector(".sched-main")!;
    const ev = new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true });
    await act(async () => {
      btn.dispatchEvent(ev);
    });
    // The row's own key handler preventDefaults Enter to toggle the history: it must not see this one.
    expect(ev.defaultPrevented).toBe(false);
    expect(main.getAttribute("aria-expanded")).toBe("false");
  });
});

// After a 409 on approve the modal closes at once, but the rejected generation stays on screen
// until the re-read lands: its review button must not reopen it in that window (#4856).
describe("SchedulesSection held row after a 409", () => {
  const defer = () => {
    let resolve!: (v: unknown) => void;
    const p = new Promise((r) => (resolve = r));
    return { p, resolve };
  };
  const held = (generation: number) => ({ ...sched, id: "sch_held", approval_pending: true, generation });
  const reviewBtn = () => host.querySelector<HTMLButtonElement>(".sched-approve-btn")!;
  const menuDetail = () =>
    [...document.querySelectorAll<HTMLButtonElement>(".sched-menu .ui-menu-item")].find((b) => b.textContent?.includes(t("sched.detail")));
  const modalApprove = () =>
    [...document.querySelectorAll<HTMLButtonElement>(".sched-detail-modal button")].find((b) => b.textContent === t("sched.approve"));

  it("blocks reopening the stale version until the re-read lands, then opens the new one", async () => {
    const reread = defer();
    scheduleList
      .mockResolvedValueOnce([held(2)])
      .mockReturnValueOnce(reread.p)
      .mockResolvedValue([{ ...held(3), approval_pending: false }]); // the read after the approval
    scheduleApprove
      .mockResolvedValueOnce({ error: { code: "schedule_changed", message: "x" } })
      .mockResolvedValue({ ...held(3), approval_pending: false });
    await render();

    await act(async () => reviewBtn().click());
    expect(modalApprove()).toBeDefined();
    await act(async () => modalApprove()!.click());
    await act(async () => {
      await Promise.resolve();
    });

    // The modal is gone, the re-read started right after the 409 and has not answered.
    expect(document.querySelector(".sched-detail-modal")).toBeNull();
    expect(scheduleList).toHaveBeenCalledTimes(2);
    expect(reviewBtn().disabled).toBe(true);
    await act(async () => reviewBtn().click());
    expect(document.querySelector(".sched-detail-modal")).toBeNull();
    // The ⋯ menu's Details item opens the same modal, so it is held too.
    await act(async () => host.querySelector<HTMLButtonElement>(".sched-menu-btn")!.click());
    expect(menuDetail()!.disabled).toBe(true);
    await act(async () => menuDetail()!.click());
    expect(document.querySelector(".sched-detail-modal")).toBeNull();

    await act(async () => reread.resolve([held(3)]));
    expect(reviewBtn().disabled).toBe(false);
    expect(menuDetail()!.disabled).toBe(false);
    await act(async () => reviewBtn().click());
    expect(document.querySelector(".sched-detail-modal")).not.toBeNull();
    await act(async () => modalApprove()!.click());
    expect(scheduleApprove).toHaveBeenLastCalledWith("sch_held", 3);
  });

  it("keeps the first row held when a second one is refused before the re-read lands", async () => {
    const reread = defer();
    const second = defer();
    scheduleList
      .mockResolvedValueOnce([held(2), { ...held(5), id: "sch_b" }])
      .mockReturnValueOnce(reread.p)
      .mockReturnValueOnce(second.p);
    scheduleApprove.mockResolvedValue({ error: { code: "schedule_changed", message: "x" } });
    await render();
    const btns = () => [...host.querySelectorAll<HTMLButtonElement>(".sched-approve-btn")];
    // Rows are sorted; find each by its row id rather than by position.
    const btnOf = (id: string) => host.querySelector<HTMLButtonElement>(`[data-sched-id="${id}"] .sched-approve-btn`)!;
    expect(btns().length).toBe(2);

    await act(async () => btnOf("sch_held").click());
    await act(async () => modalApprove()!.click());
    await act(async () => {
      await Promise.resolve();
    });
    expect(btnOf("sch_held").disabled).toBe(true);
    // The open row B is refused while A's re-read is still pending.
    await act(async () => btnOf("sch_b").click());
    await act(async () => modalApprove()!.click());
    await act(async () => {
      await Promise.resolve();
    });
    expect(btnOf("sch_held").disabled).toBe(true);
    expect(btnOf("sch_b").disabled).toBe(true);
    await act(async () => second.resolve([held(3), { ...held(6), id: "sch_b" }]));
    expect(btns().map((b) => b.disabled)).toEqual([false, false]);
  });

  it("does not hold a row that was never refused", async () => {
    scheduleList.mockResolvedValue([held(2), { ...held(5), id: "sch_other" }]);
    await render();
    expect([...host.querySelectorAll<HTMLButtonElement>(".sched-approve-btn")].map((b) => b.disabled)).toEqual([false, false]);
  });
});

describe("SchedulesSection show_in_sessions", () => {
  it("publishes the flagged ids from the loaded list and clears them on unmount", async () => {
    const { useSchedulesStore } = await import("./store.ts");
    expect(useSchedulesStore.getState().shownIds.size).toBe(0);
    scheduleList.mockResolvedValue([{ ...sched, show_in_sessions: true }, { ...sched, id: "sch_2" }]);
    await render();
    expect([...useSchedulesStore.getState().shownIds]).toEqual(["sch_1"]);
    // A later poll that drops the flag takes the child out of the Sessions view again.
    scheduleList.mockResolvedValue([{ ...sched, show_in_sessions: false }]);
    await act(async () => {
      useTenantStore.setState({ tenant: "other" });
    });
    await act(async () => {
      await Promise.resolve();
    });
    expect(useSchedulesStore.getState().shownIds.size).toBe(0);
    scheduleList.mockResolvedValue([{ ...sched, show_in_sessions: true }]);
    await act(async () => {
      useTenantStore.setState({ tenant: "" });
    });
    await act(async () => {
      await Promise.resolve();
    });
    expect([...useSchedulesStore.getState().shownIds]).toEqual(["sch_1"]);
    await act(async () => root?.unmount());
    root = null;
    expect(useSchedulesStore.getState().shownIds.size).toBe(0);
  });
});

describe("SchedulesSection definitions under a working set", () => {
  it("places a launch target by its listed row: a parentless worktree is not its prefix's clone, a same-named path elsewhere is not the listed row", async () => {
    const { useReposStore } = await import("../repos/store.ts");
    const { createWorkingSet, setActiveWorkingSet, toggleWorkingSetMember, deleteWorkingSet } = await import("../../lib/workingSetsStore.ts");
    useReposStore.setState({
      repos: [
        { name: "app", path: "/home/dev/repos/app" },
        { name: "app@topic", path: "/home/dev/repos/app@topic", worktree: true },
        { name: "w@x", path: "/home/dev/repos/w@x", worktree: true, parent: "vendor" },
      ] as never,
    });
    const mk = (id: string, repo: string) => ({ ...sched, id, spec_label: id, repo });
    scheduleList.mockResolvedValue([
      mk("sch_app", "/home/dev/repos/app"),
      mk("sch_topic", "/home/dev/repos/app@topic"),
      mk("sch_listed", "/home/dev/repos/w@x"),
      mk("sch_elsewhere", "/home/dev/elsewhere/w@x"),
    ]);
    const id = createWorkingSet("app only");
    toggleWorkingSetMember(id, "repos", "app");
    setActiveWorkingSet(id);
    try {
      await render();
      const shown = () => [...host.querySelectorAll<HTMLElement>("[data-sched-id]")].map((e) => e.dataset.schedId).sort();
      expect(shown()).toEqual(["sch_app"]);
      toggleWorkingSetMember(id, "repos", "vendor");
      await act(async () => {});
      expect(shown()).toEqual(["sch_app", "sch_listed"]);
    } finally {
      setActiveWorkingSet("");
      deleteWorkingSet(id);
      useReposStore.setState({ repos: [] });
    }
  });
});

// A list read begun before a row action may have been served before the write: landing after the
// action's answer, it would put the old row back until the next poll (#5492).
describe("SchedulesSection slow list read around a row action", () => {
  const POLL = 15000;
  let pending: ((v: unknown) => void)[];
  const menuItem = (label: string) =>
    [...document.querySelectorAll<HTMLButtonElement>(".sched-menu .ui-menu-item")].find((b) => b.textContent?.includes(label))!;
  const rowAction = async (id: string, label: string) => {
    await act(async () => host.querySelector<HTMLButtonElement>(`[data-sched-id="${id}"] .sched-menu-btn`)!.click());
    await act(async () => menuItem(label).click());
  };
  const isPaused = (id: string) => host.querySelector(`[data-sched-id="${id}"]`)!.classList.contains("sched-paused");
  const paused = { ...sched, enabled: false };

  beforeEach(() => {
    vi.useFakeTimers();
    schedulePause.mockReset();
    scheduleRunNow.mockReset();
    scheduleDelete.mockReset();
    pending = [];
  });

  // First list on screen, then every later read is answered by hand, in any order.
  async function renderThenHold(list: unknown[]): Promise<void> {
    scheduleList.mockResolvedValueOnce(list).mockImplementation(() => new Promise((r) => pending.push(r)));
    await render();
  }
  const poll = () => act(async () => void (await vi.advanceTimersByTimeAsync(POLL)));

  it("keeps the paused row when the read begun before the pause lands after it", async () => {
    await renderThenHold([sched]);
    await poll();
    expect(pending).toHaveLength(1);
    schedulePause.mockResolvedValue(paused);
    await rowAction("sch_1", t("sched.pause"));
    expect(isPaused("sch_1")).toBe(true);
    expect(pending).toHaveLength(2); // the read the action started, instead of waiting for the poll

    await act(async () => pending[0]!([sched]));
    expect(isPaused("sch_1")).toBe(true);
    await act(async () => pending[1]!([{ ...paused, spec_label: "from the new read" }]));
    expect(isPaused("sch_1")).toBe(true);
    expect(text()).toContain("from the new read");
  });

  it("drops the old read even when both answers arrive before React commits", async () => {
    await renderThenHold([sched]);
    await poll();
    let answer!: (v: unknown) => void;
    schedulePause.mockReturnValue(new Promise((r) => (answer = r)));
    await rowAction("sch_1", t("sched.pause"));
    await act(async () => {
      answer(paused);
      await Promise.resolve();
      await Promise.resolve();
      pending[0]!([sched]);
    });
    expect(isPaused("sch_1")).toBe(true);
  });

  it("keeps a run-now result over the older read", async () => {
    await renderThenHold([sched]);
    await poll();
    scheduleRunNow.mockResolvedValue({ ...sched, spec_label: "queued" });
    await rowAction("sch_1", t("sched.run_now"));
    await act(async () => pending[0]!([sched]));
    expect(text()).toContain("queued");
  });

  it("does not bring a deleted row back", async () => {
    await renderThenHold([sched, { ...sched, id: "sch_2" }]);
    await poll();
    scheduleDelete.mockResolvedValue({ ok: true });
    await rowAction("sch_1", t("common.delete"));
    const confirmBtn = document.querySelector<HTMLButtonElement>(".ui-confirm-actions button:last-child")!;
    await act(async () => confirmBtn.click());
    expect(ids()).toEqual(["sch_2"]);
    await act(async () => pending[0]!([sched, { ...sched, id: "sch_2" }]));
    expect(ids()).toEqual(["sch_2"]);
  });

  it("still releases a row held by a 409 when another row's action drops its re-read", async () => {
    const held = { ...sched, id: "sch_held", approval_pending: true, generation: 2 };
    const review = () => host.querySelector<HTMLButtonElement>('[data-sched-id="sch_held"] .sched-approve-btn')!;
    await renderThenHold([sched, held]);
    scheduleApprove.mockResolvedValue({ error: { code: "schedule_changed", message: "x" } });
    await act(async () => review().click());
    await act(async () =>
      [...document.querySelectorAll<HTMLButtonElement>(".sched-detail-modal button")].find((b) => b.textContent === t("sched.approve"))!.click(),
    );
    expect(pending).toHaveLength(1); // the 409's re-read
    expect(review().disabled).toBe(true);

    schedulePause.mockResolvedValue(paused);
    await rowAction("sch_1", t("sched.pause"));
    await act(async () => pending[0]!([sched, { ...held, generation: 3 }]));
    expect(isPaused("sch_1")).toBe(true);
    expect(review().disabled).toBe(true); // no list has landed since the 409

    expect(pending).toHaveLength(2);
    await act(async () => pending[1]!([paused, { ...held, generation: 3 }])); // no poll in between
    expect(review().disabled).toBe(false);
    expect(isPaused("sch_1")).toBe(true);
  });

  it("leaves the new tenant's first read alone when the action answers after a switch", async () => {
    useTenantStore.setState({ tenant: "t1" });
    await renderThenHold([sched]);
    let answer!: (v: unknown) => void;
    schedulePause.mockReturnValue(new Promise((r) => (answer = r)));
    await rowAction("sch_1", t("sched.pause"));
    await act(async () => useTenantStore.setState({ tenant: "t2" }));
    expect(pending).toHaveLength(1);
    await act(async () => answer(paused));
    expect(pending).toHaveLength(1);
    await act(async () => pending[0]!([{ ...sched, id: "sch_t2" }]));
    expect(ids()).toEqual(["sch_t2"]);
  });

  // Answers a pause sent on the first visit to t1, after t1 -> t2 -> t1, with t2's rows on screen.
  async function answerOnSecondVisit(): Promise<void> {
    useTenantStore.setState({ tenant: "t1" });
    await renderThenHold([sched]);
    let answer!: (v: unknown) => void;
    schedulePause.mockReturnValue(new Promise((r) => (answer = r)));
    await rowAction("sch_1", t("sched.pause"));
    await act(async () => useTenantStore.setState({ tenant: "t2" }));
    await act(async () => pending[0]!([{ ...sched, id: "sch_t2" }]));
    await act(async () => useTenantStore.setState({ tenant: "t1" }));
    expect(pending).toHaveLength(2); // the second visit's first read
    await act(async () => answer(paused));
    expect(pending).toHaveLength(3); // the one the answer started
  }

  it("lets a later visit's first read replace the other tenant's rows, even if the extra read fails", async () => {
    await answerOnSecondVisit();
    expect(ids()).toEqual(["sch_t2"]);
    await act(async () => pending[2]!({ error: { code: "http_502", message: "bad gateway" } }));
    await act(async () => pending[1]!([paused]));
    expect(ids()).toEqual(["sch_1"]);
  });

  it("keeps waiting for a later visit's first read when only the extra read failed", async () => {
    useSessionsStore.setState({
      sessions: [{ name: "cron-1", title: "cron-1", kind: "claude", alive: true, origin: "schedule", scheduleId: "sch_1", createdAt: "2026-11-01T00:00:00Z" }] as never,
    });
    try {
      await answerOnSecondVisit();
      const run = () => host.querySelector('[data-sched-session="cron-1"]');
      expect(run()).toBeNull();
      await act(async () => pending[2]!({ error: { code: "http_502", message: "bad gateway" } }));
      expect(run()).toBeNull(); // not in the group of its own first, then moved under its row
      await act(async () => pending[1]!([paused]));
      expect(host.querySelector('[data-sched-sessions-of="sch_1"]')!.contains(run())).toBe(true);
    } finally {
      useSessionsStore.setState({ sessions: [] });
    }
  });

  it("drops an older poll on a later visit once that visit's list is on screen", async () => {
    useTenantStore.setState({ tenant: "t1" });
    await renderThenHold([sched]);
    let answer!: (v: unknown) => void;
    schedulePause.mockReturnValue(new Promise((r) => (answer = r)));
    await rowAction("sch_1", t("sched.pause"));
    await act(async () => useTenantStore.setState({ tenant: "t2" }));
    await act(async () => pending[0]!([{ ...sched, id: "sch_t2" }]));
    await act(async () => useTenantStore.setState({ tenant: "t1" }));
    await act(async () => pending[1]!([sched]));
    await poll();
    expect(pending).toHaveLength(3);
    await act(async () => answer(paused));
    await act(async () => pending[2]!([sched]));
    expect(isPaused("sch_1")).toBe(true);
  });

  it("corrects an old first read of a later visit with the read begun after the answer", async () => {
    await answerOnSecondVisit();
    await act(async () => pending[1]!([sched]));
    await act(async () => pending[2]!([paused]));
    expect(isPaused("sch_1")).toBe(true);
  });

  describe("a 409 and an older read answering together", () => {
    const held = { ...sched, id: "sch_held", approval_pending: true, generation: 2 };
    const review = () => host.querySelector<HTMLButtonElement>('[data-sched-id="sch_held"] .sched-approve-btn')!;
    const conflict = { error: { code: "schedule_changed", message: "x" } };
    let answer!: (v: unknown) => void;
    async function approveHeld(): Promise<void> {
      scheduleApprove.mockReturnValue(new Promise((r) => (answer = r)));
      await act(async () => review().click());
      await act(async () =>
        [...document.querySelectorAll<HTMLButtonElement>(".sched-detail-modal button")].find((b) => b.textContent === t("sched.approve"))!.click(),
      );
    }
    // In one act, so nothing is committed between the two answers.
    const together = (list: unknown[]) =>
      act(async () => {
        answer(conflict);
        await Promise.resolve();
        await Promise.resolve();
        pending[0]!(list);
      });

    it("keeps the row held until the read begun after the 409 lands", async () => {
      await renderThenHold([held]);
      await poll();
      await approveHeld();
      await together([held]);
      expect(review().disabled).toBe(true);
      expect(pending).toHaveLength(2);
      await act(async () => pending[1]!([{ ...held, generation: 3 }]));
      expect(review().disabled).toBe(false);
    });

    it("does not let a later visit's older first read lift the hold", async () => {
      useTenantStore.setState({ tenant: "t1" });
      await renderThenHold([held]);
      await approveHeld();
      await act(async () => useTenantStore.setState({ tenant: "t2" }));
      await act(async () => pending[0]!([{ ...sched, id: "sch_t2" }]));
      await act(async () => useTenantStore.setState({ tenant: "t1" }));
      await act(async () => answer(conflict));
      expect(pending).toHaveLength(3);
      await act(async () => pending[1]!([held])); // replaces t2's rows, but began before the 409
      expect(ids()).toEqual(["sch_held"]);
      expect(review().disabled).toBe(true);
      await act(async () => pending[2]!([{ ...held, generation: 3 }]));
      expect(review().disabled).toBe(false);
    });

    it("does not prolong a hold of the new tenant when the 409 is for the previous one", async () => {
      useTenantStore.setState({ tenant: "t1" });
      await renderThenHold([held]);
      await approveHeld();
      const first = answer;
      await act(async () => useTenantStore.setState({ tenant: "t2" }));
      await act(async () => pending[0]!([held]));
      await approveHeld();
      await act(async () => answer(conflict));
      expect(review().disabled).toBe(true);
      expect(pending).toHaveLength(2); // t2's own re-read
      await act(async () => first(conflict));
      await act(async () => pending[1]!([{ ...held, generation: 3 }]));
      expect(review().disabled).toBe(false);
    });

    it("does not touch the new tenant's list when the 409 is for the previous one", async () => {
      useTenantStore.setState({ tenant: "t1" });
      await renderThenHold([held]);
      await approveHeld();
      await act(async () => useTenantStore.setState({ tenant: "t2" }));
      await together([{ ...sched, id: "sch_t2" }]);
      expect(ids()).toEqual(["sch_t2"]);
      expect(pending).toHaveLength(1);
    });
  });
});

describe("schedule row menu under a scroll", () => {
  it("closes when a scroll moves the row", async () => {
    scheduleList.mockResolvedValue([sched]);
    await render();
    const menu = () => document.querySelector(".sched-menu");
    const wrap = () => host.querySelector<HTMLElement>(".sched-menu-wrap")!;
    await act(async () => host.querySelector<HTMLButtonElement>(".sched-menu-btn")!.click());
    expect(menu()).not.toBeNull();
    await scrollRail(host, wrap(), false);
    expect(menu()).not.toBeNull();
    await scrollRail(host, wrap());
    expect(menu()).toBeNull();
  });
});

describe("SchedulesSection run history of an archived session", () => {
  it("says the session is archived instead of offering to open it", async () => {
    scheduleList.mockResolvedValue([sched]);
    scheduleRuns.mockResolvedValue({ runs: [{ fired_at: "2026-12-01T00:00:00Z", status: "ok", session: "sgone01" }] } as never);
    const { useWorkspaceStore } = await import("../../core/store/workspace.ts");
    useWorkspaceStore.setState({ state: "running" });
    useSessionsStore.setState({ sessions: [], loaded: true });
    shelf.mockReturnValue({ sessions: null, pending: true });
    await render();
    const main = () => host.querySelector<HTMLElement>(".sched-main")!;
    // An earlier test's reveal request opens the history on its own.
    if (main().getAttribute("aria-expanded") !== "true") await act(async () => main().click());
    await act(async () => void (await new Promise((r) => setTimeout(r, 5))));
    const row = () => host.querySelector(".sched-run")!;
    expect(row().getAttribute("role")).toBeNull(); // not before the shelf answered
    expect(row().textContent).not.toContain("Archived");
    shelf.mockReturnValue({ sessions: [{ name: "sgone01" }], pending: false });
    await act(async () => useSessionsStore.setState({ sessions: [] }));
    expect(row().textContent).toContain("Archived");
    expect(row().getAttribute("role")).toBeNull();
  });
});
