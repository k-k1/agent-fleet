import { describe, it, expect, afterEach, beforeEach } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { chosenInSight, fakeRailLayout, railLayout } from "../../../test/fakeRailLayout.ts";
import { useRevealActiveRailItem } from "./useRevealActiveRailItem.ts";

const ITEMS = 20;

function Rail({ chosen, loading }: { chosen: number; loading?: boolean }) {
  const ref = useRevealActiveRailItem();
  if (loading) return <p>loading</p>;
  return (
    <nav className="settings-rail" ref={ref}>
      {Array.from({ length: ITEMS }, (_, i) => (
        <button key={i} type="button" className={"settings-rail-item" + (i === chosen ? " settings-rail-item--active" : "")}>
          {i}
        </button>
      ))}
    </nav>
  );
}

let root: Root | null = null;
let host: HTMLDivElement | null = null;
let restore = () => {};
let resize = () => {};
const realObserver = globalThis.ResizeObserver;

const render = (chosen: number, loading?: boolean) => act(async () => root!.render(<Rail chosen={chosen} loading={loading} />));
const rail = () => document.querySelector<HTMLElement>(".settings-rail")!;
const memberScrolls = (to: number) =>
  act(async () => {
    rail().scrollTop = to;
    rail().dispatchEvent(new Event("scroll"));
  });

beforeEach(() => {
  restore = fakeRailLayout();
  resize = () => {};
  globalThis.ResizeObserver = class {
    constructor(cb: () => void) {
      resize = () => cb();
    }
    observe() {}
    unobserve() {}
    disconnect() {}
  } as unknown as typeof ResizeObserver;
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root?.unmount());
  host?.remove();
  root = host = null;
  globalThis.ResizeObserver = realObserver;
  restore();
});

describe("useRevealActiveRailItem", () => {
  it("scrolls to the chosen item, also when the rail mounts later", async () => {
    await render(15, true);
    await render(15);
    expect(chosenInSight()).toBe(true);
    await render(0);
    expect(chosenInSight()).toBe(true);
  });

  it("follows the item when what arrives above it pushes it out", async () => {
    await render(15);
    railLayout.pushed = 200;
    expect(chosenInSight()).toBe(false);
    await render(15);
    expect(chosenInSight()).toBe(true);
  });

  it("follows the item when a resize pushes it out, with no commit", async () => {
    await render(15);
    railLayout.height = 40;
    expect(chosenInSight()).toBe(false);
    await act(async () => resize());
    expect(chosenInSight()).toBe(true);
  });

  it("leaves the rail where the member scrolled it", async () => {
    await render(15);
    await memberScrolls(0);
    railLayout.pushed = 20;
    await render(15);
    await act(async () => resize());
    expect(rail().scrollTop).toBe(0);
    // A new choice is scrolled to again.
    await render(19);
    expect(chosenInSight()).toBe(true);
  });

  it("follows again once the member scrolls back to the item", async () => {
    await render(15);
    await memberScrolls(0);
    await memberScrolls(220);
    railLayout.pushed = 200;
    await render(15);
    expect(chosenInSight()).toBe(true);
  });

  it("reveals a choice made while the phone rail was hidden", async () => {
    await render(0);
    railLayout.hidden = true;
    await render(15);
    railLayout.hidden = false;
    await render(15);
    expect(chosenInSight()).toBe(true);
  });
});
