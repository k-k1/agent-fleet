// A pane-find hit scrolls its view with no input reaching it, so it has to say that it jumped
// (lib/jumpIntoView.ts).
import { afterEach, describe, expect, it, vi } from "vitest";
import { act, useRef } from "react";
import { createRoot, type Root } from "react-dom/client";
import { PaneFind } from "./PaneFind.tsx";
import { JUMP_EVENT } from "../../lib/jumpIntoView.ts";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let root: Root | null = null;
let host: HTMLElement | null = null;
const scrollIntoView = Element.prototype.scrollIntoView;
afterEach(() => {
  act(() => root?.unmount());
  host?.remove();
  root = null;
  host = null;
  vi.restoreAllMocks();
  Element.prototype.scrollIntoView = scrollIntoView;
});

function Pane() {
  const ref = useRef<HTMLDivElement>(null);
  return (
    <div ref={ref}>
      <div className="view">
        <p>text to find</p>
      </div>
      <PaneFind rootRef={ref} active enabled />
    </div>
  );
}

describe("PaneFind jump signal", () => {
  it("announces the jump to the view holding the hit, before it scrolls", () => {
    // jsdom has no layout: every element counts as visible.
    vi.spyOn(Element.prototype, "getClientRects").mockReturnValue([{}] as unknown as DOMRectList);
    const order: string[] = [];
    Element.prototype.scrollIntoView = () => void order.push("scroll");
    host = document.createElement("div");
    document.body.appendChild(host);
    root = createRoot(host);
    act(() => root!.render(<Pane />));
    host.querySelector(".view")!.addEventListener(JUMP_EVENT, () => order.push("jump"));
    act(() => {
      document.body.dispatchEvent(new KeyboardEvent("keydown", { key: "f", ctrlKey: true, bubbles: true }));
    });
    const input = host.querySelector<HTMLInputElement>(".pane-find input")!;
    act(() => {
      const set = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
      set.call(input, "find");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    expect(order).toEqual(["jump", "scroll"]);
  });
});
