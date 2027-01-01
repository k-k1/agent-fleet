// The order of the reads behind one entry of the list of connections: whichever ends last, an old answer never
// passes for a confirmed one, and what another tenant began never touches this one's.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { useAnswer, type Answer } from "./useAnswer.ts";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
type List = string[];
let root: Root;
let now: Answer<List>;
/** The shared reads, in the order they were asked for. */
let asked: { who: string; end: (v: List | null) => void }[];
const readOf: Record<string, () => Promise<List | null>> = {};
function Probe({ who, on }: { who: string; on: boolean }) {
  readOf[who] ??= () => new Promise((end) => asked.push({ who, end }));
  now = useAnswer<List>(on, who, readOf[who]);
  return null;
}
const show = (who = "a", on = true) => act(async () => root.render(<Probe who={who} on={on} />));
const end = (i: number, v: List | null) => act(async () => asked[i].end(v));
const does = (f: () => void) => act(async () => f());
const state = () => [now.value, now.phase, now.doubt];

beforeEach(() => {
  vi.useFakeTimers();
  asked = [];
  root = createRoot(document.createElement("div"));
});
afterEach(() => {
  act(() => root.unmount());
  vi.useRealTimers();
});

describe("useAnswer", () => {
  it("is not confirmed by a success that began before the newest failure", async () => {
    await show();
    await end(0, []);
    const old = now.begin();
    const late = now.begin();
    await does(late.failed);
    expect(state()).toEqual([[], "ok", "failed"]);
    await does(() => old.ok([]));
    expect(state()).toEqual([[], "ok", "failed"]);
    await does(() => now.begin().ok(["x"]));
    expect(state()).toEqual([["x"], "ok", null]);
  });

  it("does not fail by a read older than what succeeded", async () => {
    await show();
    await end(0, []);
    const old = now.begin();
    await does(() => now.begin().ok(["x"]));
    await does(old.failed);
    expect(state()).toEqual([["x"], "ok", null]);
  });

  it("takes the next try of the shared read for a read of its own", async () => {
    await show();
    const page = now.begin();
    await does(page.failed);
    await end(0, null);
    await act(async () => void (await vi.advanceTimersByTimeAsync(1200)));
    await end(1, ["x"]);
    expect(state()).toEqual([["x"], "ok", null]);
  });

  it.each([
    ["a change", (a: Answer<List>) => a.begin(true).failed()],
    ["a value", (a: Answer<List>) => a.set(["of a"])],
  ])("leaves the read of a tenant alone when a page of the one before it ends %s", async (_what, ends) => {
    await show("a");
    await end(0, []);
    const before = now;
    await show("b");
    expect(asked[1].who).toBe("b");
    await does(() => ends(before));
    expect(state()).toEqual([null, "checking", null]);
    await end(1, ["of b"]);
    expect(state()).toEqual([["of b"], "ok", null]);
  });

  it("confirms nothing with an answer asked for before the scope was entered again", async () => {
    await show();
    await end(0, []);
    const old = now.begin();
    await show("a", false);
    await show();
    await does(() => old.ok([]));
    expect(state()).toEqual([[], "ok", "checking"]);
    await end(1, ["x"]);
    expect(state()).toEqual([["x"], "ok", null]);
  });
});
