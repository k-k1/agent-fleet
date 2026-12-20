// DocView given a `url` instead of text (the licence notices): it fetches the file once, shows it
// as Markdown, says so when the fetch fails, and never fetches when the pane carries its own text.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

vi.mock("../../ui/ToastProvider.tsx", () => ({ useToast: () => () => {} }));
vi.mock("./pathResolve.ts", () => ({ resolvePathRefs: () => new Promise(() => {}) }));

const { DocView } = await import("./DocView.tsx");

let root: Root;
let host: HTMLDivElement;
const fetchSpy = vi.fn();

beforeEach(() => {
  fetchSpy.mockReset();
  vi.stubGlobal("fetch", fetchSpy);
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});
afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

const render = (props: { content?: string; url?: string }) =>
  act(async () => root.render(<DocView title="Licences" {...props} />));

describe("DocView url", () => {
  it("fetches the file relative to the document and renders it as Markdown", async () => {
    fetchSpy.mockResolvedValue(new Response("# Third-party licences\n\n```text\nMIT body\n```\n"));
    await render({ url: "third-party-licenses.md" });
    expect(String(fetchSpy.mock.calls[0][0])).toBe(new URL("third-party-licenses.md", document.baseURI).href);
    expect(host.querySelector("h1")?.textContent).toBe("Third-party licences");
    expect(host.querySelector("pre")?.textContent).toContain("MIT body");
  });

  it("says so when the file cannot be loaded, and shows no stale text", async () => {
    fetchSpy.mockResolvedValue(new Response("nope", { status: 404 }));
    await render({ url: "third-party-licenses.md" });
    expect(host.querySelector(".doc-load-failed")).not.toBeNull();
    expect(host.querySelector("h1")).toBeNull();
  });

  it("does not fetch when the pane carries its own text", async () => {
    await render({ content: "# Plan", url: "third-party-licenses.md" });
    expect(fetchSpy).not.toHaveBeenCalled();
    expect(host.querySelector("h1")?.textContent).toBe("Plan");
  });
});
