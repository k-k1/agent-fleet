// The About tab's licence link: what it points at, that a plain click opens the Markdown pane at
// the generated file without carrying its text, and that nothing is fetched until it is pressed.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

const api = vi.fn(async () => ({ version: "1.2.3" }));
vi.mock("../../../core/api/client.ts", async (orig) => ({
  ...(await orig<typeof import("../../../core/api/client.ts")>()),
  api: (...a: unknown[]) => (api as (...x: unknown[]) => unknown)(...a),
}));

const { AboutTab } = await import("./AboutTab.tsx");
const { useLayoutStore } = await import("../../../layout/store.ts");
const { useSettingsUI } = await import("../store.ts");
const { allViews } = await import("../../../layout/ops.ts");

let root: Root;
let host: HTMLDivElement;
const fetchSpy = vi.fn();

beforeEach(async () => {
  fetchSpy.mockReset();
  vi.stubGlobal("fetch", fetchSpy);
  useLayoutStore.getState().resetToTerminal();
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  await act(async () => root.render(<AboutTab />));
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

const link = () => host.querySelector<HTMLAnchorElement>("a.about-licenses-link")!;

describe("About tab licence link", () => {
  it("is a real link to the plain-text copy and fetches nothing on its own", () => {
    expect(link().getAttribute("href")).toBe("third-party-licenses.txt");
    expect(fetchSpy).not.toHaveBeenCalled();
  });

  it("opens the Markdown pane at the generated file by URL, without its text, and closes Settings", async () => {
    const closeSpy = vi.spyOn(useSettingsUI.getState(), "closeSettings");
    await act(async () => {
      link().dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, button: 0 }));
    });
    const doc = allViews(useLayoutStore.getState().layout).find((p) => p.content.kind === "doc");
    expect(doc?.content).toMatchObject({ kind: "doc", docContent: "", docUrl: "third-party-licenses.md" });
    expect(closeSpy).toHaveBeenCalled();
    // The tab itself still fetched nothing: DocView does that when the pane mounts.
    expect(fetchSpy).not.toHaveBeenCalled();
  });

  it("leaves a modified click to the browser (open in a new tab)", async () => {
    const ev = new MouseEvent("click", { bubbles: true, cancelable: true, button: 0, ctrlKey: true });
    // Read after React's handler ran, then stop jsdom from "navigating".
    let prevented: boolean | null = null;
    const after = (e: Event) => {
      prevented = e.defaultPrevented;
      e.preventDefault();
    };
    document.addEventListener("click", after);
    await act(async () => {
      link().dispatchEvent(ev);
    });
    document.removeEventListener("click", after);
    expect(prevented).toBe(false);
    expect(allViews(useLayoutStore.getState().layout).some((p) => p.content.kind === "doc")).toBe(false);
  });
});
