// Wiring test for the terminal's clipboard: which gestures copy, which paste, and when a paste asks
// first. The clipboard is faked and jsdom has no layout, so a real drag and the OS clipboard are NOT
// covered here.
import { describe, it, expect, afterEach, beforeEach, vi } from "vitest";
import type { Terminal } from "@xterm/xterm";

const toasts: string[] = [];
vi.mock("../ui/toast.ts", () => ({ toast: (m: string) => toasts.push(String(m)), dismissToast: () => {} }));
let answer: (ok: boolean) => void = () => {};
const confirms: { body: string }[] = [];
vi.mock("../ui/confirmBridge.ts", () => ({
  askConfirm: (o: { body: string }) => {
    confirms.push(o);
    return new Promise<boolean>((r) => (answer = r));
  },
}));

import { ensureTerm, disposeTerm, attach, detach, setPasteGuard } from "./term.ts";
import { setSetting } from "../lib/settings.ts";

const writeText = vi.fn();
const readText = vi.fn();
const settle = () => new Promise<void>((r) => setTimeout(r, 10));

type Internals = { _core: { _customKeyEventHandler: (e: KeyboardEvent) => boolean } };

function mount() {
  const el = document.createElement("div");
  document.body.appendChild(el);
  const term = ensureTerm("clip", el) as Terminal;
  const sent: string[] = [];
  term.onData((d) => sent.push(d));
  return { term, sent };
}
// Returns whether the key goes on to the program.
function press(term: Terminal, code: string, o: KeyboardEventInit = {}) {
  const e = new KeyboardEvent("keydown", { code, cancelable: true, ...o });
  const passed = (term as unknown as Internals)._core._customKeyEventHandler(e);
  if (!passed) expect(e.defaultPrevented).toBe(true); // else the browser acts on it as well
  return passed;
}
const enter = (term: Terminal) => press(term, "Enter", { key: "Enter" });
const write = (term: Terminal, s: string) => new Promise<void>((r) => term.write(s, r));
function browserPaste(term: Terminal, text: string) {
  const e = new Event("paste", { bubbles: true, cancelable: true });
  Object.defineProperty(e, "clipboardData", { value: { getData: () => text } });
  term.textarea!.dispatchEvent(e);
  return e;
}

beforeEach(() => {
  writeText.mockReset().mockResolvedValue(undefined);
  readText.mockReset().mockResolvedValue("");
  Object.defineProperty(navigator, "clipboard", { value: { writeText, readText }, configurable: true });
});
afterEach(() => {
  setSetting("termCtrlCV", true);
  disposeTerm("clip");
  toasts.length = 0;
  confirms.length = 0;
  document.body.innerHTML = "";
});

describe("copying from the terminal", () => {
  it("selecting copies nothing and the selection stays", async () => {
    const { term } = mount();
    await write(term, "hello");
    term.select(0, 0, 5);
    term.element!.dispatchEvent(new MouseEvent("mouseup", { button: 0, bubbles: true }));
    await settle();
    expect(writeText).not.toHaveBeenCalled();
    expect(term.getSelection()).toBe("hello");
  });

  it("Enter copies the selection once, then is the program's again", async () => {
    const { term } = mount();
    await write(term, "hello");
    term.select(0, 0, 5);
    expect(enter(term)).toBe(false);
    expect(writeText).toHaveBeenCalledExactlyOnceWith("hello");
    expect(term.hasSelection()).toBe(false);
    expect(enter(term)).toBe(true);
    await settle();
    expect(toasts).toHaveLength(1);
  });

  it("the repeats of a held copy key do not reach the program", async () => {
    const { term } = mount();
    await write(term, "hello");
    for (const [code, o] of [["Enter", { key: "Enter" }], ["KeyC", { key: "c", ctrlKey: true }]] as const) {
      term.select(0, 0, 5);
      expect(press(term, code, o)).toBe(false);
      expect(press(term, code, { ...o, repeat: true })).toBe(false);
      press(term, "ShiftLeft", { key: "Shift" });
      expect(press(term, code, { ...o, repeat: true })).toBe(false);
      expect(press(term, code, o)).toBe(true); // pressed again
      expect(press(term, code, { ...o, repeat: true })).toBe(true);
      term.select(0, 0, 5);
      press(term, code, o);
      const up = new KeyboardEvent("keyup", { code });
      (term as unknown as Internals)._core._customKeyEventHandler(up);
      expect(press(term, code, { ...o, repeat: true })).toBe(true);
    }
    expect(writeText).toHaveBeenCalledTimes(4);
  });

  it("Ctrl+C copies a selection, and interrupts after that", async () => {
    const { term } = mount();
    await write(term, "hello");
    expect(press(term, "KeyC", { ctrlKey: true })).toBe(true);
    term.select(0, 0, 5);
    expect(press(term, "KeyC", { ctrlKey: true })).toBe(false);
    expect(writeText).toHaveBeenCalledExactlyOnceWith("hello");
    expect(press(term, "KeyC", { ctrlKey: true })).toBe(true);
  });

  it("with the setting off Ctrl+C and Ctrl+V go to the program", async () => {
    setSetting("termCtrlCV", false);
    const { term } = mount();
    await write(term, "hello");
    term.select(0, 0, 5);
    expect(press(term, "KeyC", { ctrlKey: true })).toBe(true);
    expect(press(term, "KeyV", { ctrlKey: true })).toBe(true);
    expect(readText).not.toHaveBeenCalled();
  });

  it("a selection without text does not swallow Enter or Ctrl+C", () => {
    const { term } = mount();
    vi.spyOn(term, "hasSelection").mockReturnValue(true);
    vi.spyOn(term, "getSelection").mockReturnValue("");
    expect(enter(term)).toBe(true);
    expect(press(term, "KeyC", { ctrlKey: true })).toBe(true);
    expect(press(term, "KeyC", { ctrlKey: true, shiftKey: true })).toBe(false);
    expect(writeText).not.toHaveBeenCalled();
  });

  it("reports a refused or missing clipboard", async () => {
    writeText.mockRejectedValue(new Error("denied"));
    readText.mockRejectedValue(new Error("denied"));
    const { term } = mount();
    await write(term, "hello");
    term.select(0, 0, 5);
    enter(term);
    press(term, "KeyV", { ctrlKey: true });
    await vi.waitFor(() => expect(toasts).toHaveLength(2));
    Object.defineProperty(navigator, "clipboard", { value: undefined, configurable: true });
    expect(() => press(term, "KeyV", { ctrlKey: true })).not.toThrow();
    expect(toasts).toHaveLength(3);
  });

  it("a program's clipboard write (OSC 52) is ignored without a dialog", async () => {
    const { term } = mount();
    await write(term, `\x1b]52;c;${btoa("evil")}\x07after`);
    await settle();
    expect(writeText).not.toHaveBeenCalled();
    expect(confirms).toHaveLength(0);
    expect(term.buffer.active.getLine(0)!.translateToString(true)).toBe("after");
  });
});

describe("pasting into the terminal", () => {
  it("pastes a short line at once", async () => {
    readText.mockResolvedValue("ls");
    const { term, sent } = mount();
    press(term, "KeyV", { ctrlKey: true });
    await vi.waitFor(() => expect(sent).toEqual(["ls"]));
    expect(confirms).toHaveLength(0);
  });

  // Every gesture has to ask, also with bracketed paste on: a modern shell turns it on, and the
  // member asked to see several lines before they reach the machine.
  const gestures: [string, (term: Terminal, text: string) => void][] = [
    ["Ctrl+V", (term) => press(term, "KeyV", { ctrlKey: true })],
    ["a right click", (term) => term.element!.dispatchEvent(new MouseEvent("contextmenu", { cancelable: true }))],
    ["a middle click", (term) => term.element!.dispatchEvent(new MouseEvent("auxclick", { button: 1, cancelable: true }))],
    ["the browser's own paste", (term, text) => expect(browserPaste(term, text).defaultPrevented).toBe(true)],
  ];
  for (const [name, gesture] of gestures) {
    it(`${name} asks before several lines, and pastes them once allowed`, async () => {
      readText.mockResolvedValue("a\nb\r\nc");
      const { term, sent } = mount();
      setPasteGuard("clip", true);
      await write(term, "\x1b[?2004h");
      gesture(term, "a\nb\r\nc");
      await vi.waitFor(() => expect(confirms).toHaveLength(1));
      expect(sent).toEqual([]);
      answer(true);
      await vi.waitFor(() => expect(sent).toEqual(["\x1b[200~a\rb\rc\x1b[201~"]));
    });
  }

  it("asks before more than 1,000 characters, and a refusal pastes nothing", async () => {
    const { term, sent } = mount();
    browserPaste(term, "x".repeat(1000));
    expect(confirms).toHaveLength(0);
    sent.length = 0;
    browserPaste(term, "x".repeat(1001));
    expect(confirms).toHaveLength(1);
    answer(false);
    await settle();
    expect(sent).toEqual([]);
  });

  it("an agent pane asks only while its program has bracketed paste off", async () => {
    const { term, sent } = mount();
    setPasteGuard("clip", false);
    browserPaste(term, "a\nb");
    expect(confirms).toHaveLength(1);
    await write(term, "\x1b[?2004h");
    browserPaste(term, "a\nb");
    expect(confirms).toHaveLength(1);
    expect(sent).toEqual(["\x1b[200~a\rb\x1b[201~"]);
  });

  it("pasted text cannot end the bracketed paste early", async () => {
    const { term, sent } = mount();
    await write(term, "\x1b[?2004h");
    browserPaste(term, "a\x1b[201~b");
    expect(sent).toEqual(["\x1b[200~a\u241b[201~b\x1b[201~"]);
  });

  it("other control characters become visible or go", () => {
    const { term, sent } = mount();
    browserPaste(term, "a\x03\x7f\u009bb\tc");
    expect(sent).toEqual(["a\u2403\u2421b\tc"]);
  });

  // The same session started again is another program behind the same name.
  for (const [name, next] of [["another session", "two"], ["the same session, connected again", "one"]]) {
    it(`goes nowhere once the pane shows ${name}`, async () => {
      vi.stubGlobal("WebSocket", class {
        static CONNECTING = 0;
        static OPEN = 1;
        readyState = 0;
        close() {}
      });
      const { term, sent } = mount();
      attach("clip", "one");
      browserPaste(term, "a\nb");
      let read: (t: string) => void = () => {};
      readText.mockReturnValue(new Promise<string>((r) => (read = r)));
      press(term, "KeyV", { ctrlKey: true });
      attach("clip", next);
      answer(true);
      await settle();
      read("late");
      await settle();
      expect(sent).toEqual([]);
      expect(toasts).toHaveLength(2);
      detach("clip");
      vi.unstubAllGlobals();
    });
  }
});
