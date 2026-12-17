import { describe, expect, it, vi } from "vitest";
import { composerKeys } from "./composerInput.ts";

type Claim = "history" | "skill" | "suggest";

/** A keydown through composerKeys; `taken` lists the earlier handlers that would claim the key. */
function press(init: Record<string, unknown> = {}, taken: Claim[] = [], draft = "ああ") {
  const preventDefault = vi.fn();
  const asked: Claim[] = [];
  const handler = (name: Claim) => ({
    handleKeyDown: () => {
      asked.push(name);
      return taken.includes(name);
    },
  });
  const { onKeyDown } = composerKeys({
    st: { draft, histIdx: null, inputRef: { current: null } },
    history: [],
    modSend: false,
    send: vi.fn(),
    queue: vi.fn(),
    histSearch: handler("history"),
    skillPicker: handler("skill"),
    suggest: handler("suggest"),
    scroll: { bodyRef: { current: null } },
  } as unknown as Parameters<typeof composerKeys>[0]);
  onKeyDown({
    key: "Tab",
    shiftKey: false,
    ctrlKey: false,
    metaKey: false,
    altKey: false,
    nativeEvent: { isComposing: false },
    preventDefault,
    ...init,
  } as never);
  return { preventDefault, asked };
}

describe("composerKeys: an unused Tab", () => {
  it("stays in the input while there is text", () => {
    expect(press().preventDefault).toHaveBeenCalledOnce();
  });

  it("is left to the browser with an empty input", () => {
    expect(press({}, [], "").preventDefault).not.toHaveBeenCalled();
  });

  it("leaves Shift+Tab, modified Tabs and IME composition to the browser", () => {
    for (const init of [
      { shiftKey: true },
      { ctrlKey: true },
      { metaKey: true },
      { altKey: true },
      { nativeEvent: { isComposing: true } },
    ]) {
      expect(press(init).preventDefault).not.toHaveBeenCalled();
    }
  });

  it("offers it to the history search, the picker and the suggestions first, in that order", () => {
    expect(press().asked).toEqual(["history", "skill", "suggest"]);
    const claimed = press({}, ["skill", "suggest"]);
    expect(claimed.asked).toEqual(["history", "skill"]);
    expect(claimed.preventDefault).not.toHaveBeenCalled();
    expect(press({}, ["suggest"]).preventDefault).not.toHaveBeenCalled();
    expect(press({}, ["history", "skill"]).asked).toEqual(["history"]);
  });
});
