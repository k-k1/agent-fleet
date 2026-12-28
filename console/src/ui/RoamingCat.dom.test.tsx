// What the Console asks of nyanpix's roaming cat: it moves inside its track, is never shown asleep,
// sits still under reduced motion, and leaves no timer behind.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { CatPlayer } from "nyanpix";
import { RoamingCat } from "./RoamingCat.tsx";

let root: Root;
let host: HTMLDivElement;
let frames: Map<number, FrameRequestCallback>;
let now = 0;
const putImageData = vi.fn<(image: ImageData, left: number, top: number) => void>();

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
    xs.push(putImageData.mock.lastCall![1]);
  }
  return xs;
}

beforeEach(() => {
  frames = new Map();
  now = 0;
  let id = 0;
  putImageData.mockClear();
  vi.stubGlobal("ImageData", class {});
  // The shared stub reports "visible" in a microtask, which these synchronous frames never reach.
  vi.stubGlobal("IntersectionObserver", undefined);
  vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => (frames.set(++id, cb), id));
  vi.stubGlobal("cancelAnimationFrame", (n: number) => frames.delete(n));
  vi.spyOn(performance, "now").mockImplementation(() => now);
  vi.spyOn(Math, "random").mockReturnValue(0.5);
  vi.spyOn(HTMLElement.prototype, "clientWidth", "get").mockReturnValue(148);
  vi.spyOn(HTMLCanvasElement.prototype, "getContext").mockReturnValue({ putImageData, clearRect() {} } as never);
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

  it("never sleeps", () => {
    const play = vi.spyOn(CatPlayer.prototype, "play");
    render();
    run(1500);
    const ids = play.mock.calls.map(([m]) => (typeof m === "string" ? m : m.id));
    // purr is what mostly leads to sleep, so it was free to choose it.
    expect(ids).toContain("purr");
    expect(ids).not.toContain("sleep");
  });

  it("sits still under reduced motion", () => {
    vi.stubGlobal("matchMedia", () => ({ matches: true, addEventListener() {}, removeEventListener() {} }));
    const play = vi.spyOn(CatPlayer.prototype, "play");
    render();
    expect(putImageData).toHaveBeenCalled();
    expect(play.mock.lastCall![0]).toMatchObject({ id: "sit" });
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
});
