// Render test for the overview card (ADR 0078): the two contracts the grid is built on.
//
//   1. Where a card leads: beside the grid on a wide screen, in this pane on a phone
//      (`beside={false}`), and in another pane whenever Ctrl/⌘ or the wheel is used.
//   2. Right-click, ⋯ and the Menu key open the same SessionMenu as the rail row and the tab.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, StrictMode } from "react";
import { createRoot, type Root } from "react-dom/client";

type Session = import("../../types/session.ts").Session;
const openSessionFromList = vi.fn((_s: Session, _split: boolean, _running: boolean) => true);
vi.mock("../sessions/open.ts", () => ({
  openSessionFromList: (s: Session, split: boolean, running: boolean) => openSessionFromList(s, split, running),
  openSessionTerminal: () => {},
  openSessionChat: () => {},
}));

const { SessionCard } = await import("./SessionCard.tsx");
const { SessionModals } = await import("../sessions/SessionModals.tsx");
const { useSessionUI } = await import("../sessions/ui.ts");
const { useReposStore } = await import("../repos/store.ts");
const { useLayoutStore } = await import("../../layout/store.ts");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
const { PaneHoverProvider } = await import("../../lib/panehover.tsx");
const { t } = await import("../../lib/i18n/index.ts");
const { useSharedNow } = await import("../../lib/useNow.ts");
const { kindLabel } = await import("../../lib/sessionkind.ts");
type SessionActions = import("../sessions/useSessionActions.tsx").SessionActions;

let root: Root | null = null;
let host: HTMLDivElement;
const actions = {} as SessionActions;

const render = async (over: Partial<Session>, beside = true, waitingAt = 0, opens: { ordinal: number; id: string }[] = [], rail = false, selected = false): Promise<void> => {
  const s: Session = { name: "s1", kind: "claude", alive: true, state: "working", title: "決済の修正", ...over };
  await act(async () => {
    root!.render(
      <ToastProvider>
        <SessionModals />
        <PaneHoverProvider>
          <SessionCard s={s} opens={opens} rail={rail} selected={selected} beside={beside} running waitingAt={waitingAt} actions={actions} />
        </PaneHoverProvider>
      </ToastProvider>,
    );
  });
};

const card = () => host.querySelector<HTMLElement>(".ovw-card")!;
// The one "open the session" button stretched over the card; the card itself is not interactive.
const openBtn = () => host.querySelector<HTMLElement>(".ovw-open")!;
const menuItems = () => [...document.querySelectorAll<HTMLElement>(".ui-menu .ui-menu-item")].map((el) => el.textContent?.trim());

beforeEach(() => {
  localStorage.clear();
  openSessionFromList.mockClear();
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  useSessionUI.getState().dismiss("memberHandoff");
  act(() => root?.unmount());
  host.remove();
  root = null;
});

describe("SessionCard", () => {
  it("shows the session the way the rail row does: kind colour, name, full state text", async () => {
    await render({});
    expect(host.querySelector(".sess-kic")?.className).toContain("kind-claude");
    expect(host.querySelector(".sess-kic")?.classList.contains("sess-kic--kind")).toBe(true);
    expect(host.querySelector(".ovw-title")?.textContent).toBe("決済の修正");
    // A card has room, so the chip keeps its text even for the calm states.
    expect(host.querySelector(".session-state")?.textContent?.trim()).toBe(t("state.working"));
    expect(host.querySelector(".session-state")?.className).not.toContain("mini");
    // The frame and the chip each carry the run state under their own block's name.
    expect(card().classList.contains("ovw-card--working")).toBe(true);
    expect(host.querySelector(".session-state")?.classList.contains("session-state--working")).toBe(true);
  });

  // #5267: the grid groups a session started through a link under its copy (by working-copy id), so
  // the card names that copy, not "other sessions".
  it("names the copy a link-started session is placed in", async () => {
    useReposStore.setState({ repos: [{ name: "app@wip-x", workingCopyId: "wc_x", worktree: true, parent: "app", branch: "feature/x" }] });
    try {
      await render({ repo: "..", place: { kind: "other" }, workingCopyId: "wc_x" });
      expect(host.querySelector(".ovw-project")?.textContent).toBe("app");
      expect(host.querySelector(".ovw-wt")?.textContent).toContain("wip-x");
      await render({ repo: "..", place: { kind: "other" }, workingCopyId: "wc_unlisted" });
      expect(host.querySelector(".ovw-project")?.textContent).toBe(t("pj.other_sessions"));
    } finally {
      useReposStore.setState({ repos: [] });
    }
  });

  // ADR 0078 decision 13. The kind is the coloured square, not a word repeated down the grid;
  // the model that ANSWERED is what varies and what the meta row now leads with.
  it("names the model that last answered, and does not spell out the kind", async () => {
    await render({ model: "claude-opus-5", context: { read: 1000, create: 10, fresh: 5, model: "claude-fable-5-1" } });
    const meta = host.querySelector(".ovw-meta")!;
    expect(meta.textContent).toContain("claude-fable-5-1");
    // The launch model is NOT what is shown once a turn has answered with another.
    expect(meta.textContent).not.toContain("claude-opus-5");
    expect(meta.textContent).not.toContain(kindLabel("claude"));
    // The kind is still readable — as the square's tooltip, as in the rail.
    expect(host.querySelector(".sess-kic")?.getAttribute("title")).toBe(kindLabel("claude"));
  });

  it("falls back to the launch model until the session has answered once", async () => {
    await render({ model: "claude-opus-5" });
    expect(host.querySelector(".ovw-meta")?.textContent).toContain("claude-opus-5");
  });

  // The gauge is the mirror's own ContextBar (decision 13), so a card and its chat can never
  // disagree about how full a session is.
  it("draws the mirror's context gauge, and the token trend when there is one", async () => {
    await render({
      context: { read: 120000, create: 8000, fresh: 2000, model: "claude-opus-5" },
      tokenSpends: [1200, 800, 4300],
    });
    expect(host.querySelector(".ovw-ctx .mirror-ctxbar")).not.toBeNull();
    // Segments sized against the window, exactly as the chat sizes them.
    expect(host.querySelector<HTMLElement>(".ovw-ctx .cb-read")?.style.width).toBe("12%");
    expect(host.querySelector(".ovw-ctx .cb-label")?.textContent).toContain("13%");
    // The trend: one polyline over the series the Agent sent.
    expect(host.querySelector(".ovw-ctx .cb-trend .spark polyline")).not.toBeNull();
  });

  it("shows no gauge before the first turn, and no trend under two points", async () => {
    await render({});
    expect(host.querySelector(".ovw-ctx")).toBeNull();
    await render({ context: { read: 0, create: 0, fresh: 0, model: "claude-opus-5" } });
    expect(host.querySelector(".ovw-ctx")).toBeNull();
    // A gauge with no trend beside it: the sparkline needs two points to mean anything.
    await render({ context: { read: 1000, create: 0, fresh: 0, model: "claude-opus-5" }, tokenSpends: [1200] });
    expect(host.querySelector(".ovw-ctx .mirror-ctxbar")).not.toBeNull();
    expect(host.querySelector(".ovw-ctx .cb-trend")).toBeNull();
  });

  it("puts the state chip in the head (top-right), not in a row of its own", async () => {
    await render({});
    expect(host.querySelector(".ovw-head .session-state")).not.toBeNull();
    // Nothing else to badge on a plain card, so the badge row is not rendered at all.
    expect(host.querySelector(".ovw-row")).toBeNull();
  });

  it("puts the pane ordinals at the left end of the branch line, with the state icons at its right, and no badge row", async () => {
    const setActive = vi.fn();
    useLayoutStore.setState({ setActive } as never);
    useReposStore.setState({ repos: [{ name: "app@wip-x", worktree: true, parent: "app", branch: "temp/x" }] });
    await render({ repo: "app@wip-x", locked: true }, true, 0, [{ ordinal: 1, id: "p1" }, { ordinal: 2, id: "p2" }], true);
    const where = host.querySelector(".ovw-where")!;
    expect(host.querySelector(".ovw-row")).toBeNull();
    const kids = [...where.children];
    expect(kids[0].classList.contains("sess-ords")).toBe(true);
    expect(kids[0].querySelectorAll(".rail-ord").length).toBe(2);
    expect(kids[1].classList.contains("ovw-where-main")).toBe(true);
    expect(kids[1].querySelector(".ovw-wt")).not.toBeNull();
    expect(kids[kids.length - 1].classList.contains("ovw-icons")).toBe(true);
    expect(where.querySelector(".ovw-icons .sess-lock")).not.toBeNull();
    // Clicking an ordinal focuses that pane and does not open the session.
    const ord = where.querySelectorAll<HTMLElement>(".rail-ord")[1];
    expect(ord.getAttribute("aria-label")).toBe(t("common.focus_pane", { ordinal: 2 }));
    await act(async () => ord.click());
    expect(setActive).toHaveBeenCalledWith("p2");
    expect(openSessionFromList).not.toHaveBeenCalled();
  });

  it("draws the rail's where line for ordinals alone or icons alone, and not at all when it would be empty", async () => {
    await render({}, true, 0, [{ ordinal: 1, id: "p1" }], true);
    expect(host.querySelector(".ovw-where .sess-ords .rail-ord")).not.toBeNull();
    await render({ locked: true }, true, 0, [], true);
    expect(host.querySelector(".ovw-where .ovw-icons .sess-lock")).not.toBeNull();
    await render({}, true, 0, [], true);
    expect(host.querySelector(".ovw-where")).toBeNull();
  });

  it("keeps Enter / Space on an ordinal from reaching the card", async () => {
    await render({}, true, 0, [{ ordinal: 1, id: "p1" }], true);
    const ord = host.querySelector<HTMLElement>(".rail-ord")!;
    for (const key of ["Enter", " "]) {
      await act(async () => {
        ord.dispatchEvent(new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true }));
      });
    }
    expect(openSessionFromList).not.toHaveBeenCalled();
  });

  it("draws the state icons on the where line of a grid card too", async () => {
    await render({ locked: true });
    expect(host.querySelector(".ovw-where .ovw-icons .sess-lock")).not.toBeNull();
    expect(host.querySelector(".ovw-row")).toBeNull();
  });

  it("shows the parent-diff chip right of the branch, with the rail's own wording", async () => {
    useReposStore.setState({
      repos: [{ name: "app@wip-x", worktree: true, parent: "app", branch: "temp/x", integration: { targetBranch: "develop", targetUnique: 2, worktreeUnique: 0, relation: "contained" } }],
    });
    await render({ repo: "app@wip-x" });
    const chip = host.querySelector(".ovw-where .repo-chip.integration");
    expect(chip?.className).toContain("repo-chip--contained");
    expect(chip?.textContent).toBe(t("repo.sync.contained", { n: 2 }));
    expect(chip?.getAttribute("title")).toContain("develop");
  });

  it("shows how long it has been waiting, and says nothing when no ledger saw the change", async () => {
    const since = Date.now() - 12 * 60_000;
    await render({ state: "question" }, true, since);
    expect(host.querySelector(".ovw-waited")?.textContent).toBe(t("ovw.waiting_for", { d: "12m" }));
    expect(host.querySelector(".ovw-waited")?.className).toContain("ovw-waited--on");
    // Answered: the same instant now reads as "working since you replied".
    await render({ state: "working" }, true, since);
    expect(host.querySelector(".ovw-waited")?.textContent).toBe(t("ovw.since_wait", { d: "12m" }));
    await render({ state: "question" }, true, 0);
    expect(host.querySelector(".ovw-waited")).toBeNull();
  });

  // ADR 0078 decision 12. The text arrives folded and capped from the Agent, so the card's
  // job is only to show it under the meta row — and to draw no row at all without one, which
  // is what keeps a card that has said nothing the same height it has always been.
  it("shows the agent's last utterance under the meta row, and nothing when there is none", async () => {
    await render({ lastSay: "転写の末尾から 1 行を作るところまで実装しました" });
    const say = host.querySelector<HTMLElement>(".ovw-say");
    expect(say?.textContent).toBe("転写の末尾から 1 行を作るところまで実装しました");
    // Under the meta row: the rows above must not move when a session speaks.
    const rows = [...card().children].map((el) => el.className);
    expect(rows.indexOf("ovw-say")).toBe(rows.indexOf("ovw-meta") + 1);
    // The full line is readable on hover even once the card ellipsizes it.
    expect(say?.getAttribute("title")).toContain("転写の末尾から 1 行を作るところまで実装しました");
    expect(say?.getAttribute("title")).toContain(t("ovw.last_say_hint"));

    await render({});
    expect(host.querySelector(".ovw-say")).toBeNull();
    await render({ lastSay: "" });
    expect(host.querySelector(".ovw-say")).toBeNull();
  });

  it("shows it on a stopped card too — there the last word is the only clue left", async () => {
    await render({ alive: false, state: "", lastSay: "テストが全部緑になりました" });
    expect(host.querySelector(".ovw-say")?.textContent).toBe("テストが全部緑になりました");
  });

  // #5355: agy and muse have no context reading to name a model, so the Agent relays the model
  // of the newest completed answer on its own, and the card shows it with the answer's age.
  it("names the answering model and the answer's age without a context reading (muse)", async () => {
    const at = new Date(Date.now() - 12 * 60_000).toISOString();
    await render({ kind: "muse", lastAnswerModel: "muse-spark-1.3", lastAnswerAt: at, selectedModel: "muse-spark-1.4", lastSay: "done" });
    const meta = host.querySelector(".ovw-meta")!;
    expect(meta.textContent).toContain("muse-spark-1.3");
    // The model the session is SET to run is only a fallback: a switch after the answer must not
    // relabel it.
    expect(meta.textContent).not.toContain("muse-spark-1.4");
    expect(host.querySelector(".ovw-model-selected")).toBeNull();
    expect(host.querySelector(".ovw-answered")?.textContent).toBe(t("ovw.last_answer", { d: "12m" }));
    expect(host.querySelector(".ovw-ctx")).toBeNull();
  });

  it("labels the selected model as such until an answer records one, and shows no age for no answer", async () => {
    await render({ kind: "muse", selectedModel: "muse-spark-1.4" });
    const chip = host.querySelector(".ovw-model-selected");
    expect(chip?.textContent).toBe(t("ovw.selected_model", { model: "muse-spark-1.4" }));
    expect(chip?.getAttribute("title")).toBe(t("ovw.selected_model_hint", { model: "muse-spark-1.4" }));
    expect(host.querySelector(".ovw-answered")).toBeNull();
    // Nothing known: no empty chip, and no empty meta row artefacts.
    await render({ kind: "agy" });
    expect(host.querySelector(".ovw-model-selected")).toBeNull();
    expect(host.querySelector(".ovw-answered")).toBeNull();
    expect(host.querySelector(".ovw-meta")?.textContent).not.toContain("undefined");
  });

  // Agy relays the same facts as muse: the id its own row recorded, or the model a switch note
  // named, and a time only when the row had one.
  it("names the answering model and age of an agy session, stopped or running, and its selected model before any answer", async () => {
    const at = new Date(Date.now() - 5 * 60_000).toISOString();
    await render({ kind: "agy", alive: false, state: "", lastAnswerModel: "gemini-4-neon-high", lastAnswerAt: at, selectedModel: "gemini-4-hydrogen-high", lastSay: "agy done" });
    expect(host.querySelector(".ovw-meta")?.textContent).toContain("gemini-4-neon-high");
    expect(host.querySelector(".ovw-meta")?.textContent).not.toContain("gemini-4-hydrogen-high");
    expect(host.querySelector(".ovw-answered")?.textContent).toBe(t("ovw.last_answer", { d: "5m" }));
    expect(host.querySelector(".ovw-say")?.textContent).toBe("agy done");
    // An older conversation records no model and no time: only the labelled selected model shows.
    await render({ kind: "agy", selectedModel: "gemini-4-hydrogen-high", lastSay: "legacy answer" });
    expect(host.querySelector(".ovw-model-selected")?.textContent).toBe(t("ovw.selected_model", { model: "gemini-4-hydrogen-high" }));
    expect(host.querySelector(".ovw-answered")).toBeNull();
    expect(host.querySelector(".ovw-say")?.textContent).toBe("legacy answer");
  });

  it("omits an age it cannot trust: unparseable or in the future", async () => {
    await render({ kind: "muse", lastAnswerAt: "yesterday" });
    expect(host.querySelector(".ovw-answered")).toBeNull();
    await render({ kind: "muse", lastAnswerAt: new Date(Date.now() + 3_600_000).toISOString() });
    expect(host.querySelector(".ovw-answered")).toBeNull();
  });

  // The wait for a person is what the card is watched for; on a narrow card the answer's age
  // yields (CSS hides .ovw-answered--yield in the narrow container), and the wait stays.
  it("marks the answer age as yielding when the card also shows a wait", async () => {
    const at = new Date(Date.now() - 5 * 60_000).toISOString();
    await render({ kind: "muse", state: "question", lastAnswerAt: at }, true, Date.now() - 60_000);
    expect(host.querySelector(".ovw-waited")).not.toBeNull();
    expect(host.querySelector(".ovw-answered")?.classList.contains("ovw-answered--yield")).toBe(true);
    await render({ kind: "muse", state: "question", lastAnswerAt: at }, true, 0);
    expect(host.querySelector(".ovw-answered")?.classList.contains("ovw-answered--yield")).toBe(false);
  });

  // The list can stay byte-identical for minutes (an idle session), so nothing re-renders the
  // card: the age has to move on its own while the list is open.
  it("ages the answer's label while the list stays open", async () => {
    vi.useFakeTimers({ toFake: ["Date", "setInterval", "clearInterval"] });
    try {
      const at = new Date(Date.now() - (4 * 60 + 40) * 1000).toISOString();
      await render({ kind: "muse", lastAnswerAt: at });
      expect(host.querySelector(".ovw-answered")?.textContent).toBe(t("ovw.last_answer", { d: "4m" }));
      await act(async () => {
        vi.advanceTimersByTime(30_000);
      });
      expect(host.querySelector(".ovw-answered")?.textContent).toBe(t("ovw.last_answer", { d: "5m" }));
    } finally {
      vi.useRealTimers();
    }
  });

  // The ticker's snapshot is as old as its last tick: an answer that lands in between must not
  // be taken for one from the future.
  it("shows a new answer's age at once, even when the shared ticker last ticked before it", async () => {
    vi.useFakeTimers({ toFake: ["Date", "setInterval", "clearInterval"] });
    try {
      await render({ kind: "muse", lastAnswerAt: new Date(Date.now() - 60_000).toISOString() });
      await act(async () => {
        vi.advanceTimersByTime(20_000); // no tick yet (30 s)
      });
      await render({ kind: "muse", lastAnswerAt: new Date(Date.now() - 2_000).toISOString() });
      expect(host.querySelector(".ovw-answered")?.textContent).toBe(t("ovw.last_answer", { d: "2s" }));
    } finally {
      vi.useRealTimers();
    }
  });

  // One timer serves every card, and it is gone with the last of them.
  it("runs one shared timer however many cards listen, and none once they are gone", async () => {
    vi.useFakeTimers({ toFake: ["Date", "setInterval", "clearInterval"] });
    try {
      const Two = () => {
        useSharedNow();
        useSharedNow();
        return null;
      };
      const base = vi.getTimerCount();
      await act(async () => {
        root!.render(
          <>
            <Two />
            <Two />
          </>,
        );
      });
      expect(vi.getTimerCount()).toBe(base + 1);
      await act(async () => {
        root!.render(<></>);
      });
      expect(vi.getTimerCount()).toBe(base);
    } finally {
      vi.useRealTimers();
    }
  });

  // The production entry wraps the app in StrictMode, which subscribes, unsubscribes and
  // subscribes again: the timer must still be one, and gone with the last listener.
  it("keeps the shared timer single and releasable under StrictMode", async () => {
    vi.useFakeTimers({ toFake: ["Date", "setInterval", "clearInterval"] });
    try {
      const Probe = () => {
        useSharedNow();
        return null;
      };
      const base = vi.getTimerCount();
      await act(async () => {
        root!.render(
          <StrictMode>
            <Probe />
            <Probe />
          </StrictMode>,
        );
      });
      expect(vi.getTimerCount()).toBe(base + 1);
      await act(async () => {
        root!.render(<></>);
      });
      expect(vi.getTimerCount()).toBe(base);
    } finally {
      vi.useRealTimers();
    }
  });

  it("keeps the answer's age on a stopped card, and in the rail form", async () => {
    const at = new Date(Date.now() - 3 * 3_600_000).toISOString();
    await render({ kind: "muse", alive: false, state: "", lastAnswerAt: at, lastAnswerModel: "m1" });
    expect(host.querySelector(".ovw-answered")?.textContent).toBe(t("ovw.last_answer", { d: "3h" }));
    await render({ kind: "muse", lastAnswerAt: at, lastAnswerModel: "m1" }, true, 0, [], true);
    expect(host.querySelector(".ovw-card--rail .ovw-answered")?.textContent).toBe(t("ovw.last_answer", { d: "3h" }));
  });

  it("opens the session beside the grid on click, Enter and middle-click when there is room beside", async () => {
    await render({});
    await act(async () => openBtn().click());
    expect(openSessionFromList).toHaveBeenLastCalledWith(expect.objectContaining({ name: "s1" }), true, true);
    // Enter / Space on a focused button arrive as its click.
    await act(async () => openBtn().click());
    await act(async () => {
      openBtn().dispatchEvent(new MouseEvent("auxclick", { button: 1, bubbles: true }));
    });
    expect(openSessionFromList).toHaveBeenCalledTimes(3);
    expect(openSessionFromList.mock.calls.every((c) => c[1] === true)).toBe(true);
  });

  it("on a phone a plain tap opens in this pane, and the modifier or the wheel still opens another", async () => {
    await render({}, false);
    await act(async () => openBtn().click());
    expect(openSessionFromList).toHaveBeenLastCalledWith(expect.objectContaining({ name: "s1" }), false, true);
    await act(async () => openBtn().click());
    expect(openSessionFromList).toHaveBeenLastCalledWith(expect.objectContaining({ name: "s1" }), false, true);
    await act(async () => {
      openBtn().dispatchEvent(new MouseEvent("click", { ctrlKey: true, bubbles: true }));
    });
    expect(openSessionFromList).toHaveBeenLastCalledWith(expect.objectContaining({ name: "s1" }), true, true);
    await act(async () => {
      openBtn().dispatchEvent(new MouseEvent("click", { metaKey: true, bubbles: true }));
    });
    expect(openSessionFromList).toHaveBeenLastCalledWith(expect.objectContaining({ name: "s1" }), true, true);
    await act(async () => {
      openBtn().dispatchEvent(new MouseEvent("auxclick", { button: 1, bubbles: true }));
    });
    expect(openSessionFromList).toHaveBeenLastCalledWith(expect.objectContaining({ name: "s1" }), true, true);
    expect(openSessionFromList).toHaveBeenCalledTimes(5);
  });

  it("does not try to open a session whose folder is gone and has no transcript", async () => {
    await render({ kind: "shell", alive: false, resumable: false });
    await act(async () => openBtn().click());
    expect(openSessionFromList).not.toHaveBeenCalled();
    expect(openBtn().getAttribute("aria-disabled")).toBe("true");
    expect(card().getAttribute("role")).toBeNull();
  });

  it("right-click opens the shared session menu with the row's items", async () => {
    await render({});
    await act(async () => {
      openBtn().dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 10, clientY: 10 }));
    });
    const items = menuItems();
    expect(items).toContain(t("srow.stop"));
    expect(items).toContain(t("srow.rename"));
    expect(items).toContain(t("srow.copy_id", { name: "s1" }));
    // The menu, not the card, took the right-click: nothing was opened.
    expect(openSessionFromList).not.toHaveBeenCalled();
  });

  it("the ⋯ button opens the same menu without opening the session", async () => {
    await render({});
    await act(async () => host.querySelector<HTMLElement>(".ovw-menu-btn")!.click());
    expect(menuItems()).toContain(t("srow.stop"));
    expect(openSessionFromList).not.toHaveBeenCalled();
  });

  // Reported 2026-09-12: choosing "Stop" put the session in another pane behind the
  // confirmation dialog. The menu is a child of the card, and a React click bubbles through the
  // component tree (a portal does not stop it), so every item also counted as a card click.
  const bare = (over: { running: boolean; readOnly?: boolean }) => (
    <ToastProvider>
      <PaneHoverProvider>
        <SessionCard s={{ name: "s1", kind: "claude", alive: false, title: "決済の修正" }} opens={[]} beside running={over.running} readOnly={over.readOnly} actions={actions} />
      </PaneHoverProvider>
    </ToastProvider>
  );

  it("keeps the menu, Copy ID included, on a stopped card that is not read-only", async () => {
    await act(async () => root!.render(bare({ running: false })));
    await act(async () => host.querySelector<HTMLElement>(".ovw-menu-btn")!.click());
    expect(menuItems()).toContain(t("srow.copy_id", { name: "s1" }));
  });

  it("offers no menu when read-only, and a menu open at that moment does not come back", async () => {
    await act(async () => root!.render(bare({ running: true })));
    await act(async () => host.querySelector<HTMLElement>(".ovw-menu-btn")!.click());
    expect(menuItems().length).toBeGreaterThan(0);
    await act(async () => root!.render(bare({ running: false, readOnly: true })));
    expect(host.querySelector(".ovw-menu-btn")).toBeNull();
    expect(menuItems()).toEqual([]);
    await act(async () => root!.render(bare({ running: true })));
    expect(menuItems()).toEqual([]);
  });

  it("choosing an item from the menu does not also open the session", async () => {
    const halt = vi.fn(async () => {});
    await act(async () => {
      root!.render(
        <ToastProvider>
          <PaneHoverProvider>
            <SessionCard
              s={{ name: "s1", kind: "claude", alive: true, state: "working", title: "決済の修正" }}
              opens={[]}
              beside
              running
              actions={{ ...actions, halt } as SessionActions}
            />
          </PaneHoverProvider>
        </ToastProvider>,
      );
    });
    await act(async () => host.querySelector<HTMLElement>(".ovw-menu-btn")!.click());
    const stop = [...document.querySelectorAll<HTMLElement>(".ui-menu .ui-menu-item")].find((el) => el.textContent?.trim() === t("srow.stop"));
    await act(async () => stop!.click());
    expect(halt).toHaveBeenCalledTimes(1);
    expect(openSessionFromList).not.toHaveBeenCalled();
  });

  // #1449: the menu host stopped every keydown, and a React stopPropagation also stops the
  // native event at the root, so Escape never reached the esc layers on the document.
  it("Escape inside the menu closes it, while Enter and Space there do not open the session", async () => {
    await render({});
    await act(async () => host.querySelector<HTMLElement>(".ovw-menu-btn")!.click());
    const item = document.querySelector<HTMLElement>(".ui-menu .ui-menu-item")!;
    for (const key of ["Enter", " "]) {
      await act(async () => {
        item.dispatchEvent(new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true }));
      });
    }
    expect(openSessionFromList).not.toHaveBeenCalled();
    let escaped = false;
    const onDocumentKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") escaped = true;
    };
    document.addEventListener("keydown", onDocumentKey);
    await act(async () => {
      item.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
    });
    document.removeEventListener("keydown", onDocumentKey);
    expect(escaped).toBe(true);
    expect(menuItems()).toEqual([]);
  });

  // The menu is portal'd but still a React child of the card: its right-clicks bubble to the
  // card's handler, which must leave them to the browser.
  it("a right-click inside the open menu is not taken by the card", async () => {
    await render({});
    await act(async () => host.querySelector<HTMLElement>(".ovw-menu-btn")!.click());
    const item = document.querySelector<HTMLElement>(".ui-menu .ui-menu-item")!;
    const ev = new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 3, clientY: 3 });
    await act(async () => void item.dispatchEvent(ev));
    expect(ev.defaultPrevented).toBe(false);
  });

  it("Escape on the ⋯ button closes the menu it opened", async () => {
    await render({});
    const btn = host.querySelector<HTMLElement>(".ovw-menu-btn")!;
    await act(async () => btn.click());
    expect(menuItems()).toContain(t("srow.stop"));
    await act(async () => {
      btn.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
    });
    expect(menuItems()).toEqual([]);
  });

  it("Escape inside a dialog the menu opened closes the dialog", async () => {
    await render({});
    await act(async () => host.querySelector<HTMLElement>(".ovw-menu-btn")!.click());
    const handoff = [...document.querySelectorAll<HTMLElement>(".ui-menu .ui-menu-item")].find(
      (el) => el.textContent?.trim() === t("srow.handoff_member"),
    );
    expect(handoff).toBeTruthy();
    await act(async () => handoff!.click());
    const field = document.querySelector<HTMLElement>(".ui-modal textarea, .ui-modal input, .ui-modal button")!;
    expect(field).toBeTruthy();
    // A right-click in the dialog bubbles through the React tree to the card: it must stay the
    // browser's (paste menu) and must not open the card's menu.
    const ctx = new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 3, clientY: 3 });
    await act(async () => void field.dispatchEvent(ctx));
    expect(ctx.defaultPrevented).toBe(false);
    expect(menuItems()).toEqual([]);
    await act(async () => {
      field.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
    });
    expect(document.querySelector(".ui-modal")).toBeNull();
    expect(openSessionFromList).not.toHaveBeenCalled();
  });

  it("the Menu key on a focused card opens it too", async () => {
    await render({});
    await act(async () => {
      openBtn().dispatchEvent(new KeyboardEvent("keydown", { key: "F10", shiftKey: true, bubbles: true }));
    });
    expect(menuItems()).toContain(t("srow.stop"));
  });

  // The card is not a button, so a card that cannot be opened has exactly one disabled control.
  // aria-disabled on an ancestor button would be reported for the fold and the menu as well.
  it("keeps the fold and the menu working, and not announced as disabled, on a card that cannot be opened", async () => {
    const onFold = vi.fn();
    const s: Session = { name: "s1", kind: "shell", alive: false, resumable: false, state: "", title: "x" };
    await act(async () => {
      root!.render(
        <ToastProvider>
          <PaneHoverProvider>
            <SessionCard s={s} opens={[{ ordinal: 1, id: "p1" }]} rail beside running waitingAt={0} actions={actions} fold={{ hasChildren: true, hidden: 2 }} onFold={onFold} />
          </PaneHoverProvider>
        </ToastProvider>,
      );
    });
    expect(openBtn().getAttribute("aria-disabled")).toBe("true");
    expect(card().querySelector("[role=button], [aria-disabled]:not(.ovw-open)")).toBeNull();
    // No ancestor of any other button is disabled or a button itself.
    const others = [...card().querySelectorAll<HTMLElement>("button:not(.ovw-open)")];
    expect(others.length).toBeGreaterThanOrEqual(3);
    for (const b of others) expect(b.closest("[aria-disabled], [role=button], button:not(:scope)")).toBeNull();
    await act(async () => host.querySelector<HTMLElement>(".ovw-fold")!.click());
    expect(onFold).toHaveBeenCalledTimes(1);
    await act(async () => host.querySelector<HTMLElement>(".ovw-menu-btn")!.click());
    expect(menuItems()).toContain(t("srow.copy_id", { name: "s1" }));
    expect(openSessionFromList).not.toHaveBeenCalled();
  });

  // Content sits above the open button (so it keeps its tooltips); a click on it, on the card's
  // border or between the controls still opens the session, and another control never does.
  it("opens from a click on the card's content, but not from the controls inside it", async () => {
    await render({ lastSay: "長い最終発言" }, true, 0, [{ ordinal: 2, id: "p2" }], true);
    const say = host.querySelector<HTMLElement>(".ovw-say")!;
    expect(say.getAttribute("title")).toContain(t("ovw.last_say_hint"));
    await act(async () => say.click());
    expect(openSessionFromList).toHaveBeenCalledTimes(1);
    await act(async () => card().click());
    expect(openSessionFromList).toHaveBeenCalledTimes(2);
    await act(async () => say.dispatchEvent(new MouseEvent("auxclick", { button: 1, bubbles: true })));
    expect(openSessionFromList).toHaveBeenCalledTimes(3);
    await act(async () => host.querySelector<HTMLElement>(".ovw-menu-btn")!.click());
    await act(async () => host.querySelector<HTMLElement>(".rail-ord")!.click());
    expect(openSessionFromList).toHaveBeenCalledTimes(3);
  });

  it("right-click anywhere on the card opens the menu, also over the pane numbers", async () => {
    await render({}, true, 0, [{ ordinal: 2, id: "p2" }], true);
    await act(async () => {
      host.querySelector<HTMLElement>(".rail-ord")!.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 5, clientY: 5 }));
    });
    expect(menuItems()).toContain(t("srow.stop"));
  });

  it("the open button is the focusable control and carries the current-session mark", async () => {
    await render({});
    expect(openBtn().tagName).toBe("BUTTON");
    expect(openBtn().tabIndex).toBe(0);
    expect(card().getAttribute("tabindex")).toBeNull();
    expect(openBtn().getAttribute("aria-current")).toBeNull();
    await render({}, true, 0, [], true, true);
    expect(openBtn().getAttribute("aria-current")).toBe("true");
    expect(card().getAttribute("aria-current")).toBeNull();
  });

  it("a click on the name focuses the open button (so the Menu key works) and the name keeps the full tooltip", async () => {
    await render({});
    const title = host.querySelector<HTMLElement>(".ovw-title")!;
    await act(async () => title.click());
    expect(document.activeElement).toBe(openBtn());
    expect(card().getAttribute("title")).toBe(openBtn().getAttribute("title"));
  });
});

// The Agent says which level a session of a project has: the card does not work it out from the
// lineage, which a fork and a moved copy carry too, and the repository session may not be listed.
describe("a project's levels on the card", () => {
  const level = () => host.querySelector(".ovw-level")?.textContent;

  it("labels a repository session and a worker, the latter without its parent in the list", async () => {
    await render({ projectId: "prj_1", repositorySession: true });
    expect(level()).toBe(t("pjx.level_repository"));
    await render({ projectId: "prj_1", originSession: "gone", origin: "session", workerOf: "App" });
    expect(level()).toBe(t("pjx.level_worker", { name: "App" }));
  });

  it("labels no fork and no moved copy", async () => {
    await render({ projectId: "prj_1", originSession: "repo", origin: "handoff" });
    expect(level()).toBeUndefined();
  });
});
