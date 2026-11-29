// A plain click on a Markdown link to an image file opens the surface's lightbox (onOpenImage);
// a surface without one, and a Ctrl/Cmd click, keep the File-pane route (#5525).
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

const toasts: unknown[] = [];
const toast = (m: unknown) => toasts.push(m);
vi.mock("../../ui/ToastProvider.tsx", () => ({ useToast: () => toast }));
vi.mock("../../core/api/client.ts", () => ({
  getTenant: () => "",
  // The parent listing wireLinks stats the target through.
  api: vi.fn(async () => ({ entries: [{ name: "a.png", type: "file" }, { name: "n.md", type: "file" }, { name: "folder.png", type: "dir" }] })),
  apiJSON: vi.fn(async () => ({ resolved: {} })),
  downloadURL: (p: string) => "/dl/" + p,
}));

const { MarkdownView } = await import("./MarkdownView.tsx");

let host: HTMLDivElement;
let root: Root;
const files: { path: string; openInNew?: boolean }[] = [];
const images: { url: string; path: string }[] = [];
const dirs: string[] = [];

const render = async (source: string, withImage: boolean) => {
  await act(async () => {
    root.render(
      <MarkdownView
        source={source}
        baseDir="repos/x"
        onOpenDir={(p: string) => dirs.push(p)}
        onOpenFile={(path: string, _l?: number, _c?: number, openInNew?: boolean) => files.push({ path, openInNew })}
        onOpenImage={withImage ? (url: string, path: string) => images.push({ url, path }) : undefined}
      />,
    );
  });
};
const click = async (a: Element, init: MouseEventInit = {}) => {
  await act(async () => {
    a.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, ...init }));
    for (let i = 0; i < 4; i++) await Promise.resolve();
  });
};

beforeEach(() => {
  files.length = 0;
  images.length = 0;
  dirs.length = 0;
  toasts.length = 0;
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});
afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
});

describe("image path links", () => {
  it("opens the lightbox on a plain click", async () => {
    await render("[pic](a.png)", true);
    await click(host.querySelector("a.repo-link")!);
    expect(images).toEqual([{ url: "/dl/repos/x/a.png", path: "repos/x/a.png" }]);
    expect(files).toEqual([]);
  });

  it("keeps the File pane for a Ctrl click", async () => {
    await render("[pic](a.png)", true);
    await click(host.querySelector("a.repo-link")!, { ctrlKey: true });
    expect(images).toEqual([]);
    expect(files).toEqual([{ path: "repos/x/a.png", openInNew: true }]);
  });

  it("keeps the File pane without onOpenImage", async () => {
    await render("[pic](a.png)", false);
    await click(host.querySelector("a.repo-link")!);
    expect(files).toEqual([{ path: "repos/x/a.png", openInNew: false }]);
  });

  it("leaves a non-image file on the File pane", async () => {
    await render("[doc](n.md)", true);
    await click(host.querySelector("a.repo-link")!);
    expect(images).toEqual([]);
    expect(files).toEqual([{ path: "repos/x/n.md", openInNew: false }]);
  });

  it.each([["shiftKey"], ["altKey"], ["metaKey"]])("keeps the File pane for a %s click", async (key) => {
    await render("[pic](a.png)", true);
    await click(host.querySelector("a.repo-link")!, { [key]: true });
    expect(images).toEqual([]);
    expect(files).toHaveLength(1);
  });

  it("keeps the File pane for a middle click", async () => {
    await render("[pic](a.png)", true);
    await act(async () => {
      host.querySelector("a.repo-link")!.dispatchEvent(new MouseEvent("auxclick", { bubbles: true, cancelable: true, button: 1 }));
      for (let i = 0; i < 4; i++) await Promise.resolve();
    });
    expect(images).toEqual([]);
    expect(files).toEqual([{ path: "repos/x/a.png", openInNew: true }]);
  });

  it("reveals a directory whose name looks like an image", async () => {
    await render("[d](folder.png)", true);
    await click(host.querySelector("a.repo-link")!);
    expect(dirs).toEqual(["repos/x/folder.png"]);
    expect(images).toEqual([]);
  });

  it("reports a missing target and opens nothing", async () => {
    await render("[gone](nope.png)", true);
    await click(host.querySelector("a.repo-link")!);
    expect(toasts).toHaveLength(1);
    expect(images).toEqual([]);
    expect(files).toEqual([]);
  });

  it("follows a callback added or removed without a re-render of the text", async () => {
    await render("[pic](a.png)", false);
    await render("[pic](a.png)", true);
    await click(host.querySelector("a.repo-link")!);
    expect(images).toHaveLength(1);
    await render("[pic](a.png)", false);
    await click(host.querySelector("a.repo-link")!);
    expect(images).toHaveLength(1);
    expect(files).toEqual([{ path: "repos/x/a.png", openInNew: false }]);
  });

  it("labels an image link as a view, not a pane", async () => {
    await render("[pic](a.png)", true);
    const a = host.querySelector("a.repo-link")!;
    expect(a.getAttribute("title")).toBe("View repos/x/a.png");
    await render("[pic](a.png)", false);
    await act(async () => void a.dispatchEvent(new Event("pointerenter")));
    expect(a.getAttribute("title")).toContain("separate pane");
    expect(a.getAttribute("aria-label")).toContain("separate pane");
    await render("[pic](a.png)", true);
    await act(async () => void a.dispatchEvent(new Event("pointerenter")));
    expect(a.getAttribute("aria-label")).toContain("View");
  });
});
