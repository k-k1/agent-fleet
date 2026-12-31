// The history behind useBackClose, on jsdom's own: each layer that is up has one entry, however the
// layers came and went, so a back press closes one of them and the press after the last leaves.
import { act, StrictMode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { useBackClose } from "./backClose.ts";

/** jsdom has no Navigation API. This stands for what backClose reads of it: which way a step went and
 *  whether anything lies ahead. Each entry made here is stamped with its index, and the listener is
 *  added before backClose adds its own, as the browser tells of the step before the popstate. */
const navigation = Object.assign(new EventTarget(), { currentEntry: { index: 0 }, canGoForward: false });
let last = 0;
const tell = (navigationType: string, from: number) =>
  void navigation.dispatchEvent(
    Object.assign(new Event("currententrychange"), { navigationType, from: { index: from } }),
  );
const pushEntry = history.pushState.bind(history);
history.pushState = (state, unused, url) => {
  const from = navigation.currentEntry.index;
  last = from + 1;
  navigation.currentEntry = { index: last };
  navigation.canGoForward = false;
  pushEntry({ ...state, index: last }, unused, url);
  tell("push", from);
};
const replaceEntry = history.replaceState.bind(history);
history.replaceState = (state, unused, url) => {
  replaceEntry({ ...state, index: navigation.currentEntry.index }, unused, url);
  tell("replace", navigation.currentEntry.index);
};
window.addEventListener("popstate", () => {
  const from = navigation.currentEntry.index;
  const index: number = history.state?.index ?? 0;
  navigation.currentEntry = { index };
  navigation.canGoForward = index < last;
  tell("traverse", from);
});
Object.assign(window, { navigation });
/** A listener added before backClose's that restamps the entry it lands on, as the layout history does. */
let restamps = false;
window.addEventListener("popstate", () => {
  if (restamps) history.replaceState(history.state, "");
});

let root: Root;
let up: string[] = [];
const Layer = ({ name }: { name: string }) => {
  useBackClose(() => {
    if (name === locked) return "hold";
    if (name === kept) return;
    up = up.filter((n) => n !== name);
    draw();
  });
  return null;
};
let strict = false;
let locked = "";
/** A layer that takes the press and stays, as one that asks before it closes does. */
let kept = "";
const draw = () => {
  const layers = up.map((n) => <Layer key={n} name={n} />);
  root.render(strict ? <StrictMode>{layers}</StrictMode> : layers);
};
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
/** Presses Forward; every entry the history then stood on, a layer's by its depth. */
const forward = async () => {
  const stood: unknown[] = [];
  const note = () => void stood.push(history.state.afModal ? history.state.depth : history.state.at);
  window.addEventListener("popstate", note);
  await act(async () => history.forward());
  await settle();
  window.removeEventListener("popstate", note);
  return stood;
};
async function withLength(length: number, run: () => Promise<void>) {
  Object.defineProperty(history, "length", { configurable: true, get: () => length });
  try {
    await run();
  } finally {
    delete (history as { length?: number }).length;
  }
}
const at = () => (history.state as { at?: string; afModal?: boolean } | null)?.at ?? "a layer";

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  history.pushState({ at: "before" }, "");
  history.pushState({ at: "work" }, "");
  root = createRoot(document.createElement("div"));
  strict = false;
  locked = "";
  kept = "";
  restamps = false;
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

it.each([
  [["a", "b", "c"], ["d", "e", "f"]],
  [["a", "b", "c"], ["a", "d"]],
  [["a", "b"], ["a", "c", "d", "e"]],
  [["a", "b"], ["c"]],
])("keeps one entry a layer when several change at once: %s to %s", async (before, after) => {
  await show(...before);
  await show(...after);
  await settle();
  expect(await pressAll()).toEqual([after.map((_, i) => after.slice(0, after.length - 1 - i)), "work"]);
});

it("keeps one entry a layer where effects run twice", async () => {
  strict = true;
  await show("a", "b");
  await settle();
  await show("a", "c", "d");
  await settle();
  await show("a", "c");
  await settle();
  expect(await pressAll()).toEqual([[["a"], []], "work"]);
});

/** What a press while a step back is under way comes to. Measured in Chromium: it counts from where that
 *  step is going, so it passes the entry a waiting layer gets in between. jsdom drops such a press, so
 *  here the step lands first and the press goes over that entry. */
const pressDuringStep = async (over: number) => {
  await settle();
  await act(async () => history.go(-1 - over));
  await settle();
};

it("takes a press during its own step back for the member's", async () => {
  await show("a", "b", "c");
  await show("a", "b");
  await pressDuringStep(0);
  expect(up).toEqual(["a"]);
  expect(await pressAll()).toEqual([[[]], "work"]);
});

it.each([
  [["a"], ["a", "c"]],
  [["a", "b"], ["a", "b", "c"]],
  [["a"], ["a", "c", "d"]],
  [["a", "b"], ["a", "b", "c", "d"]],
])("closes only the top layer on such a press while layers wait for their entries: %s to %s", async (left, then) => {
  await show(...left, "x");
  await show(...left);
  await show(...then);
  await pressDuringStep(then.length - left.length);
  expect(up).toEqual(then.slice(0, -1));
  expect(await pressAll()).toEqual([then.slice(1).map((_, i) => then.slice(0, then.length - 2 - i)), "work"]);
});

it("restores the entries below a layer that holds on such a press", async () => {
  await show("a", "x");
  await show("a");
  await show("a", "c");
  locked = "c";
  await pressDuringStep(1);
  expect(up).toEqual(["a", "c"]);
  await show("a");
  await settle();
  expect(await pressAll()).toEqual([[[]], "work"]);
});

it("restores them below a layer that took the entry of another before such a press landed", async () => {
  await show("a", "x");
  await show("a");
  await show("a", "c");
  await settle();
  await show("a", "d");
  await pressDuringStep(1);
  expect(up).toEqual(["a"]);
  expect(await pressAll()).toEqual([[[]], "work"]);
});

it("adds no entry where a held press lands right", async () => {
  await show("a", "b");
  const entries = history.length;
  locked = "b";
  await back();
  await back();
  expect([up, history.length - entries]).toEqual([["a", "b"], 0]);
  locked = "";
  expect(await pressAll()).toEqual([[["a"], []], "work"]);
});

describe("forward", () => {
  const layout = () => history.pushState({ at: "a new layout" }, "");

  it("closes nothing after a press closed the top layer, and steps back off its entry", async () => {
    await show("a", "b");
    await back();
    for (let i = 0; i < 2; i++) {
      expect(await forward()).toEqual([2, 1]);
      expect(up).toEqual(["a"]);
    }
    expect(await pressAll()).toEqual([[[]], "work"]);
  });

  it("steps back off only the last entry after every layer is gone", async () => {
    await show("a", "b");
    await pressAll();
    expect(await forward()).toEqual([1]);
    expect(await forward()).toEqual([2, 1]);
    expect(up).toEqual([]);
  });

  it("closes nothing after a layer closed by the UI", async () => {
    await show("a", "b");
    await show("a");
    await settle();
    expect(await forward()).toEqual([2, 1]);
    expect(up).toEqual(["a"]);
    expect(await pressAll()).toEqual([[[]], "work"]);
  });

  it("closes nothing on the way onto another's entry", async () => {
    await show("a", "b");
    layout();
    await back();
    expect(await forward()).toEqual(["a new layout"]);
    expect(up).toEqual(["a"]);
  });

  it("closes nothing where an earlier listener restamps the entry it lands on", async () => {
    await show("a", "b");
    layout();
    await back();
    restamps = true;
    expect(await forward()).toEqual(["a new layout"]);
    expect(up).toEqual(["a"]);
  });

  it("goes back one entry, to the one it left", async () => {
    await show("a");
    layout();
    await show("a", "b");
    await back();
    await back();
    expect(await forward()).toEqual(["a new layout"]);
    expect(await forward()).toEqual([2, "a new layout"]);
  });

  it("gets past the entry of a layer that is gone to what lies beyond", async () => {
    // A dialog that opens something and closes: its entry stays under the new layout's.
    await show("a");
    layout();
    await show();
    await back();
    await back();
    expect(at()).toBe("work");
    expect(await forward()).toEqual([1]);
    expect(await forward()).toEqual(["a new layout"]);
  });

  it("does not step back with a page of another origin beyond", async () => {
    await show("a", "b");
    await back();
    // Left for another site from here and came back: one entry more, which the API does not see.
    await withLength(history.length + 1, async () => {
      expect(await forward()).toEqual([2]);
      expect(up).toEqual(["a"]);
    });
  });

  it("does not step back in a history too full to grow", async () => {
    await withLength(50, async () => {
      await show("a");
      layout();
      await show();
      await back();
      await back();
      expect(await forward()).toEqual([1]);
      expect(await forward()).toEqual(["a new layout"]);
    });
  });

  it("does not put a held entry back", async () => {
    await show("a", "b");
    await back();
    locked = "a";
    const entries = history.length;
    expect(await forward()).toEqual([2, 1]);
    expect([up, history.length - entries]).toEqual([["a"], 0]);
  });

  it("stays on the entry of a layer that is still up", async () => {
    await show("a");
    kept = "a";
    await back();
    expect(await forward()).toEqual([1]);
    expect(up).toEqual(["a"]);
    kept = "";
  });

  // A step back stays a press however deep it lands.
  it("leaves a press onto an entry buried when its layer closed a press", async () => {
    await show("a", "b");
    layout();
    await show("a");
    await back();
    expect(up).toEqual([]);
  });

  it("leaves the press after two new layouts a press", async () => {
    await show("a", "b");
    layout();
    layout();
    await back();
    expect(up).toEqual(["a"]);
    await back();
    expect(up).toEqual([]);
  });
});

describe("another entry between those of two layers", () => {
  const layout = () => history.pushState({ at: "a new layout" }, "");

  it.each([0, 2])("is not taken for a missing one, also after %i held presses", async (holds) => {
    await show("a");
    layout();
    await show("a", "b");
    locked = "b";
    for (let i = 0; i < holds; i++) await back();
    locked = "";
    await back();
    expect([up, at()]).toEqual([["a"], "a new layout"]);
    await back();
    expect(up).toEqual([]);
    await back();
    expect(at()).toBe("work");
  });

  it("bounds what a press during a step back restores", async () => {
    await show("a");
    layout();
    await show("a", "b", "x");
    await show("a", "b");
    await show("a", "b", "c");
    await pressDuringStep(1);
    expect(up).toEqual(["a", "b"]);
    await back();
    expect([up, at()]).toEqual([["a"], "a new layout"]);
    await back();
    expect(up).toEqual([]);
    await back();
    expect(at()).toBe("work");
  });
});
