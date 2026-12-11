import { act } from "react";
import { createRoot } from "react-dom/client";
import { renderToStaticMarkup } from "react-dom/server";
import { afterEach, expect, it, vi } from "vitest";
import { FoldedUserText } from "./FoldedUserText.tsx";

afterEach(() => { vi.restoreAllMocks(); vi.unstubAllGlobals(); });

it("bounds the first render before the Markdown body can be measured", () => {
  const initial = renderToStaticMarkup(<FoldedUserText><p>Prompt</p></FoldedUserText>);
  expect(initial).toContain("mt-user-text-clipped");
  expect(initial).not.toContain("mt-user-text-fade");
});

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
  expect(host.querySelector(".mt-user-text-fade")).not.toBeNull();
  act(() => button.click());
  expect(button.getAttribute("aria-expanded")).toBe("true");
  expect(host.querySelector(".mt-user-text-clipped")).toBeNull();
  act(() => button.click());
  height = 100;
  act(() => resize());
  expect(host.querySelector("button")).toBeNull();
  expect(host.querySelector(".mt-user-text-clipped")).toBeNull();
  act(() => root.unmount());
});

it("keeps short text open and disconnects the observer on unmount", () => {
  const disconnect = vi.fn();
  vi.stubGlobal("ResizeObserver", class { observe() {} disconnect = disconnect; });
  vi.spyOn(HTMLElement.prototype, "offsetHeight", "get").mockImplementation(function (this: HTMLElement) {
    return this.classList.contains("mt-user-text-limit") ? 200 : 100;
  });
  const host = document.createElement("div");
  const root = createRoot(host);
  act(() => root.render(<FoldedUserText><p>Short</p></FoldedUserText>));
  expect(host.querySelector("button")).toBeNull();
  expect(host.querySelector(".mt-user-text-clipped")).toBeNull();
  act(() => root.unmount());
  expect(disconnect).toHaveBeenCalledOnce();
});

it("opens clipped text when a keyboard user focuses a link", () => {
  vi.spyOn(HTMLElement.prototype, "offsetHeight", "get").mockImplementation(function (this: HTMLElement) {
    return this.classList.contains("mt-user-text-limit") ? 200 : 300;
  });
  const host = document.createElement("div");
  document.body.append(host);
  const root = createRoot(host);
  act(() => root.render(<FoldedUserText><a href="#target">Link</a></FoldedUserText>));
  expect(host.querySelector(".mt-user-text-clipped")).not.toBeNull();
  act(() => host.querySelector("a")!.focus());
  expect(host.querySelector(".mt-user-text-clipped")).toBeNull();
  expect(host.querySelector("button")!.getAttribute("aria-expanded")).toBe("true");
  act(() => root.unmount());
  host.remove();
});
