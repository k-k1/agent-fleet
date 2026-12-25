// The Console's half of the control-mode attach (tmuxx.ControlClient in the Agent): what it answers,
// what it sends, and whose size it shows.
import { describe, it, expect, afterEach, beforeEach, vi } from "vitest";
import type { Terminal } from "@xterm/xterm";
import { FitAddon } from "@xterm/addon-fit";
import { attach, disposeTerm, ensureTerm, fit, setPasteGuard, setTermBackground } from "./term.ts";

class FakeWS {
  static CONNECTING = 0;
  static OPEN = 1;
  static CLOSED = 3;
  static all: FakeWS[] = [];
  readyState = 0;
  binaryType = "";
  sent: Record<string, unknown>[] = [];
  onopen: (() => void) | null = null;
  onmessage: ((ev: { data: unknown }) => void) | null = null;
  constructor(readonly url: URL) {
    FakeWS.all.push(this);
  }
  send(d: string) {
    this.sent.push(JSON.parse(d));
  }
  close() {
    this.readyState = 3;
  }
  frame(o: object) {
    this.onmessage?.({ data: JSON.stringify(o) });
  }
  // Copied into this realm's Uint8Array: term.ts checks `instanceof ArrayBuffer`.
  output(s: string) {
    this.onmessage?.({ data: Uint8Array.from(new TextEncoder().encode(s)).buffer });
  }
  of(type: string) {
    return this.sent.filter((m) => m.type === type);
  }
}
const parsed = (term: Terminal) => new Promise<void>((r) => term.write("", r));

let proposed = { cols: 100, rows: 30 };
beforeEach(() => {
  proposed = { cols: 100, rows: 30 };
  vi.stubGlobal("requestAnimationFrame", () => 0);
  vi.stubGlobal("cancelAnimationFrame", () => {});
  vi.stubGlobal("WebSocket", FakeWS);
  vi.spyOn(FitAddon.prototype, "proposeDimensions").mockImplementation(() => proposed);
});
afterEach(() => {
  disposeTerm("c1");
  FakeWS.all = [];
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  document.body.innerHTML = "";
});

function open(control = true) {
  const el = document.createElement("div");
  document.body.appendChild(el);
  const term = ensureTerm("c1", el) as Terminal;
  setTermBackground("c1", "#102030");
  attach("c1", "sfake");
  const ws = FakeWS.all[0];
  ws.readyState = 1;
  ws.onopen?.();
  if (control) ws.frame({ type: "control" });
  return { term, ws };
}

describe("control-mode attach", () => {
  it("is asked for, and leaves the queries to tmux", async () => {
    const { term, ws } = open();
    expect(new URL(ws.url).searchParams.get("tty")).toBe("control");
    ws.output("\x1b[c\x1b[>c\x1b[6n\x1b]11;?\x07");
    await parsed(term);
    expect(ws.of("input")).toEqual([]);
    expect(ws.of("colors")).toEqual([{ type: "colors", fg: "rgb:ffff/ffff/ffff", bg: "rgb:1010/2020/3030" }]);
  });

  it("an ordinary attach still answers, and gets none of the new frames", async () => {
    const { term, ws } = open(false);
    ws.output("\x1b[>c" + "x".repeat(200_000));
    await parsed(term);
    expect(ws.of("input")).toHaveLength(1);
    expect(ws.of("ack").concat(ws.of("colors"))).toEqual([]);
  });

  it("acknowledges what it has parsed", async () => {
    const { term, ws } = open();
    for (let i = 0; i < 4; i++) ws.output("x".repeat(40_000));
    await parsed(term);
    expect(ws.of("ack")).toEqual([
      { type: "ack", n: 80_000 },
      { type: "ack", n: 80_000 },
    ]);
  });

  it("sends a paste as one frame without markers", async () => {
    const { term, ws } = open();
    setPasteGuard("c1", false);
    ws.output("\x1b[?2004h");
    await parsed(term);
    const e = new Event("paste", { bubbles: true, cancelable: true });
    Object.defineProperty(e, "clipboardData", { value: { getData: () => "a\nb" } });
    term.textarea!.dispatchEvent(e);
    expect(ws.of("paste")).toEqual([{ type: "paste", data: "a\rb" }]);
    expect(ws.of("input")).toEqual([]);
  });

  it("does not type focus reports", async () => {
    const { term, ws } = open();
    ws.output("\x1b[?1004h");
    await parsed(term);
    term.input("\x1b[I", false);
    term.input("x", false);
    expect(ws.of("input")).toEqual([{ type: "input", data: "x" }]);
  });

  it("shows the pane's real size and asks for its own when the pane changes", async () => {
    const { term, ws } = open();
    expect([term.cols, term.rows]).toEqual([100, 30]);
    const asked = ws.of("resize").length;
    ws.frame({ type: "size", cols: 50, rows: 15, wantCols: 100, wantRows: 30 }); // another client holds it
    await parsed(term);
    expect([term.cols, term.rows]).toEqual([50, 15]);
    fit("c1"); // a routine refit must not fight over the size
    expect([term.cols, term.rows]).toEqual([50, 15]);
    expect(ws.of("resize")).toHaveLength(asked);

    proposed = { cols: 90, rows: 25 };
    fit("c1");
    expect(ws.of("resize").at(-1)).toEqual({ type: "resize", cols: 90, rows: 25 });
    ws.frame({ type: "size", cols: 50, rows: 15, wantCols: 100, wantRows: 30 }); // answers the older request
    await parsed(term);
    expect([term.cols, term.rows]).toEqual([90, 25]);

    // The pane changes again while a report still waits behind queued output.
    ws.frame({ type: "size", cols: 50, rows: 15, wantCols: 90, wantRows: 25 });
    proposed = { cols: 95, rows: 28 };
    fit("c1");
    await parsed(term);
    expect([term.cols, term.rows]).toEqual([95, 28]);
  });

  it("keeps scrollback, and a new first screen replaces all of it", async () => {
    const { term, ws } = open();
    ws.output(Array.from({ length: 500 }, (_, i) => `line${i}`).join("\r\n"));
    await parsed(term);
    expect(term.buffer.active.length).toBe(500);
    ws.output("\x18\x1bc\x1b)0fresh");
    ws.output(" screen");
    await parsed(term);
    expect(term.buffer.active.length).toBe(term.rows);
    expect(term.buffer.active.getLine(0)!.translateToString(true)).toBe("fresh screen");
  });
});
