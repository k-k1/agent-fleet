import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { act, useRef } from "react";
import { createRoot, type Root } from "react-dom/client";
import { useWorkspaceStore } from "../../core/store/workspace.ts";
import { useLayoutStore } from "../../layout/store.ts";
import { t } from "../../lib/i18n/index.ts";
import { LONG_PRESS_MS } from "../../lib/longPress.ts";
import { TERMINAL_LINK_MENU_EVENT } from "../../terminal/linkMenu.ts";
import { attach, disposeTerm, ensureTerm } from "../../terminal/term.ts";
import { usePreviewStore } from "../preview/previewState.ts";
import { TerminalLinkMenuHost } from "./TerminalLinkMenu.tsx";

const longURL = "https://example.test/login?state=" + "Demo%2Ffragment_".repeat(20) + "&final=1";
const localURL = "http://localhost:5173/demo?a=1#detail";
const readText = vi.fn(async () => "paste sample");
const writeText = vi.fn(async (_text: string) => {});
let host: HTMLDivElement;
let root: Root;
let screen: HTMLElement;
const openTargetInNew = vi.fn();
const originalOpen = useLayoutStore.getState().openTargetInNew;
const getMenu = () => document.body.querySelector("[role=menu]");

function TestTerminal() {
  const ref = useRef<HTMLDivElement>(null);
  return <><div ref={ref} /><TerminalLinkMenuHost terminalRef={ref} /></>;
}

beforeEach(() => {
  readText.mockClear();
  writeText.mockClear();
  openTargetInNew.mockClear();
  vi.spyOn(window, "open").mockReturnValue(null);
  Object.defineProperty(navigator, "clipboard", { value: { readText, writeText }, configurable: true });
  usePreviewStore.setState({ info: null, refresh: async () => {} });
  useWorkspaceStore.setState({ state: "running", browserUnavailable: "" });
  useLayoutStore.setState({ openTargetInNew });
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(async () => {
  vi.useRealTimers();
  // xterm syncs its viewport in an animation frame and throws if the terminal is gone by then.
  await act(() => new Promise<void>((r) => requestAnimationFrame(() => requestAnimationFrame(() => r()))));
  act(() => root.unmount());
  disposeTerm("links");
  host.remove();
  Reflect.deleteProperty(navigator, "clipboard");
  useLayoutStore.setState({ openTargetInNew: originalOpen });
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

async function mount(text: string, pastLines = 0) {
  await act(async () => root.render(<TestTerminal />));
  const term = ensureTerm("links", host.querySelector("div")!);
  term.resize(40, 12);
  screen = term.element!.querySelector<HTMLElement>(".xterm-screen")!;
  vi.spyOn(screen, "getBoundingClientRect").mockReturnValue(new DOMRect(20, 10, 400, 240));
  vi.spyOn(term.element!.querySelector<HTMLElement>(".xterm-viewport")!, "clientHeight", "get").mockReturnValue(240);
  await new Promise<void>((resolve) => term.write("old\r\n".repeat(pastLines) + text, resolve));
  return term;
}

function mouse(type: string, x: number, y: number, button = 2) {
  const event = new MouseEvent(type, { bubbles: true, cancelable: true, clientX: x, clientY: y, button });
  act(() => { screen.dispatchEvent(event); });
  return event;
}

function touch(type: string, x: number, y: number) {
  const event = new Event(type, { bubbles: true, cancelable: true });
  Object.defineProperty(event, "touches", { value: type === "touchend" ? [] : [{ clientX: x, clientY: y }] });
  act(() => { screen.dispatchEvent(event); });
  return event;
}

function pick(key: "term.paste" | "term.link.copy" | "term.link.open_browser" | "term.link.open_pane") {
  const button = [...getMenu()!.querySelectorAll("button")].find((el) => el.textContent!.includes(t(key)));
  expect(button).toBeDefined();
  act(() => button!.click());
}

it("copies the original URL from a wrapped scrollback cell without pasting or navigating", async () => {
  const term = await mount("  " + longURL + "\r\nplain text", 18);
  term.scrollLines(-2);
  const { viewportY } = term.buffer.active;
  expect(viewportY).toBeGreaterThan(0);
  expect(term.buffer.active.getLine(viewportY)?.isWrapped).toBe(false);
  const wrappedRow = 20 - viewportY;
  expect(term.buffer.active.getLine(20)?.isWrapped).toBe(true);
  const y = 20 + wrappedRow * 20;
  expect(mouse("contextmenu", 45, y).defaultPrevented).toBe(true);
  mouse("mouseup", 45, y);
  expect(getMenu()?.textContent).not.toContain(t("term.link.open_pane"));
  pick("term.link.copy");
  expect(writeText).toHaveBeenCalledExactlyOnceWith(longURL);
  expect(readText).not.toHaveBeenCalled();
  expect(window.open).not.toHaveBeenCalled();
  mouse("contextmenu", 45, 20);
  expect(readText).toHaveBeenCalledTimes(1);
  expect(getMenu()).toBeNull();
});

it("opens an external link in the user's browser and leaves a local link two distinct targets", async () => {
  await mount(`${longURL}\r\n${localURL}`);
  mouse("contextmenu", 45, 20);
  pick("term.link.open_browser");
  expect(window.open).toHaveBeenCalledWith(longURL, "_blank", "noopener");
  expect(openTargetInNew).not.toHaveBeenCalled();
  const localY = 20 + Math.ceil(longURL.length / 40) * 20;
  mouse("contextmenu", 45, localY);
  pick("term.link.open_browser");
  expect(String(vi.mocked(window.open).mock.lastCall?.[0])).toMatch(/preview\/5173\/demo\?a=1#detail$/);
  mouse("contextmenu", 45, localY);
  pick("term.link.open_pane");
  expect(openTargetInNew).toHaveBeenCalledExactlyOnceWith({ content: { kind: "browser", port: 5173, path: "/demo?a=1#detail" } }, true);
  act(() => useWorkspaceStore.setState({ browserUnavailable: "kubernetes" }));
  mouse("contextmenu", 45, localY);
  expect(getMenu()?.textContent).toContain(t("term.link.open_browser"));
  expect(getMenu()?.textContent).not.toContain(t("term.link.open_pane"));
  act(() => useWorkspaceStore.setState({ state: "stopped" }));
  const browser = [...getMenu()!.querySelectorAll("button")].find((el) => el.textContent!.includes(t("term.link.open_browser")));
  expect(browser?.disabled).toBe(true);
  vi.mocked(window.open).mockClear();
  pick("term.link.open_browser");
  expect(window.open).not.toHaveBeenCalled();
});

it("copies the target of an OSC 8 link with a text label", async () => {
  await mount(`\x1b]8;;${localURL}\x1b\\workspace app\x1b]8;;\x1b\\`);
  mouse("contextmenu", 45, 20);
  pick("term.link.copy");
  expect(writeText).toHaveBeenCalledExactlyOnceWith(localURL);
});

it("matches xterm's cell choice at a link boundary", async () => {
  await mount("  " + longURL);
  mouse("contextmenu", 40, 20);
  expect(getMenu()).toBeNull();
  expect(readText).toHaveBeenCalledTimes(1);
  mouse("contextmenu", 41, 20);
  expect(getMenu()?.textContent).toContain(t("term.link.copy"));
});

it("deduplicates a native touch contextmenu and cancels a press that moves", async () => {
  const term = await mount(longURL);
  const scroll = vi.spyOn(term, "scrollLines");
  vi.useFakeTimers();
  const requests = vi.fn();
  host.addEventListener(TERMINAL_LINK_MENU_EVENT, requests);
  const start = () => {
    screen.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true, pointerType: "touch" }));
    touch("touchstart", 45, 60);
  };
  const nativeContextMenu = () => {
    const native = new PointerEvent("contextmenu", { bubbles: true, cancelable: true, pointerType: "touch", clientX: 45, clientY: 60 });
    act(() => { screen.dispatchEvent(native); });
    return native;
  };
  start();
  touch("touchmove", 45, 91);
  expect(scroll).toHaveBeenCalledWith(-1);
  expect(nativeContextMenu().defaultPrevented).toBe(true);
  act(() => vi.advanceTimersByTime(LONG_PRESS_MS));
  expect(requests).not.toHaveBeenCalled();
  expect(touch("touchend", 45, 91).defaultPrevented).toBe(false);

  start();
  act(() => vi.advanceTimersByTime(LONG_PRESS_MS - 1));
  const native = nativeContextMenu();
  act(() => vi.advanceTimersByTime(1));
  expect(native.defaultPrevented).toBe(true);
  scroll.mockClear();
  expect(touch("touchmove", 45, 91).defaultPrevented).toBe(true);
  expect(scroll).not.toHaveBeenCalled();
  expect(touch("touchend", 45, 60).defaultPrevented).toBe(true);
  expect(requests).toHaveBeenCalledTimes(1);
  pick("term.link.copy");
  expect(writeText).toHaveBeenCalledExactlyOnceWith(longURL);

  start();
  act(() => vi.advanceTimersByTime(LONG_PRESS_MS));
  nativeContextMenu();
  expect(requests).toHaveBeenCalledTimes(2);
  expect(readText).not.toHaveBeenCalled();
});

it("can hit-test a native touch menu that arrives without a preceding touchstart", async () => {
  await mount(longURL);
  act(() => {
    screen.dispatchEvent(new PointerEvent("contextmenu", { bubbles: true, cancelable: true, pointerType: "touch", clientX: 45, clientY: 60 }));
  });
  pick("term.link.copy");
  expect(writeText).toHaveBeenCalledExactlyOnceWith(longURL);
  expect(readText).not.toHaveBeenCalled();
});

function fakeSocket() {
  vi.stubGlobal("WebSocket", class {
    static OPEN = 1;
    readyState = 1;
    send() {}
    close() {}
  });
}

function touchDown() {
  act(() => {
    screen.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true, pointerType: "touch", isPrimary: true }));
  });
  touch("touchstart", 45, 60);
}

function nativeTouchMenu() {
  act(() => {
    screen.dispatchEvent(new PointerEvent("contextmenu", { bubbles: true, cancelable: true, pointerType: "touch", clientX: 45, clientY: 60 }));
  });
}

it("does not reopen on the touch long press that puts a right-click menu away", async () => {
  await mount(longURL);
  mouse("contextmenu", 45, 20);
  expect(getMenu()).not.toBeNull();
  touchDown(); // useDismiss eats the pointerdown and closes the menu
  expect(getMenu()).toBeNull();
  nativeTouchMenu();
  expect(getMenu()).toBeNull();
});

it("leaves a long press with nothing to offer free to scroll", async () => {
  const term = await mount("plain text", 30);
  const scroll = vi.spyOn(term, "scrollLines");
  vi.useFakeTimers();
  touchDown();
  act(() => vi.advanceTimersByTime(LONG_PRESS_MS));
  touch("touchmove", 45, 120);
  expect(scroll).toHaveBeenCalled();
  expect(touch("touchend", 45, 120).defaultPrevented).toBe(false);
});

it("reads the clipboard inside the tap and drops a paste for a pane attached again since", async () => {
  const term = await mount("plain text");
  const paste = vi.spyOn(term, "paste");
  fakeSocket();
  attach("links", "one");
  nativeTouchMenu();
  attach("links", "two");
  pick("term.paste");
  expect(readText).toHaveBeenCalledTimes(1); // synchronously: iOS refuses it after the tap
  await act(async () => {});
  expect(paste).not.toHaveBeenCalled();
});

it("offers paste on a long press away from any link, only while the pane is connected", async () => {
  const term = await mount("plain text");
  const paste = vi.spyOn(term, "paste");
  const longPress = () => {
    act(() => {
      screen.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true, pointerType: "touch" }));
    });
    touch("touchstart", 45, 60);
    act(() => vi.advanceTimersByTime(LONG_PRESS_MS));
    touch("touchend", 45, 60);
  };
  vi.useFakeTimers();
  longPress();
  expect(getMenu()).toBeNull();

  // ensureTerm alone opens no socket; attach the pane to a stand-in.
  fakeSocket();
  attach("links", "one");
  longPress();
  expect(getMenu()!.querySelectorAll("button")).toHaveLength(1);
  expect(readText).not.toHaveBeenCalled();
  await act(async () => pick("term.paste"));
  expect(readText).toHaveBeenCalledTimes(1);
  expect(paste).toHaveBeenCalledExactlyOnceWith("paste sample");
});
