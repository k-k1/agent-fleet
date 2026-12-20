// A locked dialog keeps the keyboard: focus waits on the panel with the contents inert, and Tab /
// Enter never reach the dialog or page behind it. jsdom implements neither `inert` nor native Tab
// movement, so these assert the trap's own decisions: where focus is, and which keys it takes.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

// jsdom defines ontouchstart, which reads as a touch device and skips the desktop focus handling.
vi.mock("../lib/device.ts", async (orig) => ({ ...(await orig<object>()), coarsePointer: () => false }));

import { act, useState, type ReactNode } from "react";
import { createPortal } from "react-dom";
import { createRoot, type Root } from "react-dom/client";
import { ConfirmDialog } from "./ConfirmDialog.tsx";
import { ConfirmProvider } from "./ConfirmProvider.tsx";
import { askConfirm } from "./confirmBridge.ts";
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
    {createPortal(
      <div className="ui-menu" role="menu">
        <button id="menu">menu</button>
      </div>,
      document.body,
    )}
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

  it("moves on to a control that takes focus when the remembered one has been hidden", async () => {
    await render(<Single locked={false} />);
    await focus(byId("a"));
    await render(<Single locked />);
    // What a browser does with a display:none control: every attribute check passes, focus() is ignored.
    vi.spyOn(byId("a"), "focus").mockImplementation(() => {});
    await render(<Single locked={false} />);
    expect(document.activeElement).toBe(panelOf("a").querySelector(".ui-modal-head button"));
  });

  it("keeps its own Enter from the React ancestors that rendered it", async () => {
    const seen = vi.fn();
    const ui = (locked: boolean) => (
      <div onKeyDown={seen} onKeyDownCapture={seen}>
        <Modal title="t" lockClose={locked} backClose={false}>
          <div className="ui-modal-body">
            <input id="a" />
          </div>
        </Modal>
      </div>
    );
    await render(ui(false));
    press("Enter", byId("a"));
    expect(seen).toHaveBeenCalled(); // the portal does bubble there
    await render(ui(true));
    seen.mockClear();
    for (const key of ["Enter", " ", "Tab"]) expect(press(key, panelOf("a"))).toBe(true);
    expect(seen).not.toHaveBeenCalled();
    expect(press("Escape", panelOf("a"))).toBe(false);
  });

  it.each(["a disabled fieldset", "an inert block"])("wraps from the last reachable control when %s follows it", async (kind) => {
    const off = <button id="off">off</button>;
    await render(
      <Modal title="t" backClose={false}>
        <div className="ui-modal-body">
          <input id="a" />
          {kind === "an inert block" ? <div inert>{off}</div> : <fieldset disabled>{off}</fieldset>}
        </div>
      </Modal>,
    );
    await focus(byId("a"));
    expect(press("Tab")).toBe(true);
    expect(document.activeElement).toBe(panelOf("a").querySelector(".ui-modal-head button"));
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
    for (const id of ["toast", "menu"]) {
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
    // Aimed straight at it: focusing it first would already be sent back up.
    for (const key of ["Tab", "Enter", " "]) {
      expect(press(key, byId("under"))).toBe(true);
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

  it("takes focus back when the dialog underneath closes after losing it to <body>", async () => {
    await openStack();
    await render(<Stack lower upper locked={false} />);
    await act(async () => (document.activeElement as HTMLElement).blur());
    await render(<Stack lower={false} upper locked={false} />);
    expect(panelOf("over").contains(document.activeElement)).toBe(true);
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

  it.each([false, true])("leaves focus on a confirm when a modal mounts behind it (autoFocus: %s)", async (auto) => {
    function Both({ modal }: { modal: boolean }) {
      return (
        <>
          <ConfirmDialog title="c">
            <input id="in-confirm" />
          </ConfirmDialog>
          {modal && (
            <Modal title="late" backClose={false}>
              <div className="ui-modal-body">
                <button id="late" autoFocus={auto}>
                  late
                </button>
              </div>
            </Modal>
          )}
        </>
      );
    }
    await render(<Both modal={false} />);
    await focus(byId("in-confirm"));
    await render(<Both modal />);
    expect(document.activeElement).toBe(byId("in-confirm"));
    await render(<Both modal={false} />);
    expect(document.activeElement).toBe(byId("in-confirm"));
  });

  it("takes focus back from a dialog underneath that focuses itself late", async () => {
    function Both({ modal }: { modal: boolean }) {
      return (
        <>
          <ConfirmDialog title="c">
            <input id="in-confirm" />
          </ConfirmDialog>
          {modal && (
            <Modal title="late" backClose={false}>
              <div className="ui-modal-body">
                <input id="late" />
              </div>
            </Modal>
          )}
        </>
      );
    }
    await render(<Both modal={false} />);
    await focus(byId("in-confirm"));
    await render(<Both modal />);
    await focus(byId("late")); // e.g. a queueMicrotask focus in the dialog's own content
    expect(document.activeElement).toBe(byId("in-confirm"));
  });

  it("gives a toast's button its focus back when the dialog it opened closes", async () => {
    await render(<Stack lower upper={false} locked={false} />);
    await focus(byId("toast"));
    await render(<Stack lower upper locked={false} />);
    await render(<Stack lower upper={false} locked={false} />);
    expect(document.activeElement).toBe(byId("toast"));
  });

  it.each([false, true])("goes back to the control once the confirm over it closes (lock lifted first: %s)", async (first) => {
    const ui = (locked: boolean) => (
      <ConfirmProvider>
        <Modal title="t" lockClose={locked} backClose={false}>
          <div className="ui-modal-body">
            <input id="a" />
          </div>
        </Modal>
      </ConfirmProvider>
    );
    await render(ui(false));
    await focus(byId("a"));
    await render(ui(true));
    await act(async () => void askConfirm({ title: "q", body: "b", confirmLabel: "Go" }));
    if (first) await render(ui(false));
    const cancel = document.querySelector<HTMLElement>(".ui-confirm-actions button")!;
    await act(async () => cancel.click());
    if (!first) {
      expect(document.activeElement).toBe(panelOf("a"));
      await render(ui(false));
    }
    expect(document.activeElement).toBe(byId("a"));
  });
});

describe("foreground layers outside the focus trap", () => {
  it("lets the port menu and MCP authorization result keep their keys over a confirm", async () => {
    await render(
      <>
        <div className="mcp-oauth-return" role="dialog">
          <button id="oauth">close tab</button>
        </div>
        {createPortal(
          <div className="port-menu" role="menu">
            <button id="port">open port</button>
          </div>,
          document.body,
        )}
        <ConfirmDialog title="c" busy />
      </>,
    );
    for (const id of ["oauth", "port"]) {
      await focus(byId(id));
      for (const key of ["Tab", "Enter", " "]) expect(press(key)).toBe(false);
      expect(document.activeElement).toBe(byId(id));
    }
  });

  it("blocks a menu inside the page behind the backdrop", async () => {
    await render(
      <>
        <div className="ui-menu" role="menu">
          <button id="inline-menu">menu item</button>
        </div>
        <ConfirmDialog title="c" busy />
      </>,
    );
    await focus(byId("inline-menu"));
    expect(press("Enter")).toBe(true);
    expect(document.activeElement).toBe(document.querySelector(".confirm"));
  });

  it("lets a lightbox above a modal keep its keys until a confirm covers it", async () => {
    const ui = (confirm: boolean) => (
      <>
        <Modal title="m" lockClose backClose={false} />
        {createPortal(
          <div className="mirror-lightbox over-modal">
            <button id="lightbox">close lightbox</button>
          </div>,
          document.body,
        )}
        {confirm && <ConfirmDialog title="c" busy />}
      </>
    );
    await render(ui(false));
    const button = byId("lightbox");
    await focus(button);
    for (const key of ["Tab", "Enter", " "]) expect(press(key)).toBe(false);
    expect(document.activeElement).toBe(button);

    await render(ui(true));
    for (const key of ["Tab", "Enter", " "]) {
      await focus(button);
      expect(press(key)).toBe(true);
      expect(document.activeElement).toBe(document.querySelector(".confirm"));
    }
  });
});

describe("a busy ConfirmDialog", () => {
  it("returns late focus from the modal behind it to the box, even with a link", async () => {
    await render(
      <>
        <Modal title="lower" backClose={false}>
          <div className="ui-modal-body">
            <input id="lower" />
          </div>
        </Modal>
        <ConfirmDialog title="c" busy>
          <a href="https://example.com/" id="more">more</a>
        </ConfirmDialog>
      </>,
    );
    await focus(byId("lower"));
    expect(document.activeElement).toBe(panelOf("more"));
  });

  it("gives the confirm button initial focus after unlocking a confirm mounted busy", async () => {
    const ui = (busy: boolean) => (
      <ConfirmDialog title="c" busy={busy}>
        <a href="https://example.com/" id="more">more</a>
      </ConfirmDialog>
    );
    await render(ui(true));
    expect(document.activeElement).toBe(panelOf("more"));
    await render(ui(false));
    expect(document.activeElement).toBe(document.querySelector("button[data-autofocus]"));
  });

  it("keeps Tab and Enter off a link in its text", async () => {
    await render(
      <ConfirmDialog title="c" busy>
        <a href="https://example.com/" id="more">
          more
        </a>
      </ConfirmDialog>,
    );
    const box = panelOf("more");
    expect(press("Tab", box)).toBe(true);
    expect(document.activeElement).toBe(box);
    await focus(byId("more"));
    expect(press("Enter")).toBe(true);
    expect(document.activeElement).toBe(box);
  });

  it("skips a disabled data-autofocus field and starts on the next marked control", async () => {
    await render(
      <ConfirmDialog title="c">
        <input data-autofocus disabled />
      </ConfirmDialog>,
    );
    expect(document.activeElement).toBe(document.querySelector("button[data-autofocus]"));
  });

  it("holds focus on the box and gives it back when the request fails", async () => {
    const ui = (busy: boolean) => (
      <ConfirmDialog title="c" busy={busy}>
        <p id="what">what is about to happen</p>
        <input id="in-confirm" />
      </ConfirmDialog>
    );
    await render(ui(false));
    const confirmBtn = document.querySelector<HTMLElement>("[data-autofocus]")!;
    expect(document.activeElement).toBe(confirmBtn);
    await render(ui(true));
    const box = panelOf("in-confirm");
    expect(document.activeElement).toBe(box);
    expect(byId("in-confirm").matches(":disabled")).toBe(true);
    // The explanation stays readable: nothing takes it out of the accessibility tree.
    expect(byId("what").closest("[inert]")).toBeNull();
    expect(press("Tab")).toBe(true);
    expect(document.activeElement).toBe(box);
    await render(ui(false));
    expect(document.activeElement).toBe(confirmBtn);
  });
});
