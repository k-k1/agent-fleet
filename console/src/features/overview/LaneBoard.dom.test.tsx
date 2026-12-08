// Render test for the overview's lane view (ADR 0143 decisions 6 to 8): the real SessionsOverview,
// grouped by lane, and where each control of a work-item card leads.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

type Session = import("../../types/session.ts").Session;
type SessionWorkLink = import("../../types/session.ts").SessionWorkLink;
type WorkItem = import("../workitems/read.ts").WorkItem;

const openSessionFromList = vi.fn((_s: Session, _split: boolean, _running: boolean) => true);
vi.mock("../sessions/open.ts", () => ({
  openSessionFromList: (s: Session, split: boolean, running: boolean) => openSessionFromList(s, split, running),
  openSessionTerminal: () => {},
  openSessionChat: () => {},
}));
const startWorkItemPolling = vi.fn(() => () => {});
vi.mock("../workitems/store.ts", async (original) => ({
  ...(await original<typeof import("../workitems/store.ts")>()),
  startWorkItemPolling: () => startWorkItemPolling(),
}));

// A stand-in that counts its mounts: a dialog that is remounted has lost what was typed in it.
const shareMounts = vi.fn();
vi.mock("../sharing/ShareCreateModal.tsx", async () => {
  const { useEffect } = await import("react");
  return {
    ShareCreateModal: ({ initialTarget }: { initialTarget: string }) => {
      useEffect(() => shareMounts(), []);
      return <input className="share-stub" defaultValue={initialTarget} />;
    },
  };
});

const { SessionsOverview } = await import("./SessionsOverview.tsx");
const { SessionModals } = await import("../sessions/SessionModals.tsx");
const { useSessionUI } = await import("../sessions/ui.ts");
const { useSessionsStore } = await import("../sessions/store.ts");
const { useReposStore } = await import("../repos/store.ts");
const { useWorkItemStore } = await import("../workitems/store.ts");
const { useWorkItemModal } = await import("../workitems/modal.ts");
const { useLayoutStore } = await import("../../layout/store.ts");
const { useTenantStore } = await import("../../core/store/tenant.ts");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
const { ConfirmProvider } = await import("../../ui/ConfirmProvider.tsx");
const { PaneHoverProvider } = await import("../../lib/panehover.tsx");
const { t } = await import("../../lib/i18n/index.ts");
const { asOfText } = await import("./laneView.ts");

const AT = "2026-12-01T10:00:00Z";

const sess = (name: string, links: SessionWorkLink[] = [], over: Partial<Session> = {}): Session => ({
  name,
  kind: "claude",
  alive: true,
  state: "idle",
  title: `session ${name}`,
  links,
  ...over,
});
const link = (key: string, over: Partial<SessionWorkLink> = {}): SessionWorkLink => ({
  provider: "github",
  key,
  role: "working",
  ...over,
});
const readyPR = (key: string): SessionWorkLink =>
  link(key, {
    role: "created",
    state: "open",
    url: `https://github.com/o/r/pull/${key.split("#")[1]}`,
    facts: { observedAt: AT, checks: "success", ready: true },
  });
const row = (key: string, over: Partial<WorkItem> = {}): WorkItem => ({
  id: key,
  queryId: "q1",
  provider: "github",
  kind: "issue",
  key,
  title: `title of ${key}`,
  state: "open",
  url: `https://github.com/o/r/issues/${key.split("#")[1]}`,
  assignee: "",
  labels: [],
  labelColors: {},
  repo: "o/r",
  updatedAt: AT,
  checks: { state: "", total: 0, failed: 0, pending: 0 },
  mergeable: "",
  fetchedAt: AT,
  observedAt: AT,
  ...over,
});

let root: Root | null = null;
let host: HTMLDivElement;

const payload = (items: WorkItem[]) => ({ items, queries: [], sessions: [], fetchedAt: AT, running: true });

const render = async (sessions: Session[], items: WorkItem[], byLane = true) => {
  useSessionsStore.setState({ sessions, loaded: true, owner: null });
  useWorkItemStore.setState({ payload: payload(items), loaded: true, loadErr: "" });
  await mount(byLane);
};

const mount = async (byLane = true) => {
  await act(async () => {
    root!.render(
      <ToastProvider>
        <ConfirmProvider>
          <SessionModals />
          <PaneHoverProvider>
            <SessionsOverview paneId="p1" showStopped={false} collapsed={[]} byLane={byLane} />
          </PaneHoverProvider>
        </ConfirmProvider>
      </ToastProvider>,
    );
  });
};

const lanes = () => [...host.querySelectorAll(".ovw-gname")].map((el) => el.textContent);
const cards = () => [...host.querySelectorAll<HTMLElement>(".ovw-wcard")];
const button = (text: string) => [...host.querySelectorAll("button")].find((b) => b.textContent?.trim() === text);
const click = async (el: Element, init: MouseEventInit = {}) => {
  await act(async () => {
    el.dispatchEvent(new MouseEvent("click", { bubbles: true, ...init }));
  });
};

beforeEach(() => {
  localStorage.clear();
  openSessionFromList.mockClear();
  startWorkItemPolling.mockClear();
  useReposStore.setState({ repos: [], refresh: async () => true });
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root?.unmount());
  host.remove();
  root = null;
  useWorkItemModal.getState().close();
  useSessionUI.getState().dismiss("share");
  shareMounts.mockClear();
  useWorkItemStore.getState().reset();
  useSessionsStore.setState({ sessions: [], loaded: false, owner: null });
});

describe("the overview grouped by lane", () => {
  it("leaves the repository grid and the inbox alone until it is chosen", async () => {
    await render([sess("a")], [row("o/r#1")], false);
    expect(cards()).toHaveLength(0);
    expect(startWorkItemPolling).not.toHaveBeenCalled();
  });

  it("puts the choice on the pane's content", async () => {
    const setPaneTarget = vi.fn();
    const real = useLayoutStore.getState().setPaneTarget;
    useLayoutStore.setState({ setPaneTarget });
    try {
      await render([sess("a")], [], false);
      await click(button(t("ovw.by_lane"))!);
      expect(setPaneTarget).toHaveBeenCalledWith("p1", {
        content: { kind: "sessions", showStopped: false, collapsed: [], byLane: true },
      });
      await render([sess("a")], []);
      await click(button(t("ovw.by_lane"))!);
      expect(setPaneTarget).toHaveBeenLastCalledWith("p1", { content: { kind: "sessions", showStopped: false, collapsed: [] } });
    } finally {
      useLayoutStore.setState({ setPaneTarget: real });
    }
  });

  it("loads the inbox itself and draws cards under their lanes", async () => {
    await render([sess("a", [link("o/r#2")], { state: "question" }), sess("free")], [row("o/r#1"), row("o/r#2")]);
    expect(startWorkItemPolling).toHaveBeenCalled();
    expect(lanes()).toEqual([
      t("ovw.board.lane.needs_you"),
      t("ovw.board.lane.in_progress"),
      t("ovw.board.lane.todo"),
    ]);
    expect(host.querySelector(".ovw-count")?.textContent).toBe(t("ovw.board.count", { n: 3 }));
    // A session with no work item is the grid's own session card.
    expect(host.querySelector(".ovw-title")?.textContent).toBe("session free");
  });

  it.each([
    ["the sessions are still to come", { sessions: { loaded: false }, inbox: {} }],
    ["the inbox is still to come", { sessions: {}, inbox: { payload: null, loaded: false } }],
    ["the session list is another tenant's", { sessions: { owner: "someone else" }, inbox: {} }],
  ])("draws no lane while %s", async (_name, late) => {
    useSessionsStore.setState({ sessions: [sess("a")], loaded: true, owner: null, ...late.sessions });
    useWorkItemStore.setState({ payload: payload([row("o/r#1")]), loaded: true, loadErr: "", ...late.inbox });
    await mount();
    expect(lanes()).toEqual([]);
    expect(button(t("ovw.board.start"))).toBeUndefined();
    expect(host.textContent).toContain(t("common.loading"));
  });

  it("draws the sessions and says so when the inbox cannot be read", async () => {
    useSessionsStore.setState({ sessions: [sess("a")], loaded: true, owner: null });
    useWorkItemStore.setState({ payload: null, loaded: false, loadErr: "x" });
    await mount();
    expect(lanes()).toEqual([t("ovw.board.lane.in_progress")]);
    expect(host.querySelector(".ovw-note")?.textContent).toContain(t("wi.load_failed"));
  });

  it("drops the lanes and reads the inbox again on a sign-in as another member", async () => {
    await render([sess("a")], [row("o/r#1")]);
    startWorkItemPolling.mockClear();
    await act(async () => {
      useTenantStore.setState((s) => ({ identityRev: s.identityRev + 1 }));
    });
    expect(lanes()).toEqual([]);
    expect(host.textContent).toContain(t("common.loading"));
    expect(startWorkItemPolling).toHaveBeenCalledTimes(1);
  });

  it.each([
    ["the ⋯ button", `[title="${t("srow.menu")}"]`, (el: Element) => click(el), 2],
    [
      "the Menu key",
      ".ovw-wsess-open",
      (el: Element) =>
        act(async () => {
          el.dispatchEvent(new KeyboardEvent("keydown", { key: "ContextMenu", bubbles: true }));
        }),
      -4,
    ],
  ])("keeps a card mounted, its menu opened by %s following it, when it changes lane", async (_name, from, openMenu, offset) => {
    await render([sess("a", [link("o/r#1")])], [row("o/r#1"), row("o/r#2")]);
    const card = cards()[0];
    const anchor = card.querySelector<HTMLElement>(from)!;
    let bottom = 300;
    anchor.getBoundingClientRect = () => ({ left: 100, right: 120, top: bottom - 20, bottom, width: 20, height: 20 }) as DOMRect;
    await openMenu(anchor);
    const menu = () => document.querySelector<HTMLElement>(".ui-menu")!;
    expect(menu().style.top).toBe(`${300 + offset}px`);
    bottom = 40;
    expect(lanes()).toEqual([t("ovw.board.lane.in_progress"), t("ovw.board.lane.todo")]);
    await act(async () => {
      useSessionsStore.setState({ sessions: [sess("a", [link("o/r#1"), readyPR("o/r#5")])] });
    });
    expect(lanes()).toEqual([t("ovw.board.lane.ready"), t("ovw.board.lane.todo")]);
    expect(cards()[0]).toBe(card);
    expect(menu().style.top).toBe(`${40 + offset}px`);
  });

  it("opens the session menu by right-click and by the Menu key, and leaves the menu's own events alone", async () => {
    await render([sess("a", [link("o/r#1")])], []);
    const line = host.querySelector(".ovw-wsess")!;
    const rightClick = async (el: Element) => {
      const e = new MouseEvent("contextmenu", { bubbles: true, cancelable: true });
      await act(async () => {
        el.dispatchEvent(e);
      });
      return e.defaultPrevented;
    };
    expect(await rightClick(line)).toBe(true);
    const item = document.querySelector(".ui-menu .ui-menu-item")!;
    expect(line.contains(item)).toBe(false);
    expect(await rightClick(item)).toBe(false);
    await act(async () => {
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    });
    await act(async () => {
      line.querySelector(".ovw-wsess-open")!.dispatchEvent(new KeyboardEvent("keydown", { key: "ContextMenu", bubbles: true }));
    });
    expect(document.querySelector(".ui-menu")).not.toBeNull();
  });

  it("starts from a To do card through the work item panel, with its as-of time", async () => {
    await render([], [row("o/r#1")]);
    expect(host.querySelector(".ovw-wasof")?.textContent).toBe(t("ovw.board.as_of", { at: asOfText(Date.parse(AT)) }));
    expect(host.querySelector<HTMLAnchorElement>(".ovw-wext")?.href).toBe("https://github.com/o/r/issues/1");
    await click(button(t("ovw.board.start"))!);
    expect(useWorkItemModal.getState().detail?.item.key).toBe("o/r#1");
    expect(useWorkItemModal.getState().detail?.reference).toBe(false);
  });

  it("shows no time when no fact has one", async () => {
    await render([sess("a", [link("o/r#1")])], []);
    expect(cards()).toHaveLength(1);
    expect(host.querySelector(".ovw-wasof")).toBeNull();
    expect(button(t("ovw.board.start"))).toBeUndefined();
  });

  it("invents no time for a To do card whose row has none", async () => {
    await render([], [row("o/r#1", { fetchedAt: undefined, observedAt: undefined })]);
    expect(button(t("ovw.board.start"))).toBeDefined();
    expect(host.querySelector(".ovw-wasof")).toBeNull();
  });

  it("offers the way to Merge on a Ready to merge card, to the pull request's own panel", async () => {
    await render([sess("a", [link("o/r#1"), readyPR("o/r#5")])], [row("o/r#1")]);
    expect(lanes()).toEqual([t("ovw.board.lane.ready")]);
    await click(button(t("ovw.board.merge"))!);
    const detail = useWorkItemModal.getState().detail!;
    expect(detail.item.key).toBe("o/r#5");
    expect(detail.item.url).toBe("https://github.com/o/r/pull/5");
  });

  it("does not offer Merge outside Ready to merge", async () => {
    const failing = readyPR("o/r#6");
    failing.facts = { observedAt: AT, checks: "failure" };
    await render([sess("a", [link("o/r#1"), readyPR("o/r#5"), failing])], [row("o/r#1")]);
    expect(lanes()).toEqual([t("ovw.board.lane.needs_you")]);
    expect(button(t("ovw.board.merge"))).toBeUndefined();
  });

  it("does not repeat a pull request's title and link on its own card", async () => {
    await render([sess("a", [{ ...readyPR("o/r#5"), title: "Fix it" }])], []);
    expect(cards()[0].querySelectorAll("a")).toHaveLength(1);
    expect(cards()[0].querySelector(".ovw-wpr-title")?.textContent).toBe("");
  });

  it("makes no link of a PR URL that is not that pull request's page", async () => {
    const pr = readyPR("o/r#5");
    pr.url = "https://evil.example/o/r/pull/5";
    await render([sess("a", [pr])], []);
    expect([...host.querySelectorAll("a")].map((a) => a.getAttribute("href"))).toEqual([]);
    await click(host.querySelector(".sess-pr")!);
    expect(useWorkItemModal.getState().detail?.item.url).not.toContain("evil.example");
  });

  it("makes no link of an inbox row whose URL is not its item's page", async () => {
    await render([], [row("o/r#1", { url: "https://evil.example/o/r/issues/1" })]);
    expect(cards()).toHaveLength(1);
    expect(cards()[0].querySelector("a")).toBeNull();
  });

  it("keeps a dialog opened from a session's menu while the session gains and loses a work item", async () => {
    await render([sess("a")], [row("o/r#1")]);
    expect(host.querySelector(".ovw-wcard .ovw-wsess")).toBeNull();
    await click(host.querySelector(".ovw-menu-btn")!);
    const share = [...document.querySelectorAll<HTMLElement>(".ui-menu .ui-menu-item")].find((el) => el.textContent?.trim() === t("srow.share"));
    await click(share!);
    const field = document.querySelector<HTMLInputElement>(".share-stub")!;
    field.value = "typed";
    // The session card becomes the work item's card, then the session card again.
    await act(async () => useSessionsStore.setState({ sessions: [sess("a", [link("o/r#1")])] }));
    expect(host.querySelector(".ovw-wcard .ovw-wsess")).not.toBeNull();
    await act(async () => useSessionsStore.setState({ sessions: [sess("a")] }));
    expect(host.querySelector(".ovw-wcard .ovw-wsess")).toBeNull();
    expect(document.querySelector(".share-stub")).toBe(field);
    expect(field.value).toBe("typed");
    expect(shareMounts).toHaveBeenCalledTimes(1);
  });

  it("opens a driving session and a watching one beside the board", async () => {
    const driver = sess("a", [link("o/r#1")]);
    const watcher = sess("w", [link("o/r#1", { role: "watching" })]);
    await render([driver, watcher], [row("o/r#1")]);
    const card = cards()[0];
    await click(card.querySelector(".ovw-wsess-open")!);
    expect(openSessionFromList).toHaveBeenLastCalledWith(driver, true, expect.any(Boolean));
    const chip = card.querySelector(".ovw-wonlookers button")!;
    expect(chip.getAttribute("aria-label")).toBe(t("ovw.board.onlooker", { session: "session w", role: t("srow.link_role.watching") }));
    await click(chip);
    expect(openSessionFromList).toHaveBeenLastCalledWith(watcher, true, expect.any(Boolean));
  });

  it("opens the session menu from a driving session's line", async () => {
    await render([sess("a", [link("o/r#1")])], []);
    await click(host.querySelector(`.ovw-wsess [title="${t("srow.menu")}"]`)!);
    expect(document.querySelectorAll(".ui-menu .ui-menu-item").length).toBeGreaterThan(0);
  });
});
