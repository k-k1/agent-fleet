import { describe, expect, it, vi } from "vitest";
import { composerKeys } from "./composerInput.ts";

/** A keydown through composerKeys; `taken` says which earlier handler claims the key. */
function press(init: Record<string, unknown> = {}, taken: { skill?: boolean; suggest?: boolean } = {}) {
  const preventDefault = vi.fn();
  const { onKeyDown } = composerKeys({
    st: { draft: "ああ", histIdx: null, inputRef: { current: null } },
    history: [],
    modSend: false,
    send: vi.fn(),
    queue: vi.fn(),
    histSearch: { handleKeyDown: () => false },
    skillPicker: { handleKeyDown: () => !!taken.skill },
    suggest: { handleKeyDown: () => !!taken.suggest },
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
  return preventDefault;
}

describe("composerKeys: an unused Tab", () => {
  it("stays in the input", () => {
    expect(press()).toHaveBeenCalledOnce();
  });

  it("leaves Shift+Tab, modified Tabs and IME composition to the browser", () => {
    for (const init of [
      { shiftKey: true },
      { ctrlKey: true },
      { metaKey: true },
      { altKey: true },
      { nativeEvent: { isComposing: true } },
    ]) {
      expect(press(init)).not.toHaveBeenCalled();
    }
  });

  it("does not add to a Tab the picker or the suggestions already handled", () => {
    expect(press({}, { skill: true })).not.toHaveBeenCalled();
    expect(press({}, { suggest: true })).not.toHaveBeenCalled();
  });
});
