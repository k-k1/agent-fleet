// History <-> layout sync. A history entry is a snapshot of the layout, so a commit that pushes
// no entry (tab selection, pane activation, wrap, divider drag) must replace the standing entry;
// otherwise the next popstate restores a stale snapshot. Modals close by firing history.back()
// (the back-to-close guard in lib/backClose), so the bug always surfaces as "opening and closing
// a modal switches the tab on its own".
import { describe, expect, it, beforeEach } from "vitest";
import { setTenant, setUser } from "../core/api/client.ts";
import { LKEY_NEW } from "./migrate.ts";
import { allPanes } from "./ops.ts";
import { layoutEntry, restorableLayout, useLayoutStore, wireLayoutHistory } from "./store.ts";
import type { Layout, OpenTarget } from "./types.ts";

const tabbedLayout = (selected: string): Layout => ({
  version: 3,
  mode: "tabs",
  cols: [{
    id: "c0",
    rowRatio: 0.5,
    cells: [{
      id: "g0",
      selectedViewId: selected,
      views: [
        { id: "p0", session: "alpha", content: { kind: "terminal", chat: false }, wrap: null },
        { id: "p1", session: "beta", content: { kind: "terminal", chat: false }, wrap: null },
      ],
    }],
  }],
  colRatios: [1],
  activeCellId: "g0",
});

const selectedTab = (): string | null =>
  useLayoutStore.getState().layout.cols[0].cells[0].selectedViewId;

/** popstate arrives asynchronously even in jsdom (history.back() is queued as a task). */
const back = (): Promise<void> =>
  new Promise((resolve) => {
    window.addEventListener("popstate", () => setTimeout(resolve, 0), { once: true });
    history.back();
  });

/** The modal's back-to-close guard (the same entry lib/backClose pushes). */
const openModal = (): void => {
  history.pushState({ __af: true, afModal: true }, "");
};

describe("layout history", () => {
  let unwire: (() => void) | null = null;

  beforeEach(() => {
    unwire?.();
    const l = tabbedLayout("p0");
    useLayoutStore.setState({ layout: l, hydrated: true });
    history.replaceState({ __af: true, layout: l }, "");
    unwire = wireLayoutHistory();
    return () => {
      unwire?.();
      unwire = null;
    };
  });

  it("keeps the selected tab when a modal is opened and closed", async () => {
    useLayoutStore.getState().selectTab("p1");
    expect(selectedTab()).toBe("p1");

    openModal();
    await back(); // closing via ✕ / Esc / backdrop click consumes the guard entry

    expect(selectedTab()).toBe("p1");
  });

  it("keeps the selected tab when the modal opens right after the tab switch", async () => {
    useLayoutStore.getState().selectTab("p1");
    openModal();
    await back();

    expect(selectedTab()).toBe("p1");
  });

  it("does not reset the layout when popping onto a modal guard entry", async () => {
    // Close only the top of two stacked modals: the entry we land on is a guard entry with no
    // layout, so reading "no layout" as "initial layout" would wipe everything.
    openModal();
    openModal();
    await back();

    expect(useLayoutStore.getState().layout.cols[0].cells[0].views).toHaveLength(2);
    expect(selectedTab()).toBe("p0");
  });

  it("restores the tab that was on screen when the browser back button is used", async () => {
    // Not just modals: the entry any entry-pushing operation leaves behind is stale the same way.
    useLayoutStore.getState().selectTab("p1");
    useLayoutStore.getState().splitRight();
    await back(); // undo the split -> back to what was on screen (p1 selected)

    expect(useLayoutStore.getState().layout.cols).toHaveLength(1);
    expect(selectedTab()).toBe("p1");
  });
});

describe("whose history entry is restored", () => {
  const store = () => useLayoutStore.getState();
  const open = (filePath: string) => store().openTarget({ content: { kind: "file", filePath } } as OpenTarget);
  const filesOf = (l: Layout) => allPanes(l).flatMap((p) => (p.content.kind === "file" ? [p.content.filePath] : []));
  const files = () => filesOf(store().layout);
  const stored = (user: string, tenant: string) => {
    window.dispatchEvent(new Event("pagehide")); // writes a pending change now
    const raw = localStorage.getItem(LKEY_NEW(user, tenant, "split"));
    return raw ? filesOf(JSON.parse(raw) as Layout) : null;
  };
  const forward = (): Promise<void> =>
    new Promise((resolve) => {
      window.addEventListener("popstate", () => setTimeout(resolve, 0), { once: true });
      history.forward();
    });
  let unwire: () => void;

  beforeEach(() => {
    sessionStorage.clear();
    localStorage.clear();
    setTenant("acme");
    setUser("first");
    store().loadMode("acme", "split");
    unwire = wireLayoutHistory();
    return () => {
      unwire();
      setUser("");
      setTenant("");
      useLayoutStore.setState({ owner: null });
    };
  });

  for (const [who, user, tenant] of [
    ["user", "second", "acme"],
    ["tenant", "first", "other"],
  ] as const) {
    it(`keeps the layout, and what is stored, on Back to an entry of the previous ${who}`, async () => {
      open("a.txt");
      open("b.txt");
      setUser(user);
      setTenant(tenant);
      store().loadMode(tenant, "split");
      open("mine.txt");
      await back(); // the entry the load took over
      expect(files()).toEqual([]);
      await back(); // a.txt, the previous owner's
      expect(files()).toEqual([]);
      expect(stored(user, tenant)).toEqual([]);
      expect(stored("first", "acme")).toEqual(["b.txt"]);
    });
  }

  it("takes the other owner's entry over, so a later Back undoes what was opened from there", async () => {
    open("a.txt");
    open("b.txt");
    setUser("second");
    store().loadMode("acme", "split");
    await back();
    openModal(); // its guard entry stands when the pick below is pushed, so nothing restamps the one under it
    open("one.txt");
    await back();
    await back();
    expect(files()).toEqual([]);
  });

  it("restores nothing while the layout on screen is still the previous user's", async () => {
    open("a.txt");
    open("b.txt");
    setUser("second"); // the load waits for an unsaved editor
    await back();
    expect(files()).toEqual(["b.txt"]);
    // Nor an entry of the newcomer's own: it would go on screen as the previous user's.
    expect(restorableLayout({ ...layoutEntry(), owner: { user: "second", tenant: "acme" } })).toBeNull();
  });

  it("undoes what was opened while the previous user's layout stays on screen, and stores none of it", async () => {
    open("a.txt");
    setUser("second"); // and the reload's confirmation is cancelled
    open("one.txt");
    open("two.txt");
    await back();
    expect(files()).toEqual(["one.txt"]);
    await forward();
    expect(files()).toEqual(["two.txt"]);
    await back();
    await back();
    expect(files()).toEqual(["a.txt"]);
    expect(stored("second", "acme")).toBeNull();
    expect(stored("first", "acme")).toEqual(["a.txt"]);
    store().loadMode("acme", "split");
    await forward(); // one.txt, made from the previous user's layout
    expect(files()).toEqual([]);
  });

  it("restores the user's own entry, one pushed with the drawer flag included", async () => {
    open("a.txt");
    history.pushState({ ...layoutEntry(), drawer: true }, ""); // as App does when the drawer opens
    open("b.txt");
    await back();
    expect(files()).toEqual(["a.txt"]);
    expect((history.state as { drawer?: boolean }).drawer).toBe(true);
    await forward();
    expect(files()).toEqual(["b.txt"]);
  });

  it("does not restore an entry that does not say whose it is", async () => {
    open("older.txt");
    const older = { __af: true, layout: store().layout };
    open("a.txt");
    history.replaceState(older, "");
    history.pushState(layoutEntry(), "");
    await back();
    expect(files()).toEqual(["a.txt"]);
    expect((history.state as { owner?: unknown }).owner).toEqual({ user: "first", tenant: "acme" });
  });
});
