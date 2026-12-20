// DocView given a `url` instead of text (the licence notices): it fetches the file, shows it as
// Markdown, says so when the fetch fails, never shows a previous request's text or error for the
// current one, and never fetches when the pane carries its own text.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

vi.mock("../../ui/ToastProvider.tsx", () => ({ useToast: () => () => {} }));
vi.mock("./pathResolve.ts", () => ({ resolvePathRefs: () => new Promise(() => {}) }));

const { DocView } = await import("./DocView.tsx");

let root: Root;
let host: HTMLDivElement;
let base: HTMLBaseElement | null = null;
const fetchSpy = vi.fn();

/** A fetch the test settles by hand, to put responses in an order the network might. */
function deferred() {
  let settle!: (r: Response | Error) => void;
  const p = new Promise<Response>((res, rej) => {
    settle = (r) => (r instanceof Error ? rej(r) : res(r));
  });
  return { p, settle };
}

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
  base?.remove();
  base = null;
  vi.unstubAllGlobals();
});

const render = (props: { content?: string; url?: string }) =>
  act(async () => root.render(<DocView title="Licences" {...props} />));
const flush = () => act(async () => { await Promise.resolve(); });

describe("DocView url", () => {
  it("fetches the file relative to the document's base (a path-stripping proxy mount) and renders it", async () => {
    base = document.createElement("base");
    base.href = "/prefix/";
    document.head.appendChild(base);
    fetchSpy.mockResolvedValue(new Response("# Third-party licences\n\n```text\nMIT body\n```\n"));
    await render({ url: "third-party-licenses.md" });
    expect(String(fetchSpy.mock.calls[0][0])).toBe(`${window.location.origin}/prefix/third-party-licenses.md`);
    expect(host.querySelector("h1")?.textContent).toBe("Third-party licences");
    expect(host.querySelector("pre")?.textContent).toContain("MIT body");
  });

  it("says so when the file cannot be loaded, and shows no text", async () => {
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

  it("starts a reused view over from loading: url A, inline, url A again shows neither A's text nor an error until the new answer", async () => {
    fetchSpy.mockResolvedValueOnce(new Response("# First A\n"));
    await render({ url: "a.md" });
    expect(host.querySelector("h1")?.textContent).toBe("First A");

    await render({ content: "# Inline" });
    expect(host.querySelector("h1")?.textContent).toBe("Inline");

    const second = deferred();
    fetchSpy.mockReturnValueOnce(second.p);
    await render({ url: "a.md" });
    // The new request is still out: the old A is gone and loading is shown.
    expect(host.querySelector("h1")).toBeNull();
    expect(host.textContent).toContain("Loading");
    await act(async () => second.settle(new Response("# Second A\n")));
    await flush();
    expect(host.querySelector("h1")?.textContent).toBe("Second A");
  });

  it("ignores a superseded request that resolves late, whatever it says", async () => {
    const old = deferred();
    fetchSpy.mockReturnValueOnce(old.p);
    await render({ url: "a.md" });
    // Retarget before the first answer arrives.
    fetchSpy.mockResolvedValueOnce(new Response("# B\n"));
    await render({ url: "b.md" });
    expect(host.querySelector("h1")?.textContent).toBe("B");
    await act(async () => old.settle(new Response("# Late A\n")));
    await flush();
    expect(host.querySelector("h1")?.textContent).toBe("B");
    // A late failure of the old request must not replace B with an error either.
    const old2 = deferred();
    fetchSpy.mockReturnValueOnce(old2.p);
    await render({ url: "c.md" });
    fetchSpy.mockResolvedValueOnce(new Response("# D\n"));
    await render({ url: "d.md" });
    await act(async () => old2.settle(new Error("boom")));
    await flush();
    expect(host.querySelector(".doc-load-failed")).toBeNull();
    expect(host.querySelector("h1")?.textContent).toBe("D");
  });

  it("aborts the request when the pane goes away", async () => {
    let signal: AbortSignal | undefined;
    fetchSpy.mockImplementation((_u: unknown, init: RequestInit) => {
      signal = init.signal ?? undefined;
      return new Promise(() => {});
    });
    await render({ url: "a.md" });
    expect(signal?.aborted).toBe(false);
    await act(async () => root.unmount());
    expect(signal?.aborted).toBe(true);
    root = createRoot(host);
  });
});
