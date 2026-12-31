// The history behind useBackClose, on jsdom's own: each layer that is up has one entry, however the
// layers came and went, so a back press closes one of them and the press after the last leaves.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it } from "vitest";
import { useBackClose } from "./backClose.ts";

let root: Root;
let up: string[] = [];
const Layer = ({ name }: { name: string }) => {
  useBackClose(() => {
    up = up.filter((n) => n !== name);
    draw();
  });
  return null;
};
const draw = () => root.render(up.map((n) => <Layer key={n} name={n} />));
/** jsdom answers a step in the history a task or two later. Several short waits, not one long:
 *  the step is a chain of timers, and on a busy host they are all due at once. */
const settle = () =>
  act(async () => {
    for (let i = 0; i < 5; i++) await new Promise((r) => setTimeout(r, 4));
  });
const show = async (...names: string[]) => {
  up = names;
  await act(async () => draw());
};
const back = async () => {
  await act(async () => history.back());
  await settle();
};
const at = () => (history.state as { at?: string; afModal?: boolean } | null)?.at ?? "a layer";

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  history.pushState({ at: "before" }, "");
  history.pushState({ at: "work" }, "");
  root = createRoot(document.createElement("div"));
});
afterEach(async () => {
  await show();
  await settle();
  act(() => root.unmount());
});

/** Presses back until no layer is left; where the history stands then. */
async function pressAll() {
  const seen: string[][] = [];
  while (up.length) {
    await back();
    seen.push(up);
  }
  return [seen, at()];
}

it("closes one layer a press", async () => {
  await show("a", "b");
  expect(await pressAll()).toEqual([[["a"], []], "work"]);
});

it("gives a layer that replaces another its entry", async () => {
  await show("a", "b");
  const entries = history.length;
  let steps = 0;
  const count = () => void steps++;
  window.addEventListener("popstate", count);
  await show("a", "c");
  await settle();
  window.removeEventListener("popstate", count);
  expect([history.length - entries, steps]).toEqual([0, 0]);
  expect(await pressAll()).toEqual([[["a"], []], "work"]);
});

it("gives a layer that comes while the entry of another goes its own", async () => {
  await show("a", "b");
  await show("a");
  await show("a", "c", "d");
  await settle();
  expect(await pressAll()).toEqual([[["a", "c"], ["a"], []], "work"]);
});

it("leaves no entry of layers that close together", async () => {
  await show("a", "b", "c");
  await show();
  await settle();
  expect(at()).toBe("work");
});

it("leaves none of a layer that was gone before it had one", async () => {
  await show("a", "b");
  await show("a");
  await show("a", "c");
  await show("a");
  await settle();
  expect(await pressAll()).toEqual([[[]], "work"]);
});

it("does not step back over an entry that is not a layer's", async () => {
  await show("a");
  history.pushState({ at: "a new layout" }, "");
  await show("b");
  await settle();
  await back();
  expect([up, at()]).toEqual([[], "a new layout"]);
});
