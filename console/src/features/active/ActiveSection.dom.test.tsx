// The Active view (ADR 0145): which sessions it lists, under which heading, and what a folded
// parent says.
import { afterEach, beforeEach, describe, expect, it, onTestFinished, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import type { Session } from "../../types/session.ts";

const LIST = { root: "/home/dev/spaces", spaces: [{ folder: "q3-abcdef", name: "Q3 report", dir: "/home/dev/spaces/q3-abcdef" }] };
const api = vi.fn(async (url: string): Promise<unknown> => (url.startsWith("api/spaces") ? LIST : {}));

vi.mock("../../core/api/client.ts", () => ({
  apiJSON: async () => ({}),
  api: (url: string) => api(url),
  raw: async () => ({ ok: true, status: 200 }),
  sessionDelete: async () => ({ ok: true, status: 200 }),
  errText: () => "",
  sessionSetLock: async () => ({ ok: true }),
  sessionKeepAwake: async () => ({ ok: true }),
  sessionStopAfterTurn: async () => ({ ok: true }),
  isTransientErr: (d: { error?: { status?: number } }) => (d?.error?.status ?? 0) >= 500,
  getTenant: () => "",
  getUser: () => "",
}));

// The kinds the ▼ menu offers and the quick launch are the Repositories rows' own (useRepoRail /
// useQuickLaunch, tested with them); here only what the heading does with them.
const { rail, quickLaunch } = vi.hoisted(() => ({
  rail: { launchKinds: ["claude", "codex"] as string[], access: { kinds: null, refresh: async () => {} } },
  quickLaunch: vi.fn(async (..._args: unknown[]): Promise<void | "dialog"> => undefined),
}));
vi.mock("../repos/useRepoRail.ts", () => ({ useRepoRailContext: () => rail }));
vi.mock("../repos/useQuickLaunch.ts", () => ({ useQuickLaunch: () => quickLaunch }));

const { ActiveSection } = await import("./ActiveSection.tsx");
const { ACTIVE_EXPANDED_KEY, ACTIVE_EXPANDED_MAX, ACTIVE_GROUPS_FOLDED_KEY, ACTIVE_GROUPS_OPENED_KEY } = await import("./store.ts");
const { foldScopeKey, readFoldValue, setFoldScope, writeFoldValue } = await import("../../lib/foldStore.ts");
const { useLayoutStore } = await import("../../layout/store.ts");
const { waitingSessions, sessionBadges } = await import("../../app/activity/badges.ts");
const { queueScope, useQueueSettingsCache } = await import("../memo/queueSettingsCache.ts");
const { readMemoQueues } = await import("../memo/queues.ts");
const { useSchedulesStore } = await import("../schedules/store.ts");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
const { ConfirmProvider } = await import("../../ui/ConfirmProvider.tsx");
const { ViewShownContext } = await import("../../lib/viewShown.ts");
const { useSessionsStore } = await import("../sessions/store.ts");
const { useWorkspaceStore } = await import("../../core/store/workspace.ts");
const { useLaunchSeed, useLaunchTarget, useReposStore } = await import("../repos/store.ts");
const { spacesOwner, useSpacesStore } = await import("../spaces/store.ts");
const { useFilesStore } = await import("../files/store.ts");
const { setSettings } = await import("../../lib/settings.ts");
const { useProjectsStore } = await import("../projects/store.ts");

let root: Root | null = null;
let host: HTMLDivElement;

const flush = () =>
  act(async () => {
    await new Promise((r) => setTimeout(r, 5));
  });

// `owner` defaults to the scope now, as a list that has just been fetched for it. `shown` is what
// the rail tells a view it keeps mounted behind another one.
async function render(sessions: Session[], owner: string | null = foldScopeKey(), shown = true): Promise<void> {
  useSessionsStore.setState({ sessions, owner });
  await act(async () => {
    root!.render(
      <ViewShownContext.Provider value={shown}>
        <ToastProvider>
          <ConfirmProvider>
            <ActiveSection />
          </ConfirmProvider>
        </ToastProvider>
      </ViewShownContext.Provider>,
    );
  });
  await flush();
}

const sess = (name: string, extra: Partial<Session> = {}): Session => ({ name, kind: "claude", alive: true, state: "idle", createdAt: "2026-11-01T00:00:00Z", ...extra });
const heads = () => [...host.querySelectorAll(".act-gtitle .ovw-gname")].map((e) => e.textContent);
const cards = () => [...host.querySelectorAll<HTMLElement>(".ovw-open")].map((e) => (e.getAttribute("title") || "").split("ID: ")[1]);

beforeEach(() => {
  localStorage.clear();
  useQueueSettingsCache.getState().reset();
  api.mockClear();
  setSettings({ workingSets: [], workingSetActive: "" });
  // The default state is unsettled ("…"): each test says what it needs.
  useWorkspaceStore.setState({ state: "running" });
  useProjectsStore.setState({ owner: null, projects: null, error: "" });
  // The names are the Sessions view's to ask for; this view only reads what is there.
  useSpacesStore.setState({ spaces: LIST.spaces, owner: spacesOwner(), failures: 0, failOwner: "" });
  setFoldScope({ user: "u", tenant: "t1" });
  useReposStore.setState({ repos: [{ name: "app", remote: "github.com", remotePath: "acme/app" }], loaded: true });
  useLaunchTarget.getState().clear();
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root?.unmount());
  root = null;
  host.remove();
});

describe("ActiveSection", () => {
  it("lists what is running under its repository, its space, or Other, and nothing that merely stopped", async () => {
    await render([
      sess("a", { repo: "app" }),
      sess("old", { repo: "app", alive: false }),
      sess("sp", { space: "q3-abcdef" }),
      sess("home"),
      sess("sh", { kind: "shell" }),
    ]);
    expect(heads()).toEqual(["app", "Q3 report", "Other sessions"]);
    expect(cards()).toEqual(["a", "sp", "home"]);
    // The heading names the project, so the card does not repeat it.
    expect(host.querySelector(".ovw-project")).toBeNull();
  });

  // #5355: a family of mixed kinds in the rail's own card. Each kind shows only what its
  // session has: a muse and an agy child carry their answer's model, age and line; an
  // actionable wait keeps its own chip (the age yields to it on a narrow card); a session with
  // no transcript draws no empty row and no placeholder.
  it("shows each kind's model, answer age and last answer, and nothing for a session with no transcript", async () => {
    const ago = (m: number) => new Date(Date.now() - m * 60_000).toISOString();
    // The parent is opened so its children are listed (they fold by default).
    writeFoldValue(ACTIVE_EXPANDED_KEY, JSON.stringify(["p"]));
    await render([
      sess("p", { repo: "app", kind: "claude", context: { read: 1000, create: 0, fresh: 0, model: "claude-opus-5" }, lastSay: "claude says" }),
      sess("cx", { repo: "app", kind: "codex", originSession: "p", context: { read: 500, create: 0, fresh: 0, model: "gpt-6.1-sol" }, lastSay: "codex says" }),
      sess("ag", { repo: "app", kind: "agy", originSession: "p", lastAnswerModel: "gemini-4-neon-high", lastAnswerAt: ago(7), lastSay: "agy says" }),
      sess("mu", { repo: "app", kind: "muse", originSession: "p", state: "question", lastAnswerModel: "muse-spark-1.3", lastAnswerAt: ago(2), lastSay: "muse says", selectedModel: "muse-spark-1.4" }),
      sess("bare", { repo: "app", kind: "agy", originSession: "p" }),
    ]);
    const cardOf = (name: string) => host.querySelector<HTMLElement>(`.ovw-open[title$="ID: ${name}"]`)!.closest<HTMLElement>(".ovw-card")!;
    expect(cardOf("p").querySelector(".ovw-meta")?.textContent).toContain("claude-opus-5");
    expect(cardOf("cx").querySelector(".ovw-meta")?.textContent).toContain("gpt-6.1-sol");
    expect(cardOf("cx").querySelector(".ovw-answered")).toBeNull();

    const ag = cardOf("ag");
    expect(ag.querySelector(".ovw-meta")?.textContent).toContain("gemini-4-neon-high");
    expect(ag.querySelector(".ovw-answered")?.textContent).toBe("last answer 7m ago");
    expect(ag.querySelector(".ovw-say")?.textContent).toBe("agy says");

    const mu = cardOf("mu");
    expect(mu.querySelector(".ovw-meta")?.textContent).toContain("muse-spark-1.3");
    expect(mu.querySelector(".ovw-meta")?.textContent).not.toContain("muse-spark-1.4");
    expect(mu.querySelector(".ovw-answered")?.textContent).toBe("last answer 2m ago");
    expect(mu.querySelector(".ovw-say")?.textContent).toBe("muse says");

    const bare = cardOf("bare");
    expect(bare.querySelector(".ovw-say")).toBeNull();
    expect(bare.querySelector(".ovw-answered")).toBeNull();
    expect(bare.querySelector(".ovw-model-selected")).toBeNull();
    expect(bare.querySelector(".ovw-ctx")).toBeNull();
  });

  it("lists a session that stopped within a day and counts the older ones in a line at the group's foot", async () => {
    const ago = (h: number) => new Date(Date.now() - h * 3600 * 1000).toISOString();
    await render([
      sess("a", { repo: "app" }),
      sess("recent", { repo: "app", alive: false, stoppedAt: ago(2) }),
      sess("old", { repo: "app", alive: false, stoppedAt: ago(30) }),
      sess("older", { repo: "app", alive: false }),
    ]);
    expect(cards()).toEqual(["a", "recent"]);
    expect(host.querySelector(".act-older")?.textContent).toBe("2 more stopped sessions not shown (older than 24 hours, or no stop time)");
  });

  it("moves the window with the clock when the list itself does not change", async () => {
    vi.useFakeTimers({ toFake: ["Date", "setInterval", "clearInterval"] });
    try {
      vi.setSystemTime(new Date("2026-11-26T12:00:00Z"));
      const list = [
        sess("a", { repo: "app" }),
        sess("fading", { repo: "app", alive: false, stoppedAt: "2026-11-25T12:10:00Z" }),
      ];
      await render(list);
      expect(cards()).toEqual(["a", "fading"]);
      expect(host.querySelector(".act-older")).toBeNull();
      // Twenty minutes later the very same list has left the window.
      await act(async () => {
        vi.setSystemTime(new Date("2026-11-26T12:20:00Z"));
        vi.advanceTimersByTime(60_000);
      });
      expect(cards()).toEqual(["a"]);
      expect(host.querySelector(".act-older")?.textContent).toContain("1 more stopped session");
    } finally {
      vi.useRealTimers();
    }
  });

  it("offers no menu on a card while the workspace is stopped, and offers it when it runs", async () => {
    const list = [sess("a", { repo: "app" }), sess("recent", { repo: "app", alive: false, stoppedAt: new Date().toISOString() })];
    useWorkspaceStore.setState({ state: "stopped" });
    await render(list);
    expect(host.querySelector(".ovw-menu-btn")).toBeNull();
    const card = host.querySelector<HTMLElement>(".ovw-open")!;
    const ev = new MouseEvent("contextmenu", { bubbles: true, cancelable: true });
    card.dispatchEvent(ev);
    expect(ev.defaultPrevented).toBe(false);
    useWorkspaceStore.setState({ state: "running" });
    await flush();
    expect(host.querySelector(".ovw-menu-btn")).not.toBeNull();
  });

  it("says the workspace is stopped, ahead of any working-set wording, when nothing recent is left", async () => {
    useWorkspaceStore.setState({ state: "stopped" });
    setSettings({ workingSets: [{ id: "w1", name: "Mine", repos: [], convs: [], sessions: [], schedules: [] }], workingSetActive: "w1" });
    await render([sess("old", { repo: "app", alive: false })]);
    expect(host.querySelector(".section-empty")?.textContent).toContain("The workspace is stopped");
  });

  it("groups a project's sessions with a button that opens its pane, and folds by the project's id", async () => {
    useProjectsStore.setState({
      owner: foldScopeKey(),
      projects: [{ id: "prj_1", name: "Shop", instructions: "", repos: [], revision: 1, createdAt: "", updatedAt: "", pause: { at: "2026-12-01T00:00:00Z", lifted: "", stopping: false, stopped: [] } }],
    });
    await render([
      sess("lead", { projectId: "prj_1", coordinator: true, alive: false }),
      sess("worker", { repo: "app", projectId: "prj_1" }),
      sess("plain", { repo: "app" }),
    ]);
    expect(heads()).toEqual(["Shop", "app"]);
    expect(cards()).toEqual(["lead", "worker", "plain"]);
    const group = host.querySelector<HTMLElement>('[data-active-group="p:prj_1"]')!;
    expect(group.querySelector(".act-gfold")!.getAttribute("aria-label")).toContain("Paused");
    // A worker's card names its repository, which the project heading does not.
    expect([...group.querySelectorAll(".ovw-project")].map((e) => e.textContent)).toEqual(["app"]);
    await act(async () => group.querySelector<HTMLButtonElement>('button[aria-label="Open Shop\'s pane"]')!.click());
    const views = useLayoutStore.getState().layout.cols.flatMap((c) => c.cells.flatMap((x) => x.views.map((v) => v.content)));
    expect(views).toContainEqual({ kind: "project", projectId: "prj_1" });

    await act(async () => group.querySelector<HTMLButtonElement>(".act-gfold")!.click());
    expect(cards()).toEqual(["plain"]);
    expect(JSON.parse(readFoldValue(ACTIVE_GROUPS_FOLDED_KEY) || "[]")).toEqual(["p:prj_1"]);
  });

  it("opens the project's pane from the coordinator's card and marks the card while it is active", async () => {
    useProjectsStore.setState({ owner: foldScopeKey(), projects: [{ id: "prj_1", name: "Shop", instructions: "", repos: [], revision: 1, createdAt: "", updatedAt: "" }] });
    const rows = [sess("lead", { projectId: "prj_1", coordinator: true }), sess("plain", { repo: "app" })];
    await render(rows);
    const card = () => [...host.querySelectorAll<HTMLElement>(".ovw-open")].find((e) => e.getAttribute("title")!.includes("ID: lead"))!;
    // The pane keeps the binding of what it showed before; that card must not stay marked.
    await act(async () => useLayoutStore.getState().openTarget({ content: { kind: "terminal", chat: true }, session: "plain" }));
    await act(async () => card().click());
    const views = useLayoutStore.getState().layout.cols.flatMap((c) => c.cells.flatMap((x) => x.views.map((v) => v.content)));
    expect(views).toContainEqual({ kind: "project", projectId: "prj_1" });
    expect(card().getAttribute("aria-current")).toBe("true");
    expect(host.querySelectorAll(".ovw-open[aria-current]")).toHaveLength(1);
  });

  it("draws a stopped workspace without project groups", async () => {
    useProjectsStore.setState({ owner: foldScopeKey(), projects: [{ id: "prj_1", name: "Shop", instructions: "", repos: [], revision: 1, createdAt: "", updatedAt: "" }] });
    useWorkspaceStore.setState({ state: "stopped" });
    await render([sess("worker", { repo: "app", projectId: "prj_1", alive: false, stoppedAt: new Date().toISOString() })]);
    expect(heads()).toEqual(["app"]);
  });

  it("asks the server for nothing", async () => {
    useSpacesStore.getState().clear();
    await render([sess("sp", { space: "q3-abcdef" })]);
    // The folder stands in until the Sessions view's request is answered.
    expect(heads()).toEqual(["q3-abcdef"]);
    expect(api).not.toHaveBeenCalled();
  });

  it("says so when nothing is running", async () => {
    await render([sess("old", { repo: "app", alive: false })]);
    expect(host.querySelector(".ovw-card")).toBeNull();
    expect(host.querySelector(".section-empty")?.textContent).toContain("Nothing is running");
  });

  it("starts a parent folded, says a hidden child is waiting, and opens on the fold button", async () => {
    await render([
      sess("p", { repo: "app" }),
      sess("c1", { repo: "app", originSession: "p", state: "question" }),
      sess("c2", { repo: "app", originSession: "p", alive: false }),
    ]);
    expect(cards()).toEqual(["p"]);
    expect(host.querySelector(".ovw-hidden")?.textContent).toContain("2");
    expect(host.querySelector(".ovw-hidden--waiting")?.textContent).toBe("1");

    await act(async () => host.querySelector<HTMLButtonElement>(".ovw-fold")!.click());
    expect(cards()).toEqual(["p", "c1", "c2"]);
    expect(host.querySelector(".ovw-hidden--waiting")).toBeNull();
    expect(JSON.parse(readFoldValue(ACTIVE_EXPANDED_KEY) || "[]")).toEqual(["p"]);

    await act(async () => host.querySelector<HTMLButtonElement>(".ovw-fold")!.click());
    expect(cards()).toEqual(["p"]);
  });

  it("keeps the other opened parents when a fold changes, and bounds the list", async () => {
    writeFoldValue(ACTIVE_EXPANDED_KEY, JSON.stringify(["elsewhere"]));
    await render([sess("p", { repo: "app" }), sess("c1", { repo: "app", originSession: "p" })]);
    await act(async () => host.querySelector<HTMLButtonElement>(".ovw-fold")!.click());
    expect(JSON.parse(readFoldValue(ACTIVE_EXPANDED_KEY) || "[]")).toEqual(["elsewhere", "p"]);
    await act(async () => host.querySelector<HTMLButtonElement>(".ovw-fold")!.click());
    writeFoldValue(ACTIVE_EXPANDED_KEY, JSON.stringify(Array.from({ length: ACTIVE_EXPANDED_MAX }, (_, i) => "old" + i)));
    await act(async () => setFoldScope({ tenant: "t9" }));
    await act(async () => setFoldScope({ tenant: "t1" }));
    await act(async () => host.querySelector<HTMLButtonElement>(".ovw-fold")!.click());
    const kept = JSON.parse(readFoldValue(ACTIVE_EXPANDED_KEY) || "[]") as string[];
    expect(kept).toHaveLength(ACTIVE_EXPANDED_MAX);
    expect([kept[0], kept[kept.length - 1]]).toEqual(["old1", "p"]);
  });

  it("keeps the opened parents of each tenant apart, even while the previous tenant's list is still on screen", async () => {
    const family = [sess("p", { repo: "app" }), sess("c1", { repo: "app", originSession: "p" })];
    const stored = () => JSON.parse(readFoldValue(ACTIVE_EXPANDED_KEY) || "[]") as string[];
    await render(family);
    await act(async () => host.querySelector<HTMLButtonElement>(".ovw-fold")!.click());
    expect(cards()).toEqual(["p", "c1"]);
    // The other tenant already has a parent open.
    await act(async () => setFoldScope({ tenant: "t2" }));
    writeFoldValue(ACTIVE_EXPANDED_KEY, JSON.stringify(["q"]));
    await act(async () => setFoldScope({ tenant: "t1" }));
    // The switch: the scope changes at once, the session list a moment later. Until then the
    // previous tenant's rows are on screen, and a fold pressed on one changes nothing stored.
    await act(async () => setFoldScope({ tenant: "t2" }));
    expect(cards()).toEqual(["p"]);
    await act(async () => host.querySelector<HTMLButtonElement>(".ovw-fold")!.click());
    expect(stored()).toEqual(["q"]);
    expect(cards()).toEqual(["p"]);
    await render([sess("q", { repo: "app" }), sess("d1", { repo: "app", originSession: "q" })]);
    expect(cards()).toEqual(["q", "d1"]);
    await act(async () => setFoldScope({ tenant: "t1" }));
    await render(family);
    expect(cards()).toEqual(["p", "c1"]);
  });

  it("a fold pressed on the previous tenant's row leaves a full list of the new tenant alone", async () => {
    const stored = () => JSON.parse(readFoldValue(ACTIVE_EXPANDED_KEY) || "[]") as string[];
    const full = Array.from({ length: ACTIVE_EXPANDED_MAX }, (_, i) => "n" + i);
    await render([sess("p", { repo: "app" }), sess("c1", { repo: "app", originSession: "p" })]);
    await act(async () => setFoldScope({ tenant: "t2" }));
    writeFoldValue(ACTIVE_EXPANDED_KEY, JSON.stringify(full));
    await act(async () => setFoldScope({ tenant: "t1" }));
    await act(async () => setFoldScope({ tenant: "t2" }));
    // Control: before the fix this appended "p" and dropped "n0".
    await act(async () => host.querySelector<HTMLButtonElement>(".ovw-fold")!.click());
    expect(stored()).toEqual(full);
    // The new tenant's list arrives: the same control works again.
    await render([sess("n5", { repo: "app" }), sess("m1", { repo: "app", originSession: "n5" })]);
    await act(async () => host.querySelector<HTMLButtonElement>(".ovw-fold")!.click());
    expect(stored()).toEqual(full.filter((n) => n !== "n5"));
  });

  it("works on first load and after a poll that returns the same list", async () => {
    const stored = () => JSON.parse(readFoldValue(ACTIVE_EXPANDED_KEY) || "[]") as string[];
    const family = [sess("p", { repo: "app" }), sess("c1", { repo: "app", originSession: "p" })];
    // Nothing has arrived yet: no stamp, and nothing is held back.
    await render(family, null);
    await act(async () => host.querySelector<HTMLButtonElement>(".ovw-fold")!.click());
    expect(stored()).toEqual(["p"]);
    await act(async () => host.querySelector<HTMLButtonElement>(".ovw-fold")!.click());
    // The scope moves, then the poll answers with a list that serializes the same: the rows keep
    // their identity (applyList publishes nothing) and the control still has to come back.
    await act(async () => useSessionsStore.getState().applyList(family));
    const rows = useSessionsStore.getState().sessions;
    await act(async () => setFoldScope({ tenant: "t2" }));
    await act(async () => host.querySelector<HTMLButtonElement>(".ovw-fold")!.click());
    expect(stored()).toEqual([]);
    await act(async () => useSessionsStore.getState().applyList(family));
    expect(useSessionsStore.getState().sessions).toBe(rows);
    await act(async () => host.querySelector<HTMLButtonElement>(".ovw-fold")!.click());
    expect(stored()).toEqual(["p"]);
    // A scope set late (whoami): the list stamped under the old user is inert until the next one.
    await act(async () => setFoldScope({ user: "u2" }));
    await act(async () => host.querySelector<HTMLButtonElement>(".ovw-fold")!.click());
    expect(stored()).toEqual([]);
    await act(async () => useSessionsStore.getState().applyList(family));
    await act(async () => host.querySelector<HTMLButtonElement>(".ovw-fold")!.click());
    expect(stored()).toEqual(["p"]);
  });

  it("a middle click or a key on the fold button does not open the session", async () => {
    await render([sess("p", { repo: "app" }), sess("c1", { repo: "app", originSession: "p" })]);
    const before = JSON.stringify(useLayoutStore.getState().layout);
    const fold = host.querySelector<HTMLButtonElement>(".ovw-fold")!;
    await act(async () => void fold.dispatchEvent(new MouseEvent("auxclick", { bubbles: true, cancelable: true, button: 1 })));
    for (const key of ["Enter", " "]) await act(async () => void fold.dispatchEvent(new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true })));
    expect(JSON.stringify(useLayoutStore.getState().layout)).toBe(before);
    // Control: the same middle click on the card itself does open it.
    await act(async () => void host.querySelector(".ovw-open")!.dispatchEvent(new MouseEvent("auxclick", { bubbles: true, cancelable: true, button: 1 })));
    expect(JSON.stringify(useLayoutStore.getState().layout)).not.toBe(before);
  });

  describe("group headings", () => {
    const two = () => [sess("a", { repo: "app" }), sess("w", { repo: "app", state: "question" }), sess("sp", { space: "q3-abcdef" })];
    const headBtn = (key: string) => host.querySelector<HTMLButtonElement>(`[data-active-group="${key}"] .act-gfold`)!;
    const storedFolded = () => JSON.parse(readFoldValue(ACTIVE_GROUPS_FOLDED_KEY) || "[]") as string[];

    it("a heading pressed on the previous tenant's list during a switch changes nothing stored", async () => {
      const opened = () => JSON.parse(readFoldValue(ACTIVE_GROUPS_OPENED_KEY) || "[]") as string[];
      await render([...two(), sess("run", { origin: "queue" })]);
      await act(async () => setFoldScope({ tenant: "t2" }));
      writeFoldValue(ACTIVE_GROUPS_FOLDED_KEY, JSON.stringify(["o:"]));
      await act(async () => setFoldScope({ tenant: "t1" }));
      await act(async () => setFoldScope({ tenant: "t2" }));
      // Both kinds of heading: an ordinary group stores FOLDED keys, an unattended one OPENED keys.
      await act(async () => headBtn("r:github.com/acme/app").click());
      await act(async () => headBtn("u:autorun").click());
      expect(storedFolded()).toEqual(["o:"]);
      expect(opened()).toEqual([]);
      await render([sess("x", { repo: "app" })]);
      await act(async () => headBtn("r:github.com/acme/app").click());
      expect(storedFolded()).toEqual(["o:", "r:github.com/acme/app"]);
    });

    it("starts open, folds on the heading button, and keeps the counts on the folded heading", async () => {
      await render(two());
      const btn = host.querySelector<HTMLButtonElement>(".act-gfold")!;
      expect(btn.getAttribute("aria-expanded")).toBe("true");
      expect(cards()).toEqual(["w", "a", "sp"]);
      const key0 = btn.closest("[data-active-group]")!.getAttribute("data-active-group")!;
      await act(async () => btn.click());
      expect(host.querySelector<HTMLButtonElement>(".act-gfold")!.getAttribute("aria-expanded")).toBe("false");
      // The folded group's cards are out of the way, the other group is untouched.
      const visible = [...host.querySelectorAll<HTMLElement>(".ovw-open")].map((e) => (e.getAttribute("title") || "").split("ID: ")[1]);
      expect(visible).toEqual(["sp"]);
      const head = host.querySelector(`[data-active-group="${key0}"] .act-gtitle`)!;
      expect(head.textContent).toContain("2 running / 2 total");
      expect(head.querySelector(".act-gwait")?.textContent).toBe("1");
      // The button's own name says what the bare number is.
      expect(head.querySelector(".act-gfold")!.getAttribute("aria-label")).toBe("app, 2 running / 2 total, 1 session in this group is waiting for your answer");
      expect(storedFolded()).toEqual([key0]);
      await act(async () => host.querySelector<HTMLButtonElement>(".act-gfold")!.click());
      expect(storedFolded()).toEqual([]);
    });

    it("counts a waiting child on the heading although its family is folded", async () => {
      await render([sess("p", { repo: "app" }), sess("c", { repo: "app", originSession: "p", state: "question" })]);
      // The family starts folded: the waiting child has no card.
      expect(cards()).toEqual(["p"]);
      await act(async () => host.querySelector<HTMLButtonElement>(".act-gfold")!.click());
      const btn = host.querySelector(".act-gfold")!;
      expect(btn.querySelector(".act-gwait")?.textContent).toBe("1");
      expect(btn.getAttribute("aria-label")).toContain("1 session in this group is waiting");
    });

    it("folds the Other group and a space too, and remembers each per tenant", async () => {
      await render([sess("home"), sess("sp", { space: "q3-abcdef" })]);
      await act(async () => headBtn("o:").click());
      await act(async () => headBtn("s:q3-abcdef").click());
      expect(storedFolded().sort()).toEqual(["o:", "s:q3-abcdef"]);
      await act(async () => setFoldScope({ tenant: "t2" }));
      expect(headBtn("o:").getAttribute("aria-expanded")).toBe("true");
      expect(storedFolded()).toEqual([]);
      await act(async () => setFoldScope({ tenant: "t1" }));
      expect(headBtn("o:").getAttribute("aria-expanded")).toBe("false");
      expect(headBtn("s:q3-abcdef").getAttribute("aria-expanded")).toBe("false");
    });

    it("a group that appears later starts open", async () => {
      await render([sess("home")]);
      await act(async () => headBtn("o:").click());
      await render([sess("home"), sess("sp", { space: "q3-abcdef" })]);
      expect(headBtn("o:").getAttribute("aria-expanded")).toBe("false");
      expect(headBtn("s:q3-abcdef").getAttribute("aria-expanded")).toBe("true");
    });
  });

  describe("space heading launch", () => {
    const folder = "q3-abcdef";
    const heading = () => host.querySelector<HTMLElement>(`[data-active-group="s:${folder}"] .act-gtitle`)!;
    const mainButton = () => heading().querySelector<HTMLButtonElement>(".launch-main")!;
    const caretButton = () => heading().querySelector<HTMLButtonElement>(".launch-caret")!;
    const fold = () => heading().querySelector<HTMLButtonElement>(".act-gfold")!;
    const kindItems = () => [...document.querySelectorAll<HTMLButtonElement>('.launch-menu [role="menuitem"]')];
    const inSpace = [sess("sp", { space: folder })];
    let restoreLayout: () => void;

    beforeEach(() => {
      quickLaunch.mockClear();
      quickLaunch.mockResolvedValue(undefined);
      rail.launchKinds = ["claude", "codex"];
      useLaunchSeed.getState().clear();
      const layout = vi.spyOn(HTMLElement.prototype, "offsetParent", "get").mockImplementation(function (this: HTMLElement) {
        return this.parentElement;
      });
      restoreLayout = () => layout.mockRestore();
    });

    afterEach(() => restoreLayout());

    it("opens a clean launch into the space from a folded heading, leaving it folded", async () => {
      useLaunchSeed.getState().set("other prompt", "other title", "other-session");
      const tick = useSessionsStore.getState().startTick;
      await render(inSpace);
      await act(async () => fold().click());
      expect(mainButton().getAttribute("aria-label")).toBe("Launch in Q3 report");
      expect(mainButton().textContent?.trim()).toBe("Launch");
      expect(mainButton().getAttribute("aria-haspopup")).toBe("dialog");
      mainButton().focus();
      await act(async () => mainButton().click());
      expect(useSessionsStore.getState().startTick).toBe(tick + 1);
      expect(useLaunchSeed.getState()).toMatchObject({ space: folder, spaceKind: "", prompt: "", title: "", handoffSession: "" });
      expect(fold().getAttribute("aria-expanded")).toBe("false");
      expect(document.activeElement).toBe(mainButton());
    });

    it("closes the ▼ menu when a scroll moves the heading, and hands focus back to ▼", async () => {
      await render(inSpace);
      await act(async () => caretButton().click());
      expect(kindItems()).not.toHaveLength(0);
      vi.spyOn(heading().querySelector<HTMLElement>(".launch-split")!, "getBoundingClientRect").mockReturnValue({ top: -40, left: 0 } as DOMRect);
      await act(async () => { host.dispatchEvent(new Event("scroll")); });
      expect(kindItems()).toHaveLength(0);
      expect(caretButton().getAttribute("aria-expanded")).toBe("false");
      expect(document.activeElement).toBe(caretButton());
    });

    it("quick-launches a kind into the space, in a split pane on Ctrl-click, leaving the fold alone", async () => {
      rail.launchKinds = ["claude", "shell", "ssm"];
      await render(inSpace);
      await act(async () => fold().click());
      expect(caretButton().getAttribute("aria-label")).toBe("Quick launch in Q3 report");
      await act(async () => caretButton().click());
      expect(caretButton().getAttribute("aria-expanded")).toBe("true");
      // The space row's list: the kinds that run in a directory, and the shell.
      expect(kindItems().map((i) => i.textContent?.trim())).toEqual(["Claude", "Shell"]);
      expect(document.activeElement).toBe(kindItems()[0]);
      await act(async () => kindItems()[0].click());
      expect(quickLaunch).toHaveBeenCalledWith({ space: folder }, "claude", false);
      expect(kindItems()).toHaveLength(0);
      expect(document.activeElement).toBe(caretButton());
      expect(fold().getAttribute("aria-expanded")).toBe("false");
      await act(async () => caretButton().click());
      await act(async () => kindItems()[0].dispatchEvent(new MouseEvent("click", { bubbles: true, ctrlKey: true })));
      expect(quickLaunch).toHaveBeenLastCalledWith({ space: folder }, "claude", true);
    });

    it("opens the pinned form on the kind when the quick launch hands the choice back (a busy space)", async () => {
      quickLaunch.mockResolvedValue("dialog");
      const tick = useSessionsStore.getState().startTick;
      await render(inSpace);
      await act(async () => caretButton().click());
      await act(async () => kindItems()[1].click());
      expect(useSessionsStore.getState().startTick).toBe(tick + 1);
      expect(useLaunchSeed.getState()).toMatchObject({ space: folder, spaceKind: "codex" });
    });

    // The dialog returns focus to whatever holds it when it opens, which must not be a menu item
    // that is about to unmount.
    it("moves focus to ▷ when it is pressed with the quick menu open, closing the menu", async () => {
      await render(inSpace);
      await act(async () => caretButton().click());
      expect(document.activeElement).toBe(kindItems()[0]);
      await act(async () => mainButton().click());
      expect(kindItems()).toHaveLength(0);
      expect(document.activeElement).toBe(mainButton());
      expect(useLaunchSeed.getState()).toMatchObject({ space: folder, spaceKind: "" });
    });

    it.each(["Escape", "Tab"])("closes the quick menu on %s, returning focus to the caret", async (key) => {
      await render(inSpace);
      await act(async () => caretButton().click());
      await act(async () => kindItems()[0].dispatchEvent(new KeyboardEvent("keydown", { key, bubbles: true })));
      expect(kindItems()).toHaveLength(0);
      expect(document.activeElement).toBe(caretButton());
      expect(quickLaunch).not.toHaveBeenCalled();
    });

    it("keeps the caret focused and inert while a quick launch is pending", async () => {
      let answer: (v: "dialog") => void = () => {};
      quickLaunch.mockImplementation(() => new Promise<"dialog">((resolve) => { answer = resolve; }));
      await render(inSpace);
      await act(async () => caretButton().click());
      await act(async () => kindItems()[0].click());
      expect(document.activeElement).toBe(caretButton());
      expect(caretButton().disabled).toBe(false);
      expect(caretButton().getAttribute("aria-disabled")).toBe("true");
      await act(async () => caretButton().click());
      expect(kindItems()).toHaveLength(0);
      expect(quickLaunch).toHaveBeenCalledTimes(1);
      await act(async () => answer("dialog"));
      expect(caretButton().hasAttribute("aria-disabled")).toBe(false);
      expect(useLaunchSeed.getState()).toMatchObject({ space: folder, spaceKind: "claude" });
      // A menu pressed for while it was pending must not open now.
      expect(kindItems()).toHaveLength(0);
    });

    // Right after a tenant or member switch the heading is still the previous scope's, while the
    // spaces list may already be the new one's.
    it("launches nothing until the session list of this scope has arrived", async () => {
      const tick = useSessionsStore.getState().startTick;
      await render(inSpace, "u\0t0");
      expect(mainButton().disabled).toBe(true);
      expect(caretButton().disabled).toBe(true);
      // The folder is in the list: what is missing is the session list, not the space.
      expect(mainButton().title).toBe("Loading…");
      await act(async () => mainButton().click());
      expect(useSessionsStore.getState().startTick).toBe(tick);
      await render(inSpace);
      expect(mainButton().disabled).toBe(false);
      expect(caretButton().disabled).toBe(false);
    });

    it("closes the quick menu on an outside press without folding the heading", async () => {
      await render(inSpace);
      await act(async () => caretButton().click());
      await act(async () => {
        for (const type of ["mousedown", "mouseup", "click"]) {
          fold().dispatchEvent(new MouseEvent(type, { bubbles: true, cancelable: true, detail: 1 }));
        }
      });
      expect(kindItems()).toHaveLength(0);
      expect(fold().getAttribute("aria-expanded")).toBe("true");
      expect(quickLaunch).not.toHaveBeenCalled();
    });

    it("disables both parts while the workspace is stopped, and drops an open menu for good", async () => {
      await render(inSpace);
      await act(async () => caretButton().click());
      await act(async () => useWorkspaceStore.setState({ state: "stopped" }));
      expect(kindItems()).toHaveLength(0);
      expect(mainButton().disabled).toBe(true);
      expect(caretButton().disabled).toBe(true);
      expect(document.activeElement).toBe(fold());
      await act(async () => useWorkspaceStore.setState({ state: "running" }));
      expect(kindItems()).toHaveLength(0);
      expect(mainButton().disabled).toBe(false);
    });

    it("disables both parts, saying why, while the spaces list does not have the folder", async () => {
      useSpacesStore.getState().clear();
      await render(inSpace);
      expect(mainButton().disabled).toBe(true);
      expect(caretButton().disabled).toBe(true);
      expect(mainButton().title).toBe("This space is not available in the workspace's list");
      expect(mainButton().getAttribute("aria-description")).toBe("This space is not available in the workspace's list");
      await act(async () => useSpacesStore.setState({ spaces: LIST.spaces, owner: spacesOwner() }));
      expect(mainButton().disabled).toBe(false);
      expect(caretButton().disabled).toBe(false);
    });
  });

  describe("repository heading launch", () => {
    const remote = { remote: "github.com", remotePath: "acme/app" };
    const base = { ...remote, name: "app-clone", path: "/home/dev/repos/app-clone", branch: "main" };
    const worktree = { ...remote, name: "app@task", path: "/home/dev/repos/app@task", branch: "task", worktree: true, parent: base.name };
    const second = { ...base, name: "second-clone", path: "/home/dev/repos/second-clone", branch: "develop" };
    const mainButton = () => host.querySelector<HTMLButtonElement>(".launch-split .launch-main")!;
    const caretButton = () => host.querySelector<HTMLButtonElement>(".launch-split .launch-caret")!;
    const cloneItems = () => [...document.querySelectorAll<HTMLButtonElement>('.act-launch-menu [role="menuitem"]')];
    const kindItems = () => [...document.querySelectorAll<HTMLButtonElement>('.launch-menu [role="menuitem"]')];
    const anyMenu = () => document.querySelectorAll(".act-launch-menu, .launch-menu").length;
    let restoreLayout: () => void;

    beforeEach(() => {
      quickLaunch.mockClear();
      quickLaunch.mockResolvedValue(undefined);
      rail.launchKinds = ["claude", "codex"];
      const layout = vi.spyOn(HTMLElement.prototype, "offsetParent", "get").mockImplementation(function (this: HTMLElement) {
        return this.parentElement;
      });
      restoreLayout = () => layout.mockRestore();
    });

    afterEach(() => restoreLayout());

    async function openCloneMenu(part: "main" | "caret") {
      useReposStore.setState({ repos: [second, worktree, base] });
      await render([sess("wt", { repo: worktree.name, worktree: true })]);
      const button = part === "main" ? mainButton() : caretButton();
      button.focus();
      await act(async () => button.click());
      expect(button.getAttribute("aria-haspopup")).toBe("menu");
      expect(button.getAttribute("aria-expanded")).toBe("true");
      expect(document.activeElement).toBe(cloneItems()[0]);
      return button;
    }

    it.each(["main", "caret"] as const)("closes the clone menu of %s when a scroll moves the heading", async (part) => {
      const button = await openCloneMenu(part);
      vi.spyOn(host.querySelector<HTMLElement>(".launch-split")!, "getBoundingClientRect").mockReturnValue({ top: -40, left: 0 } as DOMRect);
      await act(async () => { host.dispatchEvent(new Event("scroll")); });
      expect(anyMenu()).toBe(0);
      expect(button.getAttribute("aria-expanded")).toBe("false");
      expect(document.activeElement).toBe(button);
    });

    it("closes the kind menu when a scroll moves the heading, and hands focus back to ▼", async () => {
      useReposStore.setState({ repos: [worktree, base] });
      await render([sess("wt", { repo: worktree.name, worktree: true })]);
      await act(async () => caretButton().click());
      expect(kindItems()).not.toHaveLength(0);
      vi.spyOn(host.querySelector<HTMLElement>(".launch-split")!, "getBoundingClientRect").mockReturnValue({ top: -40, left: 0 } as DOMRect);
      await act(async () => { host.dispatchEvent(new Event("scroll")); });
      expect(anyMenu()).toBe(0);
      expect(document.activeElement).toBe(caretButton());
    });

    it("marks the headings with a launch button, which wrap their counts, and no other", async () => {
      useReposStore.setState({ repos: [worktree, base] });
      await render([sess("wt", { repo: worktree.name, worktree: true }), sess("sp", { space: "q3-abcdef" }), sess("home")]);
      const titles = [...host.querySelectorAll(".act-gtitle")];
      expect(titles).toHaveLength(3);
      for (const title of titles) expect(title.classList.contains("act-gtitle--launch")).toBe(!!title.querySelector(".launch-split"));
    });

    it("is the Repositories row's split button: same classes, play icon, Launch label and a caret", async () => {
      useReposStore.setState({ repos: [worktree, base] });
      await render([sess("wt", { repo: worktree.name, worktree: true })]);
      expect(host.querySelectorAll(".launch-split")).toHaveLength(1);
      expect(mainButton().textContent?.trim()).toBe("Launch");
      expect(mainButton().querySelector(".codicon-play")).not.toBeNull();
      expect(caretButton().querySelector(".codicon-chevron-down")).not.toBeNull();
      // The generic Button (which grows to 44px on touch and sticks out of the heading) is not used.
      expect(host.querySelector(".act-gtitle .ui-btn")).toBeNull();
    });

    it("opens the actual base checkout from a folded group with only a worktree session", async () => {
      const unrelated = { remote: "github.com", remotePath: "other/app", name: "app", path: "/home/dev/repos/app" };
      useReposStore.setState({ repos: [worktree, unrelated, base] });
      await render([sess("wt", { repo: worktree.name, worktree: true }), sess("sp", { space: "q3-abcdef" }), sess("home")]);
      // The repository and the space heading each have one; "Other sessions" has none.
      expect(host.querySelectorAll(".launch-split")).toHaveLength(2);
      const fold = host.querySelector<HTMLButtonElement>(".act-gfold")!;
      await act(async () => fold.click());
      const button = mainButton();
      expect(button.getAttribute("aria-label")).toBe("Launch in github.com/acme/app");
      expect(button.disabled).toBe(false);
      expect(button.getAttribute("aria-haspopup")).toBe("dialog");
      expect(button.hasAttribute("aria-expanded")).toBe(false);
      await act(async () => button.click());
      expect(useLaunchTarget.getState().target).toEqual(base);
      expect(useLaunchTarget.getState().initialKind).toBe("");
      expect(fold.getAttribute("aria-expanded")).toBe("false");
      expect(cards()).toEqual(["sp", "home"]);
    });

    it("quick-launches a kind from the caret in the base checkout, in a split pane on Ctrl-click, leaving the fold alone", async () => {
      useReposStore.setState({ repos: [worktree, base] });
      await render([sess("wt", { repo: worktree.name, worktree: true })]);
      const fold = host.querySelector<HTMLButtonElement>(".act-gfold")!;
      await act(async () => fold.click());
      expect(caretButton().getAttribute("aria-label")).toBe("Quick launch in github.com/acme/app");
      await act(async () => caretButton().click());
      expect(kindItems().map((item) => item.textContent?.trim())).toEqual(["Claude", "Codex"]);
      expect(document.activeElement).toBe(kindItems()[0]);
      await act(async () => kindItems()[1].click());
      expect(quickLaunch).toHaveBeenCalledWith(base, "codex", false);
      expect(anyMenu()).toBe(0);
      expect(document.activeElement).toBe(caretButton());
      expect(useLaunchTarget.getState().target).toBeNull();
      expect(fold.getAttribute("aria-expanded")).toBe("false");
      await act(async () => caretButton().click());
      await act(async () => kindItems()[0].dispatchEvent(new MouseEvent("click", { bubbles: true, ctrlKey: true })));
      expect(quickLaunch).toHaveBeenLastCalledWith(base, "claude", true);
    });

    it("opens the dialog on the kind when the quick launch hands the choice back", async () => {
      quickLaunch.mockResolvedValue("dialog");
      useReposStore.setState({ repos: [worktree, base] });
      await render([sess("wt", { repo: worktree.name, worktree: true })]);
      await act(async () => caretButton().click());
      await act(async () => kindItems()[1].click());
      expect(useLaunchTarget.getState().target).toEqual(base);
      expect(useLaunchTarget.getState().initialKind).toBe("codex");
    });

    it("asks which clone first for the main button, then opens the selected one in the dialog", async () => {
      const button = await openCloneMenu("main");
      expect(cloneItems().map((item) => item.textContent)).toEqual(["app-clone", "second-clone"]);
      expect(useLaunchTarget.getState().target).toBeNull();
      await act(async () => cloneItems()[1].click());
      expect(useLaunchTarget.getState().target).toEqual(second);
      expect(button.getAttribute("aria-expanded")).toBe("false");
      expect(document.activeElement).toBe(button);
    });

    it("asks which clone first for the caret too, then lists the kinds for that clone", async () => {
      const caret = await openCloneMenu("caret");
      expect(mainButton().getAttribute("aria-expanded")).toBe("false");
      await act(async () => cloneItems()[1].click());
      expect(cloneItems()).toHaveLength(0);
      expect(kindItems()).toHaveLength(2);
      expect(document.activeElement).toBe(kindItems()[0]);
      expect(caret.getAttribute("aria-expanded")).toBe("true");
      expect(quickLaunch).not.toHaveBeenCalled();
      await act(async () => kindItems()[0].click());
      expect(quickLaunch).toHaveBeenCalledWith(second, "claude", false);
      expect(useLaunchTarget.getState().target).toBeNull();
      expect(document.activeElement).toBe(caret);
    });

    it.each(["main", "caret"] as const)("pressing the other part while the %s's clone menu is open switches menus", async (part) => {
      await openCloneMenu(part);
      const other = part === "main" ? caretButton() : mainButton();
      await act(async () => other.click());
      expect(other.getAttribute("aria-expanded")).toBe("true");
      expect(cloneItems()).toHaveLength(2);
    });

    it.each([
      ["main", "Escape"], ["main", "Tab"], ["main", "outside press"],
      ["caret", "Escape"], ["caret", "Tab"], ["caret", "outside press"],
    ] as const)("closes the %s's clone menu on %s without launching", async (part, action) => {
      const button = await openCloneMenu(part);
      await act(async () => {
        if (action === "outside press") {
          for (const type of ["mousedown", "mouseup", "click"]) {
            host.dispatchEvent(new MouseEvent(type, { bubbles: true, cancelable: true, detail: 1 }));
          }
        } else {
          cloneItems()[0].dispatchEvent(new KeyboardEvent("keydown", { key: action, bubbles: true }));
        }
      });
      expect(anyMenu()).toBe(0);
      expect(button.getAttribute("aria-expanded")).toBe("false");
      expect(document.activeElement).toBe(button);
      expect(useLaunchTarget.getState().target).toBeNull();
      expect(quickLaunch).not.toHaveBeenCalled();
    });

    // ▷ needs an agent that runs in a directory (a shell does not count); ▼ lists whatever kinds are left.
    it.each([["main", ["shell"]], ["caret", []]] as const)("closes the %s's clone menu when its own condition is lost (kinds %j), and does not bring it back", async (part, left) => {
      const button = await openCloneMenu(part);
      rail.launchKinds = [...left];
      await render([sess("wt", { repo: worktree.name, worktree: true })]);
      expect(anyMenu()).toBe(0);
      expect(button.disabled).toBe(true);
      expect(document.activeElement).toBe(host.querySelector(".act-gfold"));
      rail.launchKinds = ["claude", "codex"];
      await render([sess("wt", { repo: worktree.name, worktree: true })]);
      expect(anyMenu()).toBe(0);
      expect(button.getAttribute("aria-expanded")).toBe("false");
    });

    it("keeps the caret's clone menu while only a shell is left, because ▼ still lists it", async () => {
      await openCloneMenu("caret");
      rail.launchKinds = ["shell"];
      await render([sess("wt", { repo: worktree.name, worktree: true })]);
      expect(cloneItems()).toHaveLength(2);
      await act(async () => cloneItems()[0].click());
      expect(kindItems().map((i) => i.textContent?.trim())).toEqual(["Shell"]);
    });

    it("returns focus to ▷ when the dialog is opened from it after a ▼ menu was opened and closed", async () => {
      useReposStore.setState({ repos: [worktree, base] });
      await render([sess("wt", { repo: worktree.name, worktree: true })]);
      await act(async () => caretButton().click());
      await act(async () => kindItems()[0].dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })));
      expect(anyMenu()).toBe(0);
      mainButton().focus();
      await act(async () => mainButton().click());
      expect(useLaunchTarget.getState().target).toEqual(base);
      expect(document.activeElement).toBe(mainButton());
    });

    it("moves focus into the menu when the other part is pressed, and returns to the part that is current when the chosen clone goes away", async () => {
      await openCloneMenu("main");
      caretButton().focus();
      await act(async () => caretButton().click());
      expect(document.activeElement).toBe(cloneItems()[0]);
      await act(async () => cloneItems()[0].dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true })));
      expect(document.activeElement).toBe(cloneItems()[1]);
      await act(async () => cloneItems()[1].click());
      expect(kindItems()).toHaveLength(2);
      await act(async () => useReposStore.setState({ repos: [worktree, base] }));
      expect(anyMenu()).toBe(0);
      expect(document.activeElement).toBe(caretButton());
    });

    it("keeps the kind menu a menu of menuitems when the kinds change while it is open", async () => {
      useReposStore.setState({ repos: [worktree, base] });
      await render([sess("wt", { repo: worktree.name, worktree: true })]);
      await act(async () => caretButton().click());
      expect(document.querySelector(".launch-menu")?.getAttribute("role")).toBe("menu");
      rail.launchKinds = ["codex", "agy"];
      await render([sess("wt", { repo: worktree.name, worktree: true })]);
      const items = [...document.querySelectorAll<HTMLElement>(".launch-menu .ui-menu-item")];
      expect(items.map((i) => i.textContent?.trim())).toEqual(["Codex", "Antigravity"]);
      expect(items.every((i) => i.getAttribute("role") === "menuitem")).toBe(true);
    });

    it("closes the kind menu on Escape and Tab, returning focus to the caret", async () => {
      useReposStore.setState({ repos: [worktree, base] });
      await render([sess("wt", { repo: worktree.name, worktree: true })]);
      for (const key of ["Escape", "Tab"]) {
        await act(async () => caretButton().click());
        expect(kindItems()).toHaveLength(2);
        await act(async () => kindItems()[0].dispatchEvent(new KeyboardEvent("keydown", { key, bubbles: true })));
        expect(anyMenu()).toBe(0);
        expect(document.activeElement).toBe(caretButton());
      }
      expect(quickLaunch).not.toHaveBeenCalled();
    });

    it.each(["one clone", "no clones", "stopped"])("restores heading focus when the open menu becomes unavailable with %s", async (change) => {
      const button = await openCloneMenu("main");
      await act(async () => {
        if (change === "stopped") useWorkspaceStore.setState({ state: "stopped" });
        else useReposStore.setState({ repos: change === "one clone" ? [worktree, base] : [worktree] });
      });
      expect(anyMenu()).toBe(0);
      expect(document.activeElement).toBe(change === "one clone" ? button : host.querySelector(".act-gfold"));
      await act(async () => {
        useReposStore.setState({ repos: [worktree, base, second] });
        useWorkspaceStore.setState({ state: "running" });
      });
      expect(button.getAttribute("aria-expanded")).toBe("false");
      expect(anyMenu()).toBe(0);
      expect(useLaunchTarget.getState().target).toBeNull();
    });

    it("launches from the parent folder for a local-only worktree", async () => {
      const local = { name: "local", path: "/home/dev/repos/local" };
      useReposStore.setState({ repos: [{ name: "local@task", path: "/home/dev/repos/local@task", worktree: true, parent: local.name }, local] });
      await render([sess("wt", { repo: "local@task", worktree: true })]);
      await act(async () => mainButton().click());
      expect(useLaunchTarget.getState().target).toEqual(local);
    });

    it("disables both parts while the workspace is stopped or a base checkout cannot be resolved", async () => {
      useWorkspaceStore.setState({ state: "stopped" });
      useReposStore.setState({ repos: [worktree, base] });
      await render([sess("wt", { repo: worktree.name, worktree: true })]);
      for (const part of [mainButton, caretButton]) {
        expect(part().disabled).toBe(true);
        expect(part().getAttribute("aria-description")).toBe("Start the workspace to launch a session.");
        await act(async () => part().click());
      }
      expect(useLaunchTarget.getState().target).toBeNull();
      expect(anyMenu()).toBe(0);

      await act(async () => {
        useWorkspaceStore.setState({ state: "running" });
        useReposStore.setState({ repos: [worktree, { ...base, path: undefined }] });
      });
      for (const part of [mainButton, caretButton]) {
        expect(part().disabled).toBe(true);
        expect(part().getAttribute("aria-description")).toBe("No local checkout is available for this repository.");
        await act(async () => part().click());
      }
      expect(useLaunchTarget.getState().target).toBeNull();
      expect(anyMenu()).toBe(0);
    });

    it("leaves Launch disabled when no agent can start in a directory", async () => {
      rail.launchKinds = [];
      useReposStore.setState({ repos: [worktree, base] });
      await render([sess("wt", { repo: worktree.name, worktree: true })]);
      expect(mainButton().disabled).toBe(true);
      expect(mainButton().title).toBe("No available agents");
      expect(caretButton().disabled).toBe(true);
    });

    // #6333: nothing can start, but only because a provided route's budget is used up. Two clones
    // first: the clone menu has to stay open for both parts with no agent to start.
    it("asks which clone first when the only harness is used up", async () => {
      rail.launchKinds = [];
      const spent = { route: "bedrock-deployment", models: [], remainingMicro: 0, reset: "2027-01-01T00:00:00Z", exhausted: true };
      const before = rail.access;
      rail.access = { ...before, kinds: new Map([["claude", { kind: "claude", usableRoutes: [], providedRoutes: [spent] }]]) as never };
      try {
        await openCloneMenu("main");
        await act(async () => cloneItems()[1].click());
        expect(useLaunchTarget.getState().target).toEqual(second);
        useLaunchTarget.setState({ target: null });
        await openCloneMenu("caret");
        await act(async () => cloneItems()[0].click());
        expect(kindItems().map((b) => b.getAttribute("aria-disabled"))).toEqual(["true"]);
      } finally {
        rail.access = before;
      }
    });

    it("keeps both parts when the only harness is used up, and says so in them", async () => {
      rail.launchKinds = [];
      const spent = { route: "bedrock-deployment", models: [], remainingMicro: 0, reset: "2027-01-01T00:00:00Z", exhausted: true };
      const before = rail.access;
      rail.access = { ...before, kinds: new Map([["claude", { kind: "claude", usableRoutes: [], providedRoutes: [spent] }]]) as never };
      try {
        useReposStore.setState({ repos: [worktree, base] });
        await render([sess("wt", { repo: worktree.name, worktree: true })]);
        expect(mainButton().disabled).toBe(false);
        expect(mainButton().title).toContain("used up this month's budget");
        expect(caretButton().disabled).toBe(false);
        await act(async () => caretButton().click());
        expect(kindItems().map((b) => b.getAttribute("aria-disabled"))).toEqual(["true"]);
        expect(kindItems()[0].textContent).toContain("budget used up");
        await act(async () => kindItems()[0].click());
        expect(quickLaunch).not.toHaveBeenCalled();
        expect(anyMenu()).toBe(1);
        // The inactive item is still the menu's to focus, and Escape hands the focus back.
        expect(document.activeElement).toBe(kindItems()[0]);
        await act(async () => {
          document.activeElement!.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
        });
        expect(anyMenu()).toBe(0);
        expect(document.activeElement).toBe(caretButton());
        await act(async () => mainButton().click());
        expect(useLaunchTarget.getState().target).toEqual(base);
      } finally {
        rail.access = before;
      }
    });
  });

  describe("unattended groups", () => {
    const storedFoldedKeys = () => JSON.parse(readFoldValue(ACTIVE_GROUPS_FOLDED_KEY) || "[]") as string[];
    const headBtn = (key: string) => host.querySelector<HTMLButtonElement>(`[data-active-group="${key}"] .act-gfold`)!;
    const list = [
      sess("home"),
      sess("run", { origin: "queue", state: "question" }),
      sess("rev", { origin: "session", originSession: "run" }),
      sess("tick", { origin: "schedule", scheduleId: "sc1" }),
      sess("idle-run", { origin: "queue", alive: false }),
    ];

    it("come last, start folded with their counts, and open on the heading, remembered per tenant", async () => {
      await render(list);
      expect(heads()).toEqual(["Other sessions", "Other runs", "Schedules"]);
      expect(cards()).toEqual(["home"]);
      expect(headBtn("u:autorun").getAttribute("aria-expanded")).toBe("false");
      expect(headBtn("u:autorun").querySelector(".ovw-gcount")?.textContent).toBe("2 running / 2 total");
      expect(headBtn("u:autorun").querySelector(".act-gwait")?.textContent).toBe("1");
      await act(async () => headBtn("u:autorun").click());
      // The run is a family: its reviewer is folded under it.
      expect(cards()).toEqual(["home", "run"]);
      expect(JSON.parse(readFoldValue(ACTIVE_GROUPS_OPENED_KEY) || "[]")).toEqual(["u:autorun"]);
      expect(JSON.parse(readFoldValue(ACTIVE_GROUPS_FOLDED_KEY) || "[]")).toEqual([]);
      await act(async () => setFoldScope({ tenant: "t2" }));
      expect(headBtn("u:autorun").getAttribute("aria-expanded")).toBe("false");
      await act(async () => setFoldScope({ tenant: "t1" }));
      expect(headBtn("u:autorun").getAttribute("aria-expanded")).toBe("true");
    });

    it("labels each queue and remembers its fold independently as metadata loads", async () => {
      const runs = [
        sess("run-a", { origin: "queue", queueCategoryId: "a" }),
        sess("review-a", { origin: "session", originSession: "run-a" }),
        sess("run-b", { origin: "queue", queueCategoryId: "b" }),
      ];
      await render(runs);
      // Until the queue list loads, no category is known: one "Other runs" group, as in the Auto-run view.
      expect(heads()).toEqual(["Other runs"]);
      const cache = useQueueSettingsCache.getState();
      await act(async () => cache.publish(queueScope(), cache.begin(), readMemoQueues({
        queues: [
          { categoryId: "a", category: "Reviews", repo: "app", categoryPosition: 2 },
          { categoryId: "b", category: "Builds", repo: "app", categoryPosition: 1 },
        ],
      })!));
      expect(heads()).toEqual(["app / Builds", "app / Reviews"]);
      expect(headBtn("u:autorun:a").getAttribute("aria-label")).toBe("app / Reviews, 2 running / 2 total");
      expect(headBtn("u:autorun:a").getAttribute("aria-expanded")).toBe("false");
      expect(headBtn("u:autorun:b").getAttribute("aria-expanded")).toBe("false");
      await act(async () => headBtn("u:autorun:a").click());
      expect(cards()).toEqual(["run-a"]);
      expect(JSON.parse(readFoldValue(ACTIVE_GROUPS_OPENED_KEY) || "[]")).toEqual(["u:autorun:a"]);
      // Its queue settings vanish: the run moves to the one "Other runs" group, which opens for it.
      await act(async () => cache.applyRemoved(queueScope(), "a"));
      expect(heads()).toEqual(["app / Builds", "Other runs"]);
      expect(cards()).toEqual(["run-a"]);
      expect(headBtn("u:autorun:b").getAttribute("aria-expanded")).toBe("false");
    });

    describe("a queue list that re-files the runs", () => {
      const opened = () => JSON.parse(readFoldValue(ACTIVE_GROUPS_OPENED_KEY) || "[]") as string[];
      const publish = (...ids: string[]) =>
        act(async () => {
          const cache = useQueueSettingsCache.getState();
          cache.publish(queueScope(), cache.begin(), readMemoQueues({
            queues: ids.map((id, i) => ({ categoryId: id, category: "Queue " + id, repo: "app", categoryPosition: i })),
          })!);
        });
      const press = (key: string) => act(async () => headBtn(key).click());
      const expanded = (key: string) => headBtn(key).getAttribute("aria-expanded");
      const refuseWrites = async (actions: () => Promise<unknown>) => {
        const set = Storage.prototype.setItem;
        const refused = vi.spyOn(Storage.prototype, "setItem").mockImplementation(function (this: Storage, key: string, value: string) {
          if (key.startsWith(ACTIVE_GROUPS_OPENED_KEY)) throw new DOMException("full", "QuotaExceededError");
          set.call(this, key, value);
        });
        try {
          await actions();
        } finally {
          refused.mockRestore();
        }
      };
      const runs = [
        sess("run-a", { origin: "queue", queueCategoryId: "a" }),
        sess("run-b", { origin: "queue", queueCategoryId: "b" }),
        sess("run-c", { origin: "queue", queueCategoryId: "c" }),
      ];

      it("opens every queue heading a run on screen moves into when the list arrives, and remembers it", async () => {
        await render(runs.slice(0, 2));
        await press("u:autorun");
        expect(cards()).toEqual(["run-a", "run-b"]);
        await publish("a", "b");
        expect(cards()).toEqual(["run-a", "run-b"]);
        expect(opened()).toEqual(["u:autorun", "a:autorun:a", "a:autorun:b"]);
      });

      it("leaves a heading the member folded folded, and opens the one never touched", async () => {
        await publish("a", "b");
        await render(runs.slice(0, 2));
        await press("u:autorun:a");
        await press("u:autorun:a");
        expect(opened()).toEqual(["f:autorun:a"]);
        // The ordinary groups' list, which has its own cap, is not used.
        expect(storedFoldedKeys()).toEqual([]);
        // The settings go: both runs are under "Other runs", which the member opens.
        await publish();
        await press("u:autorun");
        expect(cards()).toEqual(["run-a", "run-b"]);
        await publish("a", "b");
        expect(expanded("u:autorun:a")).toBe("false");
        expect(expanded("u:autorun:b")).toBe("true");
        expect(cards()).toEqual(["run-b"]);
        // Opening it again forgets the fold.
        await press("u:autorun:a");
        expect(opened()).not.toContain("f:autorun:a");
        expect(opened()).toContain("u:autorun:a");
        expect(cards()).toEqual(["run-a", "run-b"]);
      });

      it("honors a folded Other runs when a run goes back into it", async () => {
        await render(runs.slice(0, 1));
        await press("u:autorun");
        await press("u:autorun");
        await publish("a");
        await press("u:autorun:a");
        await publish();
        expect(expanded("u:autorun")).toBe("false");
        expect(cards()).toEqual([]);
      });

      it("opens nothing for runs nobody had on screen", async () => {
        await render(runs);
        await publish("a", "b", "c");
        expect(cards()).toEqual([]);
        expect(opened()).toEqual([]);
        // A run arriving after the list did has moved from nowhere.
        await render([...runs, sess("run-d", { origin: "queue", queueCategoryId: "d" })]);
        await publish("a", "b", "c", "d");
        expect(opened()).toEqual([]);
      });

      it("does not carry a run on screen across a tenant switch", async () => {
        // The other tenant has "Other runs" open too, so the previous tenant's rows show under it.
        setFoldScope({ tenant: "t2" });
        writeFoldValue(ACTIVE_GROUPS_OPENED_KEY, JSON.stringify(["u:autorun"]));
        setFoldScope({ tenant: "t1" });
        await render(runs.slice(0, 1));
        await press("u:autorun");
        await act(async () => setFoldScope({ tenant: "t2" }));
        expect(cards()).toEqual(["run-a"]);
        // The new list and the new queue list in one commit: the same name was never on screen here.
        await act(async () => {
          useSessionsStore.setState({ sessions: [...runs.slice(0, 1)], owner: foldScopeKey() });
          const cache = useQueueSettingsCache.getState();
          cache.publish(queueScope(), cache.begin(), readMemoQueues({ queues: [{ categoryId: "a", category: "Queue a", repo: "app" }] })!);
        });
        expect(expanded("u:autorun:a")).toBe("false");
        expect(opened()).toEqual(["u:autorun"]);
      });

      it("does not carry a run across a switch whose new list arrives in the same commit", async () => {
        await render(runs.slice(0, 1));
        await press("u:autorun");
        await act(async () => {
          setFoldScope({ tenant: "t2" });
          useSessionsStore.setState({ sessions: [...runs.slice(0, 1)], owner: foldScopeKey() });
          const cache = useQueueSettingsCache.getState();
          cache.publish(queueScope(), cache.begin(), readMemoQueues({ queues: [{ categoryId: "a", category: "Queue a", repo: "app" }] })!);
        });
        expect(heads()).toEqual(["app / Queue a"]);
        expect(opened()).toEqual([]);
      });

      it("opens nothing while the view is behind another, and compares with what it last showed", async () => {
        writeFoldValue(ACTIVE_GROUPS_OPENED_KEY, JSON.stringify(["u:autorun"]));
        // Never shown: the rail mounts it behind the view on screen.
        await render(runs.slice(0, 1), foldScopeKey(), false);
        await publish("a");
        await render(runs.slice(0, 1));
        expect(opened()).toEqual(["u:autorun"]);
        // Shown, then left: the move waits until the member is back.
        await publish();
        expect(cards()).toEqual(["run-a"]);
        await render(runs.slice(0, 1), foldScopeKey(), false);
        await publish("a");
        expect(opened()).toEqual(["u:autorun"]);
        await render(runs.slice(0, 1));
        expect(cards()).toEqual(["run-a"]);
        expect(opened()).toEqual(["u:autorun", "a:autorun:a"]);
      });

      it("honors a fold another tab of this browser stored since the list was read", async () => {
        await render(runs.slice(0, 2));
        await press("u:autorun");
        // Written past this tree's state, as another tab's write is.
        writeFoldValue(ACTIVE_GROUPS_OPENED_KEY, JSON.stringify(["u:autorun", "f:autorun:a"]));
        await publish("a", "b");
        expect(expanded("u:autorun:a")).toBe("false");
        expect(expanded("u:autorun:b")).toBe("true");
        expect(opened()).toEqual(["u:autorun", "f:autorun:a", "a:autorun:b"]);
      });

      it("honors another tab's fold when the move destination already looks open here", async () => {
        writeFoldValue(ACTIVE_GROUPS_OPENED_KEY, JSON.stringify(["u:autorun", "u:autorun:a"]));
        await render(runs.slice(0, 1));
        expect(cards()).toEqual(["run-a"]);
        writeFoldValue(ACTIVE_GROUPS_OPENED_KEY, JSON.stringify(["u:autorun", "f:autorun:a"]));
        const set = vi.spyOn(Storage.prototype, "setItem");
        try {
          await publish("a");
          expect(expanded("u:autorun:a")).toBe("false");
          expect(cards()).toEqual([]);
          expect(set.mock.calls.some(([key]) => key.startsWith(ACTIVE_GROUPS_OPENED_KEY))).toBe(false);
        } finally {
          set.mockRestore();
        }
      });

      it("keeps another tab's fold when a different heading is pressed here", async () => {
        await render(runs.slice(0, 2));
        await press("u:autorun");
        writeFoldValue(ACTIVE_GROUPS_OPENED_KEY, JSON.stringify(["u:autorun", "f:autorun:a"]));
        await render([...runs.slice(0, 2), sess("tick", { origin: "schedule", scheduleId: "sc1" })]);
        await press("u:schedule");
        await publish("a", "b");
        expect(expanded("u:autorun:a")).toBe("false");
        expect(opened()).toContain("f:autorun:a");
      });

      it("saves a fold into a storage with no room to grow, so it survives a tenant round trip", async () => {
        await render(runs.slice(0, 1));
        await press("u:autorun");
        await publish("a");
        const set = Storage.prototype.setItem;
        const full = vi.spyOn(Storage.prototype, "setItem").mockImplementation(function (this: Storage, k: string, v: string) {
          if (k.startsWith(ACTIVE_GROUPS_OPENED_KEY) && v.length > (this.getItem(k)?.length ?? 0)) throw new DOMException("full", "QuotaExceededError");
          set.call(this, k, v);
        });
        try {
          await press("u:autorun:a");
          await act(async () => setFoldScope({ tenant: "t2" }));
          await act(async () => setFoldScope({ tenant: "t1" }));
        } finally {
          full.mockRestore();
        }
        expect(expanded("u:autorun:a")).toBe("false");
      });

      it("keeps a fold that storage refused to save", async () => {
        await render(runs.slice(0, 1));
        await press("u:autorun");
        await publish("a");
        const set = Storage.prototype.setItem;
        const full = vi.spyOn(Storage.prototype, "setItem").mockImplementation(function (this: Storage, k: string, v: string) {
          if (k.startsWith(ACTIVE_GROUPS_OPENED_KEY)) throw new DOMException("full", "QuotaExceededError");
          set.call(this, k, v);
        });
        try {
          await press("u:autorun:a");
        } finally {
          full.mockRestore();
        }
        expect(opened()).toContain("a:autorun:a");
        await publish();
        await publish("a");
        expect(expanded("u:autorun:a")).toBe("false");
      });

      it("reads the next tenant's latest choices after a refused write", async () => {
        const tick = sess("tick", { origin: "schedule", scheduleId: "sc1" });
        await render([tick]);
        const set = vi.spyOn(Storage.prototype, "setItem").mockImplementationOnce(() => {
          throw new DOMException("full", "QuotaExceededError");
        });
        try {
          await press("u:schedule");
          expect(opened()).toEqual([]);
          expect(expanded("u:schedule")).toBe("true");
        } finally {
          set.mockRestore();
        }
        await act(async () => setFoldScope({ tenant: "t2" }));
        await render([tick]);
        writeFoldValue(ACTIVE_GROUPS_OPENED_KEY, JSON.stringify(["f:autorun:a"]));
        await press("u:schedule");
        expect(opened()).toEqual(["f:autorun:a", "u:schedule"]);
      });

      it("preserves another tab's choices when pruning after a refused write", async () => {
        const tick = sess("tick", { origin: "schedule", scheduleId: "sc1" });
        await publish("a");
        writeFoldValue(ACTIVE_GROUPS_OPENED_KEY, JSON.stringify(["a:autorun:a"]));
        await render([tick]);
        const set = vi.spyOn(Storage.prototype, "setItem").mockImplementationOnce(() => {
          throw new DOMException("full", "QuotaExceededError");
        });
        try {
          await press("u:schedule");
          expect(expanded("u:schedule")).toBe("true");
          expect(opened()).toEqual(["a:autorun:a"]);
        } finally {
          set.mockRestore();
        }
        writeFoldValue(ACTIVE_GROUPS_OPENED_KEY, JSON.stringify(["a:autorun:a", "f:autorun:b"]));
        await publish();
        expect(opened()).toEqual(["f:autorun:b", "u:schedule"]);
      });

      it("preserves the order in which this tab opened headings while storage refused writes", async () => {
        await publish("a", "b", "c");
        const saved = ["f:autorun:a", "f:autorun:b", "a:autorun:c"];
        writeFoldValue(ACTIVE_GROUPS_OPENED_KEY, JSON.stringify(saved));
        await render(runs.slice(0, 2));
        await refuseWrites(async () => {
          await press("u:autorun:b");
          await press("u:autorun:a");
        });
        writeFoldValue(ACTIVE_GROUPS_OPENED_KEY, JSON.stringify([...saved, "f:autorun:d"]));
        await publish("a", "b");
        expect(opened()).toEqual(["f:autorun:d", "u:autorun:b", "u:autorun:a"]);
      });

      it.each([false, true])("rechecks pending evictions after another tab folds (second open: %s)", async (secondOpen) => {
        const oldest = "u:autorun:b";
        const otherTabChoice = "u:autorun:z";
        const gone = Array.from({ length: 198 }, (_, i) => "u:autorun:gone" + i);
        const saved = [oldest, ...gone, otherTabChoice, "a:autorun:c"];
        writeFoldValue(ACTIVE_GROUPS_OPENED_KEY, JSON.stringify(saved));
        await publish("a", "b", "c");
        await render([...runs.slice(0, 2), sess("tick", { origin: "schedule", scheduleId: "sc1" })]);
        await refuseWrites(async () => {
          await press("u:schedule");
          if (secondOpen) await press("u:autorun:a");
        });
        expect(opened()).toEqual(saved);
        expect(expanded(oldest)).toBe("false");
        expect(expanded("u:schedule")).toBe("true");

        writeFoldValue(ACTIVE_GROUPS_OPENED_KEY, JSON.stringify([oldest, ...gone, "a:autorun:c", "f:autorun:z"]));
        await publish("a", "b");
        expect(opened()).toEqual([
          ...(secondOpen ? [] : [oldest]), ...gone, "f:autorun:z", "u:schedule",
          ...(secondOpen ? ["u:autorun:a"] : []),
        ]);
        expect(expanded(oldest)).toBe(secondOpen ? "false" : "true");
      });

      it("remembers the new order when reopening a provisionally evicted heading", async () => {
        const oldest = "u:autorun:b";
        const gone = Array.from({ length: 199 }, (_, i) => "u:autorun:gone" + i);
        const saved = [oldest, ...gone, "a:autorun:c"];
        writeFoldValue(ACTIVE_GROUPS_OPENED_KEY, JSON.stringify(saved));
        await publish("a", "b", "c");
        await render([runs[1], sess("tick", { origin: "schedule", scheduleId: "sc1" })]);
        await refuseWrites(async () => {
          await press("u:schedule");
          expect(expanded(oldest)).toBe("false");
          await press(oldest);
        });
        expect(expanded(oldest)).toBe("true");
        writeFoldValue(ACTIVE_GROUPS_OPENED_KEY, JSON.stringify([...saved, "f:autorun:z"]));
        await publish("a", "b");
        expect(opened()).toEqual([...gone.slice(1), "f:autorun:z", "u:schedule", oldest]);
      });

      it.each([false, true])("keeps a run visible when it moves into a provisionally evicted heading (space freed: %s)", async (freedSpace) => {
        const oldest = "u:autorun:b";
        const gone = Array.from({ length: 198 }, (_, i) => "u:autorun:gone" + i);
        writeFoldValue(ACTIVE_GROUPS_OPENED_KEY, JSON.stringify([oldest, ...gone, "u:autorun"]));
        await render([runs[1], sess("tick", { origin: "schedule", scheduleId: "sc1" })]);
        expect(cards()).toContain("run-b");
        await refuseWrites(() => press("u:schedule"));
        if (freedSpace) {
          writeFoldValue(ACTIVE_GROUPS_OPENED_KEY, JSON.stringify([oldest, ...gone.slice(1), "u:autorun", "f:autorun:gone0"]));
        }

        await publish("b");
        expect(cards()).toContain("run-b");
        expect(expanded(oldest)).toBe("true");
        expect(opened().filter((entry) => entry.endsWith(":autorun:b"))).toEqual([freedSpace ? oldest : "a:autorun:b"]);
      });

      it("preserves another tab's saved fold over an unsaved open of the same heading", async () => {
        await publish("a");
        writeFoldValue(ACTIVE_GROUPS_OPENED_KEY, JSON.stringify(["a:autorun:a"]));
        await render([sess("tick", { origin: "schedule", scheduleId: "sc1" })]);
        await refuseWrites(() => press("u:schedule"));
        expect(expanded("u:schedule")).toBe("true");
        writeFoldValue(ACTIVE_GROUPS_OPENED_KEY, JSON.stringify(["a:autorun:a", "f:schedule"]));
        await publish();
        expect(opened()).toEqual(["f:schedule"]);
        expect(expanded("u:schedule")).toBe("false");
      });

      it("does not restore an unsaved open after returning to the same tenant", async () => {
        const tick = sess("tick", { origin: "schedule", scheduleId: "sc1" });
        await publish("a");
        writeFoldValue(ACTIVE_GROUPS_OPENED_KEY, JSON.stringify(["a:autorun:a"]));
        await render([tick]);
        await refuseWrites(() => press("u:schedule"));
        expect(expanded("u:schedule")).toBe("true");
        await act(async () => setFoldScope({ tenant: "t2" }));
        await act(async () => setFoldScope({ tenant: "t1" }));
        await publish();
        expect(opened()).toEqual([]);
        expect(expanded("u:schedule")).toBe("false");
      });

      it("avoids writing when pruning cancels an unsaved automatic open", async () => {
        await render(runs.slice(0, 1));
        await press("u:autorun");
        await refuseWrites(() => publish("a"));
        expect(expanded("u:autorun:a")).toBe("true");
        const set = vi.spyOn(Storage.prototype, "setItem");
        try {
          await publish();
          expect(opened()).toEqual(["u:autorun"]);
          expect(set.mock.calls.some(([key]) => key.startsWith(ACTIVE_GROUPS_OPENED_KEY))).toBe(false);
        } finally {
          set.mockRestore();
        }
      });

      it("pushes no choice out of a full list when it opens a heading for a moved run", async () => {
        // Queue b's heading is the oldest entry, and its run is out of the list for now.
        const gone = Array.from({ length: 198 }, (_, i) => "u:autorun:gone" + i);
        writeFoldValue(ACTIVE_GROUPS_OPENED_KEY, JSON.stringify(["u:autorun:b", ...gone, "u:autorun"]));
        await publish("b");
        await render([runs[0], runs[2]]);
        await publish("a", "b", "c");
        expect(cards()).toEqual(["run-a", "run-c"]);
        // Closing one by hand does not cut the list back either.
        await press("u:autorun:a");
        await render(runs);
        expect(expanded("u:autorun:b")).toBe("true");
        expect(opened()).toHaveLength(202);
      });

      it("takes none of the member's room for a heading a move opened", async () => {
        const gone = Array.from({ length: 197 }, (_, i) => "u:autorun:gone" + i);
        writeFoldValue(ACTIVE_GROUPS_OPENED_KEY, JSON.stringify(["u:autorun:b", ...gone, "u:autorun"]));
        const tick = sess("tick", { origin: "schedule", scheduleId: "sc1" });
        await publish("b");
        await render([runs[0], tick]);
        await publish("a", "b");
        expect(expanded("u:autorun:a")).toBe("true");
        // The 200th choice of the member's own: nothing has to make way for it.
        await press("u:schedule");
        await render([...runs.slice(0, 2), tick]);
        expect(expanded("u:autorun:b")).toBe("true");
        expect(opened()).toContain("u:autorun:b");
      });

      it.each([200, 201])("caps %i stored manual opens without dropping folds", async (count) => {
        const gone = Array.from({ length: count - 1 }, (_, i) => "u:autorun:gone" + i);
        // A full list of opened headings, and one fold by hand of a queue with no run right now.
        writeFoldValue(ACTIVE_GROUPS_OPENED_KEY, JSON.stringify(["f:autorun:z", "u:autorun", ...gone]));
        await publish("a");
        await render(runs.slice(0, 1));
        // Opening one more by hand drops the oldest opened entry, never the fold.
        await press("u:autorun:a");
        expect(opened()).toContain("f:autorun:z");
        expect(opened()).not.toContain("u:autorun");
        expect(opened()).toHaveLength(201);
        // Folding it takes no room from the opened ones.
        await press("u:autorun:a");
        expect(opened().filter((k) => !k.startsWith("f:"))).toHaveLength(199);
        expect(opened()).toContain("f:autorun:z");
      });

      it("honors the oldest manual fold after folding more than 200 headings", async () => {
        const folds = ["f:autorun:a", ...Array.from({ length: 199 }, (_, i) => "f:autorun:gone" + i)];
        writeFoldValue(ACTIVE_GROUPS_OPENED_KEY, JSON.stringify([...folds, "u:autorun", "u:schedule"]));
        await render([runs[0], sess("tick", { origin: "schedule", scheduleId: "sc1" })]);
        await press("u:schedule");
        expect(opened()).toEqual([...folds, "u:autorun", "f:schedule"]);
        await publish("a");
        expect(expanded("u:autorun:a")).toBe("false");
      });

      it("forgets automatic opens only for queues missing from a loaded list", async () => {
        const saved = ["a:autorun:a", "a:autorun:b", "a:autorun", "u:autorun:manual", "f:autorun:folded"];
        writeFoldValue(ACTIVE_GROUPS_OPENED_KEY, JSON.stringify(saved));
        await render([]);
        expect(opened()).toEqual(saved);
        await publish("a", "b");
        expect(opened()).toEqual(saved);
        await publish("b");
        expect(opened()).toEqual(saved.slice(1));
        await render([runs[1]]);
        expect(expanded("u:autorun:b")).toBe("true");
      });

      it("drops this tab's stale automatic open after another tab prunes it", async () => {
        await publish("a");
        writeFoldValue(ACTIVE_GROUPS_OPENED_KEY, JSON.stringify(["a:autorun:a"]));
        await render([]);
        writeFoldValue(ACTIVE_GROUPS_OPENED_KEY, JSON.stringify([]));
        const set = vi.spyOn(Storage.prototype, "setItem");
        try {
          await publish();
          expect(set.mock.calls.some(([key]) => key.startsWith(ACTIVE_GROUPS_OPENED_KEY))).toBe(false);
        } finally {
          set.mockRestore();
        }
        await publish("a");
        await render(runs.slice(0, 1));
        expect(expanded("u:autorun:a")).toBe("false");
      });

      it("compares nothing with another tenant's rows after a switch and back while hidden", async () => {
        await publish("a");
        await render(runs.slice(0, 1));
        await press("u:autorun:a");
        const mine = foldScopeKey();
        await render(runs.slice(0, 1), mine, false);
        await act(async () => setFoldScope({ tenant: "t2" }));
        await render([sess("run-a", { origin: "queue" })], foldScopeKey(), false);
        const theirs = foldScopeKey();
        await act(async () => setFoldScope({ tenant: "t1" }));
        // Back, and on screen before this tenant's list has arrived.
        await render([sess("run-a", { origin: "queue" })], theirs);
        expect(opened()).toEqual(["u:autorun:a"]);
      });

      it("writes nothing while the rows on screen are still the previous tenant's", async () => {
        await publish("a");
        await render(runs.slice(0, 1));
        await press("u:autorun:a");
        // The switch drops the queue list too, so the old rows move to "Other runs" at once.
        await act(async () => {
          setFoldScope({ tenant: "t2" });
          useQueueSettingsCache.getState().reset();
        });
        expect(heads()).toEqual(["Other runs"]);
        expect(opened()).toEqual([]);
      });
    });

    it("Schedules folds, opens and is stored like Auto-run, and a shown schedule worktree child is listed once", async () => {
      useReposStore.setState({ repos: [{ name: "app", remote: "github.com", remotePath: "acme/app" }, { name: "app@wip-x", remote: "github.com", remotePath: "acme/app", worktree: true, parent: "app" }] });
      useSchedulesStore.setState({ shownIds: new Set(["sc1"]) });
      await render([
        sess("tick", { origin: "schedule", scheduleId: "sc1" }),
        sess("wt", { origin: "session", originSession: "tick", worktree: true, repo: "app@wip-x" }),
        sess("run", { origin: "queue" }),
      ]);
      expect(headBtn("u:schedule").getAttribute("aria-expanded")).toBe("false");
      expect(headBtn("u:schedule").querySelector(".ovw-gname")?.textContent).toBe("Schedules");
      // The worktree child sits under its repository, once; the folded group lists only the run itself.
      expect(cards()).toEqual(["wt"]);
      await act(async () => headBtn("u:autorun").click());
      await act(async () => headBtn("u:schedule").click());
      expect(cards().sort()).toEqual(["run", "tick", "wt"]);
      expect(JSON.parse(readFoldValue(ACTIVE_GROUPS_OPENED_KEY) || "[]")).toEqual(["u:autorun", "u:schedule"]);
    });

    it("leaves their waiting sessions out of the rail icon's count", async () => {
      await render([sess("run", { origin: "queue", state: "question" }), sess("mine", { state: "question" })]);
      const waiting = waitingSessions(useSessionsStore.getState().sessions);
      expect(waiting).toBe(1);
      expect(sessionBadges(waiting, false, true).active).toEqual({ tone: "waiting", count: 1 });
      expect(host.querySelector('[data-active-group="u:autorun"] .act-gwait')?.textContent).toBe("1");
    });

    it("appear only while an unattended run is running", async () => {
      await render([sess("home"), sess("idle-run", { origin: "queue", alive: false })]);
      expect(heads()).toEqual(["Other sessions"]);
    });

    it("do not count on the section total", async () => {
      await render(list);
      expect(host.querySelector(".ui-section-count")?.textContent).toBe("1");
    });
  });
});

// #7522: a space heading has its own menu, with the folder entries of the Sessions view's row.
describe("Active space heading menu", () => {
  const writeText = vi.fn(async (_text: string) => {});
  beforeEach(() => {
    writeText.mockClear();
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });
    useFilesStore.setState({ reveal: { path: null, n: 0, focus: false } });
  });
  const inSpace = () => render([sess("sp", { space: "q3-abcdef" })]);
  const menu = () => document.body.querySelector(".act-gmenu");
  const items = () => [...document.body.querySelectorAll<HTMLButtonElement>(".act-gmenu [role=menuitem]")];
  const item = (label: string) => items().find((b) => b.textContent?.trim() === label)!;
  const rightClick = () =>
    act(async () => {
      host.querySelector(".act-gtitle")!.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 10, clientY: 10 }));
    });
  const click = async (label: string) => {
    await act(async () => item(label).click());
    await flush();
  };

  it("copies the space's path and its folder name, and opens the folder", async () => {
    await inSpace();
    await rightClick();
    expect(items().map((b) => b.textContent?.trim())).toEqual(["Open the folder", "Copy the path", "Copy the directory name"]);
    expect(menu()?.getAttribute("aria-label")).toContain("Q3 report");
    await click("Copy the path");
    expect(writeText).toHaveBeenLastCalledWith("/home/dev/spaces/q3-abcdef");
    expect(menu()).toBeNull();
    await rightClick();
    await click("Copy the directory name");
    expect(writeText).toHaveBeenLastCalledWith("q3-abcdef");
    await rightClick();
    await click("Open the folder");
    expect(useFilesStore.getState().reveal.path).toBe("spaces/q3-abcdef");
  });

  it("opens from the Menu key on the heading", async () => {
    await inSpace();
    await act(async () => {
      host.querySelector(".act-gfold")!.dispatchEvent(new KeyboardEvent("keydown", { key: "ContextMenu", bubbles: true, cancelable: true }));
    });
    expect(item("Copy the path")).toBeTruthy();
  });

  it("still copies while the workspace is stopped, but does not open the folder", async () => {
    useWorkspaceStore.setState({ state: "stopped" });
    await render([sess("sp", { space: "q3-abcdef", alive: false, stoppedAt: new Date().toISOString() })]);
    await rightClick();
    expect(item("Open the folder").disabled).toBe(true);
    await click("Copy the path");
    expect(writeText).toHaveBeenLastCalledWith("/home/dev/spaces/q3-abcdef");
  });

  it("offers only the folder name for a space the list does not name", async () => {
    useSpacesStore.setState({ spaces: [] });
    await inSpace();
    await rightClick();
    expect(item("Open the folder").disabled).toBe(true);
    expect(item("Copy the path").disabled).toBe(true);
    expect(item("Copy the directory name").disabled).toBe(false);
  });

  it("does not open from the Launch menu's portal", async () => {
    rail.launchKinds = ["claude", "codex"];
    await inSpace();
    await act(async () => host.querySelector<HTMLElement>(".act-gtitle .launch-caret")!.click());
    const launch = document.body.querySelector<HTMLElement>('.launch-menu [role^="menuitem"]')!;
    await act(async () => {
      launch.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true }));
      launch.dispatchEvent(new KeyboardEvent("keydown", { key: "ContextMenu", bubbles: true, cancelable: true }));
    });
    expect(menu()).toBeNull();
  });

  it("closes when its heading leaves the list", async () => {
    await inSpace();
    await rightClick();
    await render([sess("home")]);
    expect(menu()).toBeNull();
  });

  it("moves the focus on when the focused item turns disabled", async () => {
    // The roving hook skips items with no layout box, which in jsdom is every one.
    const layout = vi.spyOn(HTMLElement.prototype, "offsetParent", "get").mockImplementation(function (this: HTMLElement) {
      return this.parentElement;
    });
    onTestFinished(() => layout.mockRestore());
    await render([sess("sp", { space: "q3-abcdef", alive: false, stoppedAt: new Date().toISOString() })]);
    await rightClick();
    expect(document.activeElement).toBe(item("Open the folder"));
    await act(async () => useWorkspaceStore.setState({ state: "stopped" }));
    expect(document.activeElement).toBe(item("Copy the path"));
  });
});
