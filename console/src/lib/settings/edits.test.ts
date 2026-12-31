import { describe, expect, it } from "vitest";
import { prefsChanges, sameJSON, withChanges, type PrefsCopy } from "./edits.ts";

describe("prefsChanges", () => {
  it("names the entry of a map, and the key otherwise", () => {
    expect(
      prefsChanges({ m: { a: 1, b: { x: 1 }, c: 3 }, l: [1], s: "x", gone: 1 }, { m: { a: 1, b: { x: 2 }, d: 4 }, l: [2], s: { y: 1 }, n: {} }, ["gone", "never"]),
    ).toEqual([
      { path: ["m", "b"], was: { x: 1 }, now: { x: 2 } },
      { path: ["m", "c"], was: 3 },
      { path: ["m", "d"], now: 4 },
      { path: ["l"], was: [1], now: [2] },
      { path: ["s"], was: "x", now: { y: 1 } },
      { path: ["n"], now: {} },
      { path: ["gone"], was: 1 },
    ]);
  });

  it("reads a stored null as nothing, and the order of names as no difference", () => {
    expect(prefsChanges({ a: null, m: { x: 1, y: { p: 1, q: 2 } } }, { a: 1, m: { y: { q: 2, p: 1 }, x: 1 } })).toEqual([{ path: ["a"], now: 1 }]);
  });

  it("falls back to whole keys over the number of changes the Agent takes", () => {
    const many = Object.fromEntries(Array.from({ length: 600 }, (_, i) => [`k${i}`, i]));
    expect(prefsChanges({ m: {}, s: 1 }, { m: many, s: 2 })).toEqual([
      { path: ["m"], was: {}, now: many },
      { path: ["s"], was: 1, now: 2 },
    ]);
  });

  it("makes the wanted copy out of any other", () => {
    // A small fixed generator: the same cases on every run.
    let seed = 7;
    const rnd = (n: number) => (seed = (seed * 1103515245 + 12345) % 2147483648) % n;
    const value = (depth: number): unknown => {
      const kind = rnd(depth ? 6 : 4);
      if (kind === 5) return [value(0), value(0)];
      if (kind === 4) return copy(depth - 1);
      return kind === 3 ? null : rnd(3);
    };
    const copy = (depth: number): PrefsCopy => Object.fromEntries(["a", "b", "c", "constructor", ""].filter(() => rnd(2)).map((k) => [k, value(depth)]));
    const noNulls = (o: PrefsCopy, depth = 1): PrefsCopy =>
      Object.fromEntries(Object.entries(o).filter(([, v]) => v !== null).map(([k, v]) => [k, depth && v && typeof v === "object" && !Array.isArray(v) ? noNulls(v as PrefsCopy, depth - 1) : v]));
    for (let i = 0; i < 2_000; i++) {
      const from = copy(2);
      const want = copy(2);
      const got = withChanges(from, prefsChanges(from, want, Object.keys(from).filter((k) => !(k in want) || !Object.hasOwn(want, k))));
      expect(sameJSON(noNulls(got), noNulls(want)), JSON.stringify({ from, want, got })).toBe(true);
    }
  });
});
