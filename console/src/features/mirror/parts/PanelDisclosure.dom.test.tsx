import { afterEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { ConfirmProvider } from "../../../ui/ConfirmProvider.tsx";
import { BackgroundShellsPanel } from "./BackgroundShellsPanel.tsx";
import { WatchesPanel, needsAttention } from "./WatchesPanel.tsx";
import type { BackgroundShell, SessionWatch } from "../../../core/api/client.ts";

let root: Root | null = null;
let host: HTMLDivElement | null = null;

afterEach(() => {
  act(() => root?.unmount());
  host?.remove();
  root = null;
  host = null;
  localStorage.clear();
});

const now = Date.parse("2026-11-03T15:00:00+09:00");
const shell = (pid: number, over: Partial<BackgroundShell> = {}): BackgroundShell => ({
  pid,
  start: pid * 10,
  command: `cmd ${pid}`,
  startedAt: "2026-11-03T14:55:00+09:00",
  running: true,
  cpuSec: 10,
  ...over,
});
const hung = (pid: number) => shell(pid, { startedAt: "2026-11-03T13:00:00+09:00", running: false, cpuSec: 0 });
const watch = (n: number, over: Partial<SessionWatch> = {}): SessionWatch => ({
  id: `w${n}`,
  source: "github",
  ref: `o/r#${n}`,
  types: ["pr.merged"],
  ...over,
});

function mount(node: React.ReactNode) {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  act(() => root!.render(<ConfirmProvider>{node}</ConfirmProvider>));
}
const rerender = (node: React.ReactNode) => act(() => root!.render(<ConfirmProvider>{node}</ConfirmProvider>));
const toggle = () => document.querySelector<HTMLButtonElement>(".mirror-panel-toggle")!;
const list = () => document.querySelector<HTMLElement>(".mbs-items, .mw-items")!;
const click = () => act(() => toggle().click());
const noop = () => {};

const bg = (shells: BackgroundShell[], session = "s1") => (
  <BackgroundShellsPanel shells={shells} stopping={new Set()} onStop={noop} now={now} session={session} />
);
const wp = (watches: SessionWatch[], session = "s1") => (
  <WatchesPanel watches={watches} ending={new Set()} onEnd={noop} now={now} session={session} />
);

describe.each([
  ["background commands", "af.mirror-bg-open", (n: number, over?: boolean) => bg(Array.from({ length: n }, (_, i) => (over ? hung(i + 1) : shell(i + 1))))],
  ["watches", "af.mirror-watches-open", (n: number, over?: boolean) => wp(Array.from({ length: n }, (_, i) => watch(i + 1, over ? { error: "HTTP 502" } : {}))) ],
] as const)("%s panel disclosure", (_name, key, make) => {
  it("is open with up to 2 items and collapsed above that, with no stored choice", () => {
    mount(make(2));
    expect(toggle().getAttribute("aria-expanded")).toBe("true");
    expect(list().hidden).toBe(false);
    rerender(make(3));
    expect(toggle().getAttribute("aria-expanded")).toBe("false");
    expect(list().hidden).toBe(true);
  });

  it("toggles by click, points aria-controls at the list and remembers the choice per session", () => {
    mount(make(1));
    expect(toggle().getAttribute("aria-controls")).toBe(list().id);
    click();
    expect(toggle().getAttribute("aria-expanded")).toBe("false");
    expect(list().hidden).toBe(true);
    expect(localStorage.getItem(`${key}.s1`)).toBe("0");
    // A fresh mount (reload) reads the stored choice, over the count rule.
    act(() => root!.unmount());
    host!.remove();
    mount(make(1));
    expect(toggle().getAttribute("aria-expanded")).toBe("false");
    click();
    expect(localStorage.getItem(`${key}.s1`)).toBe("1");
  });

  it("keeps a stored open choice above the item limit, and a new item never reopens a folded panel", () => {
    localStorage.setItem(`${key}.s1`, "1");
    mount(make(5));
    expect(toggle().getAttribute("aria-expanded")).toBe("true");
    click();
    rerender(make(6));
    expect(toggle().getAttribute("aria-expanded")).toBe("false");
    expect(document.querySelector(".mirror-panel-toggle")!.textContent).toContain("6");
  });

  it("shows a warning mark on the header, collapsed or not, only when something needs attention", () => {
    mount(make(3));
    expect(document.querySelector(".mirror-panel-attention")).toBeNull();
    rerender(make(3, true));
    expect(toggle().getAttribute("aria-expanded")).toBe("false");
    const mark = document.querySelector(".mirror-panel-attention");
    expect(mark).not.toBeNull();
    expect(mark!.getAttribute("aria-label")).toBeTruthy();
  });
});

describe("needsAttention", () => {
  it("flags a failing source, failed CI and a conflict on a live PR, not a merged one", () => {
    expect(needsAttention(watch(1))).toBe(false);
    expect(needsAttention(watch(1, { error: "x" }))).toBe(true);
    expect(needsAttention(watch(1, { checks: { state: "failed" } }))).toBe(true);
    expect(needsAttention(watch(1, { checks: { state: "running", failed: 1 } }))).toBe(true);
    expect(needsAttention(watch(1, { merge: "conflict" }))).toBe(true);
    expect(needsAttention(watch(1, { merge: "conflict", state: "merged" }))).toBe(false);
    expect(needsAttention(watch(1, { checks: { state: "passed" }, merge: "mergeable" }))).toBe(false);
  });
});


describe.each([
  ["background commands", (n: number, session?: string, from = 1) => bg(Array.from({ length: n }, (_, i) => shell(i + from)), session), ".mbs-stop", "af.mirror-bg-open"],
  ["watches", (n: number, session?: string, from = 1) => wp(Array.from({ length: n }, (_, i) => watch(i + from)), session), ".mw-end", "af.mirror-watches-open"],
] as const)("%s panel: focus and storage failures", (_name, make, rowButton, key) => {
  it("moves focus to the toggle when the panel folds by itself around the focused row", () => {
    mount(make(2));
    const btn = document.querySelector<HTMLButtonElement>(rowButton)!;
    btn.focus();
    expect(document.activeElement).toBe(btn);
    rerender(make(3));
    expect(toggle().getAttribute("aria-expanded")).toBe("false");
    expect(document.activeElement).toBe(toggle());
  });

  it("moves focus to the toggle when the same update removes the focused row and folds the panel", () => {
    mount(make(2));
    document.querySelectorAll<HTMLButtonElement>(rowButton)[0]!.focus();
    // Row 1 is gone and three others arrive: the focused node is deleted by the commit.
    rerender(make(4, undefined, 2));
    expect(toggle().getAttribute("aria-expanded")).toBe("false");
    expect(document.activeElement).toBe(toggle());
  });

  it("reads a choice another tab saved while this session was away", () => {
    mount(make(1, "a"));
    click(); // a: closed and saved
    rerender(make(1, "b"));
    localStorage.setItem(`${key}.a`, "1"); // another tab opens it
    rerender(make(1, "a"));
    expect(toggle().getAttribute("aria-expanded")).toBe("true");
  });

  it("leaves focus alone when it is outside the list", () => {
    mount(make(2));
    const outside = document.createElement("button");
    document.body.append(outside);
    outside.focus();
    rerender(make(3));
    expect(document.activeElement).toBe(outside);
    outside.remove();
  });

  it("keeps a different choice per session, and the latest one wins after A to B to A even when storage refuses writes", () => {
    mount(make(1, "a"));
    click(); // a: closed
    rerender(make(1, "b"));
    expect(toggle().getAttribute("aria-expanded")).toBe("true");
    rerender(make(1, "a"));
    expect(toggle().getAttribute("aria-expanded")).toBe("false");
    // Storage now refuses every write; a stored "closed" for a is overtaken by an in-memory "open".
    const set = vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
      throw new Error("quota");
    });
    click(); // a: open, write fails
    expect(toggle().getAttribute("aria-expanded")).toBe("true");
    rerender(make(1, "b"));
    rerender(make(1, "a"));
    expect(toggle().getAttribute("aria-expanded")).toBe("true");
    set.mockRestore();
  });
});
