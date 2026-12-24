import { afterAll, afterEach, beforeAll, describe, expect, it, vi } from "vitest";

const opened = vi.hoisted(() => ({
  calls: [] as Array<[string, boolean]>,
  menu: null as null | ((name: string, x: number, y: number) => void),
}));
vi.mock("../../sessions/SessionLinkMenu.tsx", () => ({ useSessionLinkMenu: () => opened.menu }));
vi.mock("../../sessions/open.ts", async (orig) => ({
  ...(await orig<typeof import("../../sessions/open.ts")>()),
  openSessionChat: (n: string) => opened.calls.push([n, false]),
  openSessionChatSplit: (n: string) => opened.calls.push([n, true]),
}));

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { ConfirmProvider } from "../../../ui/ConfirmProvider.tsx";
import { answerConfirm, confirmDialog } from "../../../test/confirmDialog.ts";
import { WatchesPanel } from "./WatchesPanel.tsx";
import { t } from "../../../lib/i18n/index.ts";
import { fmtDateTime, relTime, setFormatPrefs } from "../../../lib/intl.ts";
import { useWorkItemStore } from "../../workitems/store.ts";
import type { WorkItem } from "../../workitems/read.ts";
import { useWorkItemModal } from "../../workitems/modal.ts";
import type { SessionWatch } from "../../../core/api/client.ts";
import { useSessionsStore } from "../../sessions/store.ts";

let root: Root | null = null;
let host: HTMLDivElement | null = null;

// Keep one browser zone for all renders because browserTimeZone caches its result.
beforeAll(() => {
  vi.stubEnv("TZ", "Asia/Tokyo");
});
afterAll(() => {
  vi.unstubAllEnvs();
});

afterEach(() => {
  useWorkItemModal.getState().close();
  useWorkItemStore.setState({ payload: null });
  useSessionsStore.setState({ sessions: [] });
  opened.calls = [];
  opened.menu = null;
  act(() => root?.unmount());
  vi.useRealTimers();
  setFormatPrefs("auto", "auto");
  host?.remove();
  root = null;
  host = null;
});

const now = Date.parse("2026-11-12T10:00:00Z");
const pr: SessionWatch = {
  id: "w1",
  source: "github",
  ref: "o/r#1",
  types: ["pr.checks.completed", "pr.merged"],
  url: "https://github.com/o/r/pull/1",
};
const timer: SessionWatch = { id: "w2", source: "time", ref: "nightly gate", types: ["time.fired"], due: "2026-11-12T10:10:00Z" };
const run: SessionWatch = { id: "w3", source: "github_actions", ref: "o/r:run/55", types: ["ci.run.completed"], error: "HTTP 502" };

function mount(watches: SessionWatch[], onEnd?: (w: SessionWatch) => void, ending: ReadonlySet<string> = new Set(), liveClock = false) {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  act(() =>
    root!.render(
      <ConfirmProvider>
        <WatchesPanel watches={watches} ending={ending} onEnd={onEnd} now={liveClock ? undefined : now} />
      </ConfirmProvider>,
    ),
  );
}
const rows = () => Array.from(document.querySelectorAll<HTMLLIElement>(".mw-item"));

describe("WatchesPanel", () => {
  it("renders nothing without watches", () => {
    mount([]);
    expect(document.querySelector(".mirror-watches")).toBeNull();
  });

  it("shows a PR, a timer and an Actions run as three rows", () => {
    mount([pr, timer, run], vi.fn());
    expect(rows()).toHaveLength(3);
    expect(rows()[0].textContent).toContain(`${t("mirror.watch_type_checks_completed")} · ${t("mirror.watch_type_merged")}`);
    expect(rows()[0].querySelector(".codicon-git-pull-request")).not.toBeNull();
    expect(rows()[1].textContent).toContain(t("mirror.watch_in", { time: "10m" }));
    expect(rows()[1].querySelector(".codicon-clock")).not.toBeNull();
    expect(rows()[2].classList.contains("failing")).toBe(true);
    expect(rows()[2].querySelector(".mw-warn")?.textContent).toContain("HTTP 502");
    expect(rows()[0].classList.contains("failing")).toBe(false);
  });

  it("links only a github.com or bitbucket.org URL and renders ref as text", () => {
    const evil: SessionWatch = { id: "w9", source: "ext.x", ref: "<img src=x onerror=alert(1)>", types: [], url: "https://evil.example/x" };
    mount([pr, evil], vi.fn());
    expect(rows()[0].querySelector("a")?.getAttribute("href")).toBe("https://github.com/o/r/pull/1");
    expect(rows()[1].querySelector("a")).toBeNull();
    expect(rows()[1].querySelector("img")).toBeNull();
    expect(rows()[1].querySelector(".mw-ref")?.textContent).toBe("<img src=x onerror=alert(1)>");
  });

  it("names a Teams channel and says what is awaited, without ids", () => {
    const teams: SessionWatch = {
      id: "w9", source: "teams", ref: "00000000-0000-0000-0000-000000000001/19:x@thread.tacv2", name: "Support > Questions",
      types: ["teams.mention"], url: "https://teams.microsoft.com/l/channel/x", expires: "2026-11-19T10:00:00Z",
    };
    mount([teams, { ...teams, id: "w10", url: "https://teams.example/l/channel/x" }, { ...teams, id: "w11", source: "github" }, { ...teams, id: "w12", repliesUntil: teams.expires }]);
    const [row, other, github, replying] = rows();
    expect([row, replying].map((r) => r!.textContent!.includes(t("mirror.watch_replies")))).toEqual([false, true]);
    expect(row!.querySelector<HTMLAnchorElement>("a.mw-ref")!.textContent).toBe("Support > Questions");
    expect(row!.textContent).toContain(t("mirror.watch_type_teams_mention"));
    expect(row!.textContent).toContain(t("mirror.watch_until", { time: fmtDateTime(teams.expires!) }));
    expect(row!.innerHTML).not.toContain("thread.tacv2");
    expect([other, github].map((r) => r!.querySelector("a"))).toEqual([null, null]);
  });

  it("hides the end button for a read-only viewer but keeps the rows", () => {
    mount([pr, timer]);
    expect(rows()).toHaveLength(2);
    expect(document.querySelector(".mw-end")).toBeNull();
  });

  it("shows the due instant across midnight in the zone the member chose", async () => {
    expect(Intl.DateTimeFormat().resolvedOptions().timeZone).toBe("Asia/Tokyo");
    setFormatPrefs("ja-JP", "UTC");
    const watch = { ...timer, due: "2026-11-26T18:21:00Z" };
    const onEnd = vi.fn();
    mount([watch], onEnd);
    const label = rows()[0].querySelector(".mw-ref");
    expect(label?.textContent).toBe("2026/11/26 18:21:00");
    expect(label?.getAttribute("title")).toBe(timer.ref);
    await act(async () => document.querySelector<HTMLButtonElement>(".mw-end")!.click());
    expect(confirmDialog()!.querySelector("pre.ui-confirm-code")?.textContent).toBe(timer.ref);
    await answerConfirm(true);
    expect(onEnd).toHaveBeenCalledExactlyOnceWith(watch);
  });

  it("falls back to the browser zone when the member chose none", () => {
    expect(Intl.DateTimeFormat().resolvedOptions().timeZone).toBe("Asia/Tokyo");
    setFormatPrefs("ja-JP", "auto");
    mount([{ ...timer, due: "2026-11-26T18:21:00Z" }]);
    expect(rows()[0].querySelector(".mw-ref")?.textContent).toBe("2026/11/27 03:21:00");
  });

  it.each([undefined, "invalid"])("shows the timer ref when due is %s", (due) => {
    mount([{ ...timer, due }]);
    expect(rows()[0].querySelector(".mw-ref")?.textContent).toBe(timer.ref);
    expect(rows()[0].querySelector(".mw-left")).toBeNull();
  });

  it("ends only after the member confirms", async () => {
    const onEnd = vi.fn();
    mount([pr], onEnd);
    const btn = document.querySelector<HTMLButtonElement>(".mw-end")!;
    await act(async () => btn.click());
    expect(confirmDialog()!.querySelector("pre.ui-confirm-code")?.textContent).toBe("o/r#1");
    await answerConfirm(false);
    expect(onEnd).not.toHaveBeenCalled();
    await act(async () => btn.click());
    await answerConfirm(true);
    expect(onEnd).toHaveBeenCalledExactlyOnceWith(pr);
  });

  it("does not call for a watch that went while the dialog was open", async () => {
    const onEnd = vi.fn();
    mount([pr], onEnd);
    await act(async () => document.querySelector<HTMLButtonElement>(".mw-end")!.click());
    act(() =>
      root!.render(
        <ConfirmProvider>
          <WatchesPanel watches={[timer]} ending={new Set()} onEnd={onEnd} now={now} />
        </ConfirmProvider>,
      ),
    );
    await answerConfirm(true);
    expect(onEnd).not.toHaveBeenCalled();
  });

  it("disables the button while that watch is being ended", () => {
    mount([pr], vi.fn(), new Set(["w1"]));
    expect(document.querySelector<HTMLButtonElement>(".mw-end")!.disabled).toBe(true);
  });

  it("ticks a timer down on its own clock", () => {
    vi.useFakeTimers();
    vi.setSystemTime(now);
    mount([timer], vi.fn(), new Set(), true);
    expect(rows()[0].textContent).toContain(t("mirror.watch_in", { time: "10m" }));
    act(() => vi.advanceTimersByTime(5 * 60_000));
    expect(rows()[0].textContent).toContain(t("mirror.watch_in", { time: "5m" }));
    act(() => vi.advanceTimersByTime(6 * 60_000));
    expect(rows()[0].textContent).toContain(t("mirror.watch_due"));
  });

  describe("ticket links (#4010)", () => {
    const click = (a: Element, init: MouseEventInit = {}) => {
      const ev = new MouseEvent("click", { bubbles: true, cancelable: true, button: 0, ...init });
      act(() => {
        a.dispatchEvent(ev);
      });
      return ev;
    };
    const link = (i: number) => rows()[i].querySelector<HTMLAnchorElement>("a.mw-ref")!;

    it("opens the work item modal on a plain click and keeps the URL on the anchor", () => {
      mount([pr]);
      expect(link(0).getAttribute("href")).toBe("https://github.com/o/r/pull/1");
      const ev = click(link(0));
      expect(ev.defaultPrevented).toBe(true);
      const detail = useWorkItemModal.getState().detail;
      expect(detail?.item).toMatchObject({ provider: "github", key: "o/r#1" });
      expect(detail?.reference).toBe(true);
    });

    it("keeps the linked pull request URL on the stand-in of an uncached ticket", () => {
      mount([pr]);
      click(link(0));
      const detail = useWorkItemModal.getState().detail;
      expect(detail?.reference).toBe(true);
      expect(detail?.item.url).toBe("https://github.com/o/r/pull/1");
    });

    it("opens the cached row, read at click time, when the ticket is in the inbox", () => {
      mount([pr]);
      const row = { id: "x", queryId: "q", provider: "github", kind: "pr", key: "o/r#1", title: "Cached PR", state: "open", url: "https://github.com/o/r/pull/1", assignee: "", labels: [], labelColors: {}, repo: "o/r", updatedAt: "" } as unknown as WorkItem;
      // Arrives after the panel was drawn: the lookup must not be frozen at render.
      act(() => useWorkItemStore.setState({ payload: { items: [row], queries: [], fetchedAt: "", running: false, sessions: [] } }));
      click(link(0));
      const detail = useWorkItemModal.getState().detail;
      expect(detail?.reference).toBe(false);
      expect(detail?.item.title).toBe("Cached PR");
    });

    it("opens a Bitbucket pull request the same way", () => {
      mount([{ ...pr, source: "bitbucket", ref: "o/r#2", url: "https://bitbucket.org/o/r/pull-requests/2" }]);
      click(link(0));
      expect(useWorkItemModal.getState().detail?.item).toMatchObject({ provider: "bitbucket", key: "o/r#2" });
    });

    it("leaves a Ctrl/Cmd/Shift click to the tracker page", () => {
      mount([pr]);
      for (const init of [{ ctrlKey: true }, { metaKey: true }, { shiftKey: true }]) {
        expect(click(link(0), init).defaultPrevented).toBe(false);
      }
      expect(useWorkItemModal.getState().detail).toBeNull();
    });

    it("keeps the external link for a URL that names no ticket", () => {
      mount([{ ...pr, url: "https://github.com/o/r/compare/a...b" }]);
      expect(click(link(0)).defaultPrevented).toBe(false);
      expect(useWorkItemModal.getState().detail).toBeNull();
    });

    it("keeps a CI run row an external link", () => {
      mount([{ ...run, url: "https://github.com/o/r/actions/runs/55" }]);
      expect(link(0).target).toBe("_blank");
      expect(click(link(0)).defaultPrevented).toBe(false);
      expect(useWorkItemModal.getState().detail).toBeNull();
    });
  });

  describe("a fleet watch's session", () => {
    const fleet: SessionWatch = { id: "w7", source: "fleet", ref: "s4uyskj", types: ["fleet.session.idle"] };
    const session = { name: fleet.ref, kind: "claude", title: "Review checkout", branch: "main" } as const;

    it("links only the slug and shows the display name and launch branch beside it", () => {
      useSessionsStore.setState({ sessions: [session] });
      mount([fleet], vi.fn());
      const row = rows()[0];
      const a = row.querySelector<HTMLAnchorElement>("a.md-session-link")!;
      expect(a.textContent).toBe("s4uyskj");
      expect(row.querySelectorAll("a, [role=link]")).toHaveLength(1);
      expect(row.textContent).toMatch(/s4uyskj\s*Review checkout\s*main\s*session waiting for input/);
      expect(a.classList.contains("mw-ref")).toBe(true);
      expect(a.tabIndex).toBe(0);
      act(() => a.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true })));
      act(() => a.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, ctrlKey: true })));
      act(() => a.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, metaKey: true })));
      act(() => a.dispatchEvent(new MouseEvent("auxclick", { bubbles: true, cancelable: true, button: 1 })));
      act(() => a.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true })));
      act(() => a.dispatchEvent(new KeyboardEvent("keydown", { key: " ", bubbles: true, cancelable: true })));
      expect(opened.calls).toEqual([
        ["s4uyskj", false],
        ["s4uyskj", true],
        ["s4uyskj", true],
        ["s4uyskj", true],
        ["s4uyskj", false],
        ["s4uyskj", false],
      ]);
    });

    it("updates the name and branch from the catalog without replacing the slug link", () => {
      useSessionsStore.setState({ sessions: [session] });
      mount([fleet]);
      const link = rows()[0].querySelector("a")!;
      const hint = t("view.open_session", { name: fleet.ref });
      expect(link.title).toBe(`Review checkout\n${hint}`);
      act(() => useSessionsStore.setState({
        sessions: [{ ...session, title: "", label: "[AF:s4uyskj] Review queue", currentBranch: "fix/queue" }],
      }));
      expect(rows()[0].querySelector("a")).toBe(link);
      expect(rows()[0].textContent).toMatch(/s4uyskj\s*Review queue\s*fix\/queue\s*session waiting for input/);
      expect(rows()[0].textContent).not.toContain("main");
      expect(rows()[0].textContent).not.toContain("Review checkout");
      act(() => link.dispatchEvent(new MouseEvent("mouseenter")));
      expect(link.title).toBe(`Review queue\n${hint}`);
    });

    it("shows the error and still lets the member end a failing fleet watch", async () => {
      const failing = { ...fleet, error: "HTTP 502" };
      const onEnd = vi.fn();
      useSessionsStore.setState({ sessions: [session] });
      mount([failing], onEnd);
      const row = rows()[0];
      expect(row.matches(".mw-fleet.failing")).toBe(true);
      expect(row.querySelector(".mw-warn")?.textContent).toBe("HTTP 502");
      expect(row.querySelector(".mw-types")?.textContent).toBe("session waiting for input");
      await act(async () => row.querySelector<HTMLButtonElement>(".mw-end")!.click());
      await answerConfirm(true);
      expect(onEnd).toHaveBeenCalledExactlyOnceWith(failing);
    });

    it("shows no branch when neither branch field is set", () => {
      useSessionsStore.setState({ sessions: [{ ...session, branch: "" }] });
      mount([fleet]);
      expect(rows()[0].textContent).toMatch(/^s4uyskj\s*Review checkout\s*session waiting for input$/);
    });

    it("leaves a missing target as plain text even when other sessions are present", () => {
      useSessionsStore.setState({ sessions: [{ ...session, name: "sotherx" }] });
      mount([fleet], vi.fn());
      expect(rows()[0].querySelector("a")).toBeNull();
      expect(rows()[0].querySelector(".mw-ref")?.textContent).toBe("s4uyskj");
      expect(rows()[0].textContent).toMatch(/^s4uyskj\s*session waiting for input/);
    });

    it("follows the session appearing and disappearing while the row stays", () => {
      mount([fleet], vi.fn());
      act(() => useSessionsStore.setState({ sessions: [session] }));
      expect(rows()[0].querySelectorAll("a.md-session-link")).toHaveLength(1);
      expect(rows()[0].textContent).toContain("Review checkout");
      act(() => useSessionsStore.setState({ sessions: [] }));
      expect(rows()[0].querySelector("a")).toBeNull();
      expect(rows()[0].querySelector(".mw-ref")?.textContent).toBe("s4uyskj");
      expect(rows()[0].textContent).toMatch(/^s4uyskj\s*session waiting for input/);
      act(() => useSessionsStore.setState({ sessions: [session] }));
      const links = rows()[0].querySelectorAll("a.md-session-link");
      expect(links).toHaveLength(1);
      expect(links[0].textContent).toBe("s4uyskj");
    });

    it("opens the session menu on a right click under a host", () => {
      useSessionsStore.setState({ sessions: [session] });
      const menu = vi.fn();
      opened.menu = menu;
      mount([fleet]);
      const a = rows()[0].querySelector<HTMLAnchorElement>("a.md-session-link")!;
      act(() => a.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 5, clientY: 6 })));
      expect(menu).toHaveBeenCalledWith("s4uyskj", 5, 6);
    });
  });
});

describe("WatchesPanel PR view (#5454)", () => {
  const seen = (over: Partial<SessionWatch>): SessionWatch => ({
    ...pr,
    title: "Fix the <b>thing</b>",
    state: "open",
    checks: { state: "running", total: 12, pending: 9 },
    merge: "unknown",
    polledAt: "2026-11-12T09:55:00Z",
    ...over,
  });
  const chips = () => Array.from(document.querySelectorAll(".mw-chip")).map((c) => c.textContent);

  it("shows the title as plain text beside the unchanged reference link", () => {
    mount([seen({})]);
    const title = rows()[0].querySelector(".mw-title")!;
    expect(title.textContent).toBe("Fix the <b>thing</b>");
    expect(title.getAttribute("title")).toBe("Fix the <b>thing</b>");
    expect(title.querySelector("b")).toBeNull();
    expect(title.closest("a")).toBeNull();
    const links = rows()[0].querySelectorAll("a");
    expect(links).toHaveLength(1);
    expect(links[0].textContent).toBe("o/r#1");
  });

  it("keeps the progress when a check has failed but others still run", () => {
    mount([seen({ checks: { state: "running", total: 12, pending: 9, failed: 1 } })]);
    expect(chips()).toEqual([
      t("mirror.watch_chip_ci_running_n", { done: 3, total: 12 }),
      t("mirror.watch_chip_ci_failed_n", { count: 1 }),
    ]);
  });

  it("keeps a running chip with failures even when the provider does not count (Bitbucket)", () => {
    mount([seen({ checks: { state: "running", failed: 2 } })]);
    expect(chips()).toEqual([t("mirror.watch_chip_ci_running"), t("mirror.watch_chip_ci_failed_n", { count: 2 })]);
  });

  it("says when checks were left unread: no fraction, and failures are a lower bound", () => {
    mount([
      seen({ checks: { state: "running", total: 1001, pending: 3, failed: 2, partial: true } }),
      seen({ id: "w5", checks: { state: "failed", total: 1001, failed: 1, partial: true } }),
      seen({ id: "w6", checks: { state: "partial", total: 1001, partial: true } }),
    ]);
    const per = rows().map((r) => Array.from(r.querySelectorAll(".mw-chip")).map((c) => c.textContent));
    expect(per).toEqual([
      [t("mirror.watch_chip_ci_running_partial"), t("mirror.watch_chip_ci_failed_atleast", { count: 2 })],
      [t("mirror.watch_chip_ci_failed_atleast", { count: 1 })],
      [t("mirror.watch_chip_ci_partial")],
    ]);
  });

  it("shows the warning of a stale view even when there are no chips", () => {
    mount([seen({ checks: undefined, merge: "unknown", stale: true })]);
    expect(chips()).toEqual([]);
    const c = document.querySelector(".mw-chips")!;
    expect(c.querySelector(".codicon-warning")).not.toBeNull();
    expect(c.getAttribute("title")).toBe(t("mirror.watch_seen_title_stale", { time: relTime("2026-11-12T09:55:00Z", now) }));
  });

  it("labels the awaited events apart from the chips", () => {
    mount([seen({}), pr]);
    expect(rows()[0].querySelector(".mw-awaiting")?.textContent).toBe(`${t("mirror.watch_awaiting")} `);
    expect(rows()[1].querySelector(".mw-awaiting")).toBeNull();
  });

  it("marks chips that could not be refreshed and says so in the tooltip", () => {
    mount([seen({ stale: true })]);
    const c = document.querySelector(".mw-chips")!;
    expect(c.classList.contains("mw-stale")).toBe(true);
    expect(c.querySelector(".codicon-warning")).not.toBeNull();
    expect(c.getAttribute("title")).toBe(t("mirror.watch_seen_title_stale", { time: relTime("2026-11-12T09:55:00Z", now) }));
  });

  it("groups the reference and the title so a long one shrinks with it", () => {
    mount([seen({ ref: "https://github.com/some-owner/some-repository/pull/12345", title: "x".repeat(200) })], vi.fn());
    const id = rows()[0].querySelector(".mw-id")!;
    expect(Array.from(id.children).map((c) => c.className)).toEqual(["mw-ref", "mw-title"]);
    expect(rows()[0].querySelector(".mw-end")).not.toBeNull();
  });

  it("words CI progress, and says nothing for an unknown merge state", () => {
    mount([seen({})]);
    expect(chips()).toEqual([t("mirror.watch_chip_ci_running_n", { done: 3, total: 12 })]);
  });

  it.each([
    ["passed", { checks: { state: "passed", total: 4 }, merge: "mergeable" }, [t("mirror.watch_chip_ci_passed"), t("mirror.watch_chip_mergeable")]],
    ["failed with a count", { checks: { state: "failed", total: 4, failed: 2 } }, [t("mirror.watch_chip_ci_failed_n", { count: 2 })]],
    ["failed without a count", { checks: { state: "failed" } }, [t("mirror.watch_chip_ci_failed")]],
    ["running without counts", { checks: { state: "running" } }, [t("mirror.watch_chip_ci_running")]],
    ["a conflict", { checks: undefined, merge: "conflict" }, [t("mirror.watch_chip_conflict")]],
    ["merged", { state: "merged", checks: undefined, merge: undefined }, [t("mirror.watch_chip_merged")]],
    ["closed", { state: "closed", checks: undefined, merge: undefined }, [t("mirror.watch_chip_closed")]],
    ["a draft", { state: "draft", checks: undefined }, [t("mirror.watch_chip_draft")]],
  ] as Array<[string, Partial<SessionWatch>, string[]]>)("draws %s", (_n, over, want) => {
    mount([seen(over)]);
    expect(chips()).toEqual(want);
  });

  it("moves the read time on with the clock when no timer runs", () => {
    vi.useFakeTimers();
    vi.setSystemTime(Date.parse("2026-11-12T10:00:00Z"));
    mount([seen({ polledAt: "2026-11-12T10:00:00Z" })], undefined, new Set(), true);
    const first = document.querySelector(".mw-chips")!.getAttribute("title");
    act(() => {
      vi.setSystemTime(Date.parse("2026-11-12T10:10:00Z"));
      vi.advanceTimersByTime(16 * 1000);
    });
    expect(document.querySelector(".mw-chips")!.getAttribute("title")).not.toBe(first);
  });

  it("looks as before without a view, and a time watch never gets chips", () => {
    mount([pr, { ...timer, state: "open", checks: { state: "passed" } }]);
    for (const r of rows()) {
      expect(r.querySelector(".mw-title")).toBeNull();
      expect(r.querySelector(".mw-chips")).toBeNull();
      expect(r.classList.contains("mw-pr")).toBe(false);
    }
  });

  it("tells when the view was read, in the chips' tooltip", () => {
    mount([seen({})]);
    expect(document.querySelector(".mw-chips")?.getAttribute("title")).toBe(
      t("mirror.watch_seen_title", { time: relTime("2026-11-12T09:55:00Z", now) }),
    );
  });

  it("has a plain tooltip when the read time is unknown", () => {
    mount([seen({ polledAt: undefined })]);
    expect(document.querySelector(".mw-chips")?.getAttribute("title")).toBe(t("mirror.watch_seen_title_plain"));
  });

  it("keeps the view next to the error marker of a failing poll", () => {
    mount([seen({ error: "HTTP 502" })]);
    expect(rows()[0].querySelector(".mw-title")).not.toBeNull();
    expect(rows()[0].querySelector(".mw-warn")?.textContent).toContain("HTTP 502");
  });
});
