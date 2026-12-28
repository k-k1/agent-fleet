// The roaming cat moves inside its track, is never shown asleep, holds still under reduced motion,
// and leaves no timer behind.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { CatPlayer } from "nyanpix";
import { RoamingCat } from "./RoamingCat.tsx";

let root: Root;
let host: HTMLDivElement;
let frames: Map<number, FrameRequestCallback>;
let now = 0;
const putImageData = vi.fn();

function render() {
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  act(() => root.render(<RoamingCat seed="s1" plain={<b>dots</b>} />));
}

/** Runs `n` animation frames, 200 ms apart; returns where the cat was after each. */
function run(n: number): number[] {
  const xs: number[] = [];
  for (let i = 0; i < n; i++) {
    now += 200;
    const due = [...frames.values()];
    frames.clear();
    for (const cb of due) cb(now);
    xs.push(parseFloat(host.querySelector("canvas")!.style.transform.slice("translateX(".length)));
  }
  return xs;
}

beforeEach(() => {
  frames = new Map();
  now = 0;
  let id = 0;
  putImageData.mockClear();
  vi.stubGlobal("ImageData", class {});
  vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => (frames.set(++id, cb), id));
  vi.stubGlobal("cancelAnimationFrame", (n: number) => frames.delete(n));
  vi.spyOn(performance, "now").mockImplementation(() => now);
  vi.spyOn(Math, "random").mockReturnValue(0.5);
  vi.spyOn(HTMLElement.prototype, "clientWidth", "get").mockReturnValue(148);
  vi.spyOn(HTMLCanvasElement.prototype, "getContext").mockReturnValue({ putImageData } as never);
});
afterEach(() => {
  act(() => root.unmount());
  document.body.innerHTML = "";
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

// Every frame is really drawn, so minutes of cat take seconds on a busy runner.
describe("RoamingCat", { timeout: 20_000 }, () => {
  it("wanders over its track and stops when it goes away", () => {
    render();
    const xs = run(600);
    expect(Math.min(...xs)).toBeGreaterThanOrEqual(0);
    expect(Math.max(...xs)).toBeLessThanOrEqual(100);
    expect(Math.max(...xs) - Math.min(...xs)).toBeGreaterThan(30);
    act(() => root.unmount());
    expect(frames.size).toBe(0);
  });

  it("stretches where nyanpix would have it sleep", () => {
    const play = vi.spyOn(CatPlayer.prototype, "play");
    render();
    run(1500);
    const ids = play.mock.calls.map(([m]) => (typeof m === "string" ? m : m.id));
    expect(ids).toContain("sleep");
    ids.forEach((id, i) => id === "sleep" && expect(ids[i + 1]).toBe("stretch"));
  });

  it("draws one still cat under reduced motion", () => {
    vi.stubGlobal("matchMedia", () => ({ matches: true, addEventListener() {}, removeEventListener() {} }));
    render();
    expect(putImageData).toHaveBeenCalledTimes(1);
    expect(frames.size).toBe(0);
  });

  it("shows the plain indicator where nothing can be drawn", () => {
    vi.stubGlobal("ImageData", undefined);
    render();
    expect(host.textContent).toBe("dots");
    act(() => root.unmount());

    vi.stubGlobal("ImageData", class {});
    vi.mocked(HTMLCanvasElement.prototype.getContext).mockReturnValue(null);
    render();
    expect(host.textContent).toBe("dots");
  });

  it("comes along when its track shrinks", () => {
    let resized = () => {};
    vi.stubGlobal(
      "ResizeObserver",
      class {
        constructor(cb: () => void) {
          resized = cb;
        }
        observe() {}
        disconnect() {}
      },
    );
    render();
    expect(Math.max(...run(100))).toBeGreaterThan(10);
    vi.spyOn(HTMLElement.prototype, "clientWidth", "get").mockReturnValue(58);
    resized();
    expect(Math.max(...run(100))).toBeLessThanOrEqual(10);
  });
});
