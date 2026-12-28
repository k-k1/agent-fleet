// The working cat replaces the spinner only while something spins, only while the setting is on,
// and falls back to the spinner where no canvas exists.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { setSetting, settingsDefaults } from "../lib/settings.ts";
import { StateIcon, WorkSpinner, coatFor } from "./WorkSpinner.tsx";

let root: Root | null = null;
let host: HTMLDivElement;

function render(node: React.ReactNode) {
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  act(() => root!.render(node));
}

const cat = () => host.querySelector<HTMLElement>(".nyan-spin");
const plain = () => host.querySelector(".codicon-loading.codicon-spin");

beforeEach(() => {
  // jsdom has neither ImageData nor a 2D context.
  vi.stubGlobal("ImageData", class {});
  vi.spyOn(HTMLCanvasElement.prototype, "getContext").mockReturnValue({ putImageData() {} } as never);
  vi.spyOn(HTMLCanvasElement.prototype, "toDataURL").mockReturnValue("data:image/png;base64,AA");
});
afterEach(() => {
  act(() => root?.unmount());
  root = null;
  document.body.innerHTML = "";
  act(() => setSetting("nyanSpinner", true));
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("WorkSpinner", () => {
  it("is on by default and follows the setting live", () => {
    expect(settingsDefaults().nyanSpinner).toBe(true);
    render(<WorkSpinner seed="s1" />);
    expect(cat()).not.toBeNull();
    expect(plain()).toBeNull();
    act(() => setSetting("nyanSpinner", false));
    expect(cat()).toBeNull();
    expect(plain()).not.toBeNull();
  });

  // Strips are cached for the life of the module, so this case takes a size no other case draws.
  it("shows the plain spinner while there is nothing to draw on, and the cat once there is", () => {
    const getContext = vi.mocked(HTMLCanvasElement.prototype.getContext);
    getContext.mockReturnValue(null);
    render(<WorkSpinner seed="s1" size="text" />);
    expect(cat()).toBeNull();
    expect(plain()).not.toBeNull();
    act(() => root!.unmount());

    getContext.mockReturnValue({ putImageData() {} } as never);
    vi.stubGlobal("ImageData", undefined);
    render(<WorkSpinner seed="s1" size="text" />);
    expect(cat()).toBeNull();
    expect(plain()).not.toBeNull();
    act(() => root!.unmount());

    vi.stubGlobal("ImageData", class {});
    render(<WorkSpinner seed="s1" size="text" />);
    expect(cat()).not.toBeNull();
  });

  it("fits a state chip: the cropped cat is no taller than a line of chip text", () => {
    render(<WorkSpinner seed="s1" />);
    expect(parseInt(cat()!.style.height)).toBeLessThanOrEqual(14);
    expect(parseInt(cat()!.style.width)).toBeLessThanOrEqual(24);
  });

  it("gives a session the same coat every time, and different sessions different ones", () => {
    expect(coatFor("sabc123")).toBe(coatFor("sabc123"));
    expect(new Set(["s1", "s2", "s3", "s4", "s5"].map(coatFor)).size).toBeGreaterThan(1);
  });
});

describe("StateIcon", () => {
  it("keeps the codicon of a state that does not spin", () => {
    render(<StateIcon state={{ cls: "question", icon: "question" }} seed="s1" />);
    expect(cat()).toBeNull();
    expect(host.querySelector(".codicon-question")).not.toBeNull();
  });

  it("walks for background work and runs for a turn", () => {
    render(
      <>
        <StateIcon state={{ cls: "working", icon: "loading", spin: true }} seed="s1" />
        <StateIcon state={{ cls: "bg", icon: "loading", spin: true }} seed="s1" />
      </>,
    );
    const [run, walk] = [...host.querySelectorAll<HTMLElement>(".nyan-spin")];
    expect(run.style.animationDuration).not.toBe(walk.style.animationDuration);
  });
});
