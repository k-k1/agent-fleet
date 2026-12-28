import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, useRef } from "react";
import { createRoot, type Root } from "react-dom/client";
import { useCloseOnAnchorScroll, useRowAnchor } from "./useCloseOnAnchorScroll.ts";

const onClose = vi.fn();
let root: Root;
let host: HTMLDivElement;
let elsewhere: HTMLDivElement;

function Menu({ open }: { open: boolean }) {
  const anchor = useRef<HTMLButtonElement>(null);
  useCloseOnAnchorScroll(anchor, open, onClose);
  return <button ref={anchor}>anchor</button>;
}

const render = (open: boolean) => act(async () => root.render(<Menu open={open} />));
const scroll = (from: EventTarget) => act(async () => {
  from.dispatchEvent(new Event("scroll"));
});
const moveAnchor = (top: number, left = 0) =>
  vi.spyOn(host.querySelector("button")!, "getBoundingClientRect").mockReturnValue({ top, left } as DOMRect);

beforeEach(() => {
  onClose.mockClear();
  host = document.createElement("div");
  elsewhere = document.createElement("div");
  document.body.append(host, elsewhere);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  elsewhere.remove();
});

describe("useCloseOnAnchorScroll", () => {
  it.each([["an inner container", () => host], ["the page", () => document]])("closes when a scroll of %s moves the anchor", async (_, from) => {
    await render(true);
    moveAnchor(-40);
    await scroll(from());
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("closes on a sideways move too", async () => {
    await render(true);
    moveAnchor(0, 25);
    await scroll(host);
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("stays open while the anchor does not move, as under a sticky heading", async () => {
    await render(true);
    await scroll(host);
    expect(onClose).not.toHaveBeenCalled();
  });

  it("ignores a scroll that is not of an ancestor of the anchor", async () => {
    await render(true);
    moveAnchor(-40);
    await scroll(elsewhere);
    expect(onClose).not.toHaveBeenCalled();
  });

  it("measures from where the anchor was at the last render", async () => {
    await render(true);
    moveAnchor(-40);
    await render(true);
    await scroll(host);
    expect(onClose).not.toHaveBeenCalled();
  });

  it("does nothing while no menu is open", async () => {
    await render(false);
    moveAnchor(-40);
    await scroll(host);
    expect(onClose).not.toHaveBeenCalled();
  });
});

describe("useRowAnchor", () => {
  function List({ group, value }: { group: string; value: string | undefined }) {
    const ref = useRef<HTMLDivElement>(null);
    const anchor = useRowAnchor(ref, "data-row", value);
    useCloseOnAnchorScroll(anchor, value !== undefined, onClose);
    // A new key remounts the row, as a poll that moves it to another group does.
    return (
      <div ref={ref}>
        <p key={group} data-row="other">other</p>
        <p key={group + "-row"} data-row={'a"]b'}>row</p>
      </div>
    );
  }
  const row = () => host.querySelectorAll("p")[1];
  const show = (group: string, value: string | undefined) => act(async () => root.render(<List group={group} value={value} />));

  it("follows the row across a remount, whatever characters its value holds", async () => {
    await show("running", 'a"]b');
    await show("ended", 'a"]b');
    vi.spyOn(row(), "getBoundingClientRect").mockReturnValue({ top: -40, left: 0 } as DOMRect);
    await scroll(host);
    expect(onClose).toHaveBeenCalledTimes(1);
  });
});
