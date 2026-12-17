// A locked dialog keeps the keyboard: focus waits on the panel with the contents inert, and Tab /
// Enter never reach the dialog or page behind it. jsdom implements neither `inert` nor native Tab
// movement, so these assert the trap's own decisions: where focus is, and which keys it takes.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

// jsdom defines ontouchstart, which reads as a touch device and skips the desktop focus handling.
vi.mock("../lib/device.ts", async (orig) => ({ ...(await orig<object>()), coarsePointer: () => false }));

import { act, useState, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { ConfirmDialog } from "./ConfirmDialog.tsx";
import { Modal } from "./Modal.tsx";

let host: HTMLDivElement;
let root: Root;
beforeEach(() => {
  // jsdom has no layout, so offsetParent is always null and the trap would see no control at all.
  vi.spyOn(HTMLElement.prototype, "offsetParent", "get").mockImplementation(function (this: HTMLElement) {
    return this.parentElement;
  });
  host = document.createElement("div");
  host.id = "root";
  document.body.appendChild(host);
  root = createRoot(host);
});
afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  vi.restoreAllMocks();
});

const render = (node: ReactNode) => act(async () => root.render(node));
const byId = (id: string) => document.getElementById(id) as HTMLElement;
const panelOf = (id: string) => byId(id).closest<HTMLElement>('[role="dialog"]')!;
const focus = (el: HTMLElement) => act(async () => el.focus());
/** Returns true when the key was taken (preventDefault). */
function press(key: string, on: Element = document.activeElement ?? document.body, shiftKey = false): boolean {
  const e = new KeyboardEvent("keydown", { key, shiftKey, bubbles: true, cancelable: true });
  act(() => void on.dispatchEvent(e));
  return e.defaultPrevented;
}

const page = (
  <>
    <button id="page">page</button>
    <div className="ui-toasts">
      <button id="toast">toast</button>
    </div>
    <div role="dialog">
      <button id="popover">popover</button>
    </div>
  </>
);

function Single({ open = true, locked }: { open?: boolean; locked: boolean }) {
  return (
    <>
      {page}
      {open && (
        <Modal title="t" lockClose={locked} backClose={false}>
          <div className="ui-modal-body">
            <input id="a" />
            <button id="b" disabled={locked}>
              b
            </button>
          </div>
        </Modal>
      )}
    </>
  );
}

/** A dialog over another one, both opened from the page. */
function Stack({ lower, upper, locked }: { lower: boolean; upper: boolean; locked: boolean }) {
  return (
    <>
      {page}
      {lower && (
        <Modal title="lower" backClose={false}>
          <div className="ui-modal-body">
            <button id="under">under</button>
          </div>
        </Modal>
      )}
      {upper && (
        <Modal title="upper" lockClose={locked} backClose={false}>
          <div className="ui-modal-body">
            <button id="over">over</button>
          </div>
        </Modal>
      )}
    </>
  );
}

describe("a locked Modal keeps the keyboard", () => {
  it("parks focus on the panel, disables the contents and holds Tab", async () => {
    await render(<Single locked={false} />);
    await focus(byId("b"));
    await render(<Single locked />);
    const panel = panelOf("a");
    expect(document.activeElement).toBe(panel);
    expect(panel.hasAttribute("inert")).toBe(false);
    expect(byId("a").closest("[inert]")).not.toBeNull();
    expect(press("Tab")).toBe(true);
    expect(press("Tab", panel, true)).toBe(true);
    expect(document.activeElement).toBe(panel);
  });

  it("goes back to the control it came from when the request settles", async () => {
    await render(<Single locked={false} />);
    await focus(byId("b"));
    await render(<Single locked />);
    await render(<Single locked={false} />);
    expect(byId("a").closest("[inert]")).toBeNull();
    expect(document.activeElement).toBe(byId("b"));
  });

  it("starts on the panel when opened locked, then gives the first control its initial focus", async () => {
    await render(<Single locked />);
    expect(document.activeElement).toBe(panelOf("a"));
    await render(<Single locked={false} />);
    // The header's close button is the first control.
    expect(document.activeElement).toBe(panelOf("a").querySelector(".ui-modal-head button"));
  });

  it("wraps Shift+Tab from the panel to the last control instead of leaving backwards", async () => {
    await render(<Single locked={false} />);
    await focus(panelOf("a"));
    expect(press("Tab", panelOf("a"), true)).toBe(true);
    expect(document.activeElement).toBe(byId("b"));
  });

  it("brings Tab back from <body> and from the page", async () => {
    await render(<Single locked />);
    await act(async () => (document.activeElement as HTMLElement).blur());
    expect(press("Tab", document.body)).toBe(true);
    expect(document.activeElement).toBe(panelOf("a"));
    await focus(byId("page"));
    expect(press("Enter")).toBe(true);
    expect(document.activeElement).toBe(panelOf("a"));
  });

  it("leaves the keys of toasts and overlays above it alone", async () => {
    await render(<Single locked />);
    for (const id of ["toast", "popover"]) {
      await focus(byId(id));
      expect(press("Enter")).toBe(false);
      expect(press("Tab")).toBe(false);
      expect(document.activeElement).toBe(byId(id));
    }
  });
});

describe("a locked dialog stacked on another", () => {
  async function openStack() {
    await render(<Stack lower={false} upper={false} locked={false} />);
    await focus(byId("page"));
    await render(<Stack lower upper={false} locked={false} />);
    await focus(byId("under"));
    await render(<Stack lower upper locked={false} />);
    await render(<Stack lower upper locked />);
  }

  it("takes Tab, Enter and Space aimed at the dialog underneath", async () => {
    await openStack();
    const seen = vi.fn();
    byId("under").addEventListener("keydown", seen);
    for (const key of ["Tab", "Enter", " "]) {
      await focus(byId("under"));
      expect(press(key)).toBe(true);
      expect(document.activeElement).toBe(panelOf("over"));
    }
    expect(seen).not.toHaveBeenCalled();
  });

  it("keeps focus when the dialog underneath closes first, and still returns it to the page", async () => {
    await openStack();
    await render(<Stack lower={false} upper locked />);
    expect(document.activeElement).toBe(panelOf("over"));
    await render(<Stack lower={false} upper={false} locked={false} />);
    expect(document.activeElement).toBe(byId("page"));
  });

  it("does not move off the upper dialog's control when the lower one closes", async () => {
    await openStack();
    await render(<Stack lower upper locked={false} />);
    await focus(byId("over"));
    await render(<Stack lower={false} upper locked={false} />);
    expect(document.activeElement).toBe(byId("over"));
  });

  it("returns to the page when both close in one commit", async () => {
    await openStack();
    await render(<Stack lower={false} upper={false} locked={false} />);
    expect(document.activeElement).toBe(byId("page"));
  });

  it("stays in the dialog underneath when the closed dialog's opener is disabled", async () => {
    function Disabled({ upper }: { upper: boolean }) {
      const [used, setUsed] = useState(false);
      return (
        <>
          <Modal title="lower" backClose={false}>
            <div className="ui-modal-body">
              <button id="under" disabled={used} onClick={() => setUsed(true)}>
                under
              </button>
            </div>
          </Modal>
          {upper && (
            <Modal title="upper" backClose={false}>
              <div className="ui-modal-body">
                <button id="over">over</button>
              </div>
            </Modal>
          )}
        </>
      );
    }
    await render(<Disabled upper={false} />);
    await focus(byId("under"));
    await render(<Disabled upper />);
    await act(async () => byId("under").click());
    await render(<Disabled upper={false} />);
    expect(document.activeElement).toBe(panelOf("under"));
  });

  it("treats a confirm as on top of a modal that mounted after it", async () => {
    function Both({ modal }: { modal: boolean }) {
      return (
        <>
          <ConfirmDialog title="c">
            <input id="in-confirm" />
          </ConfirmDialog>
          {modal && (
            <Modal title="late" backClose={false}>
              <div className="ui-modal-body">
                <button id="late">late</button>
              </div>
            </Modal>
          )}
        </>
      );
    }
    await render(<Both modal={false} />);
    await render(<Both modal />);
    await focus(byId("late"));
    expect(press("Enter")).toBe(true);
    expect(document.activeElement).toBe(panelOf("in-confirm"));
  });
});

describe("a busy ConfirmDialog", () => {
  it("holds focus on the box and gives it back when the request fails", async () => {
    const ui = (busy: boolean) => (
      <ConfirmDialog title="c" busy={busy}>
        <input id="in-confirm" />
      </ConfirmDialog>
    );
    await render(ui(false));
    const confirmBtn = document.querySelector<HTMLElement>("[data-autofocus]")!;
    expect(document.activeElement).toBe(confirmBtn);
    await render(ui(true));
    const box = panelOf("in-confirm");
    expect(document.activeElement).toBe(box);
    expect(byId("in-confirm").closest("[inert]")).not.toBeNull();
    expect(press("Tab")).toBe(true);
    expect(document.activeElement).toBe(box);
    await render(ui(false));
    expect(document.activeElement).toBe(confirmBtn);
  });
});
