// A layout is stored for the user and tenant it was loaded for, whoever is current when the write
// runs: the user can change while a write is pending, or while the layout on screen waits for an
// unsaved editor to be confirmed.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { setTenant, setUser } from "../core/api/client.ts";
import { LKEY_NEW } from "./migrate.ts";
import { allPanes } from "./ops.ts";
import { useLayoutStore } from "./store.ts";
import type { Layout, OpenTarget } from "./types.ts";

const file = (filePath: string): OpenTarget => ({ content: { kind: "file", filePath } }) as OpenTarget;
const store = () => useLayoutStore.getState();
const files = (l: Layout) => allPanes(l).flatMap((p) => (p.content.kind === "file" ? [p.content.filePath] : []));
const stored = (user: string, tenant = "acme") =>
  [sessionStorage, localStorage].map((s) => {
    const raw = s.getItem(LKEY_NEW(user, tenant, "split"));
    return raw ? files(JSON.parse(raw) as Layout) : null;
  });
const both = (v: string[] | null) => [v, v];

beforeEach(() => {
  vi.useFakeTimers();
  sessionStorage.clear();
  localStorage.clear();
  setTenant("acme");
  setUser("first");
  store().loadMode("acme", "split");
});
afterEach(() => {
  vi.runAllTimers();
  vi.useRealTimers();
  setUser("");
  setTenant("");
});

describe("whose layout is stored", () => {
  for (const [who, change, user, tenant] of [
    ["user", () => setUser("second"), "second", "acme"],
    ["tenant", () => setTenant("other"), "first", "other"],
  ] as const) {
    it(`keeps a pending write with its owner when the ${who} changes`, () => {
      store().openTarget(file("a.txt"));
      change();
      vi.runAllTimers();
      expect(stored("first", "acme")).toEqual(both(["a.txt"]));
      expect(stored(user, tenant)).toEqual(both(null));
    });

    it(`stores nothing of a layout still on screen after the ${who} changed`, () => {
      store().openTarget(file("a.txt"));
      change();
      store().openTarget(file("b.txt"));
      vi.runAllTimers();
      expect(files(store().layout)).toEqual(["b.txt"]);
      expect(stored("first", "acme")).toEqual(both(["a.txt"]));
      expect(stored(user, tenant)).toEqual(both(null));
    });
  }

  it("writes a pending change before another layout is loaded, and stores again for the new user", () => {
    store().openTarget(file("a.txt"));
    setUser("second");
    store().loadMode("acme", "split");
    expect(stored("first")).toEqual(both(["a.txt"]));
    expect(files(store().layout)).toEqual([]);
    store().openTarget(file("b.txt"));
    vi.runAllTimers();
    expect(stored("second")).toEqual(both(["b.txt"]));
    expect(stored("first")).toEqual(both(["a.txt"]));
  });

  it("writes a pending change when the page goes away", () => {
    store().openTarget(file("a.txt"));
    window.dispatchEvent(new Event("pagehide"));
    expect(stored("first")).toEqual(both(["a.txt"]));
  });

  it("stores a pop-out's seed for the user it is seeded under", () => {
    setUser("second");
    store().initSinglePane({ kind: "file", filePath: "popped.txt" }, null, null, "split");
    store().openTarget(file("next.txt"));
    vi.runAllTimers();
    expect(stored("second")).toEqual(both(["next.txt"]));
  });
});
