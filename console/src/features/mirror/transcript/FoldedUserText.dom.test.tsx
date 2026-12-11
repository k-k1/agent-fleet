import { act } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, expect, it, vi } from "vitest";
import { FoldedUserText } from "./FoldedUserText.tsx";

afterEach(() => vi.restoreAllMocks());

it("folds long text, toggles it, and responds to width changes", () => {
  let height = 300;
  let resize = () => {};
  vi.stubGlobal("ResizeObserver", class {
    constructor(callback: () => void) { resize = callback; }
    observe() {}
    disconnect() {}
  });
  vi.spyOn(HTMLElement.prototype, "offsetHeight", "get").mockImplementation(function (this: HTMLElement) {
    return this.classList.contains("mt-user-text-limit") ? 200 : height;
  });
  const host = document.createElement("div");
  const root = createRoot(host);
  act(() => root.render(<FoldedUserText><p>Prompt</p></FoldedUserText>));
  const button = host.querySelector("button")!;
  expect(button.getAttribute("aria-expanded")).toBe("false");
  expect(host.querySelector(".mt-user-text-clipped")).not.toBeNull();
  act(() => button.click());
  expect(button.getAttribute("aria-expanded")).toBe("true");
  expect(host.querySelector(".mt-user-text-clipped")).toBeNull();
  act(() => button.click());
  height = 100;
  act(() => resize());
  expect(host.querySelector("button")).toBeNull();
  expect(host.querySelector(".mt-user-text-clipped")).toBeNull();
  act(() => root.unmount());
  vi.unstubAllGlobals();
});
