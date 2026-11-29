// A plain click on a Markdown link to an image file opens the surface's lightbox (onOpenImage);
// a surface without one, and a Ctrl/Cmd click, keep the File-pane route (#5525).
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

vi.mock("../../ui/ToastProvider.tsx", () => ({ useToast: () => () => {} }));
vi.mock("../../core/api/client.ts", () => ({
  getTenant: () => "",
  // The parent listing wireLinks stats the target through.
  api: vi.fn(async () => ({ entries: [{ name: "a.png", type: "file" }, { name: "n.md", type: "file" }] })),
  apiJSON: vi.fn(async () => ({ resolved: {} })),
  downloadURL: (p: string) => "/dl/" + p,
}));

const { MarkdownView } = await import("./MarkdownView.tsx");

let host: HTMLDivElement;
let root: Root;
const files: { path: string; openInNew?: boolean }[] = [];
const images: { url: string; path: string }[] = [];

const render = async (source: string, withImage: boolean) => {
  await act(async () => {
    root.render(
      <MarkdownView
        source={source}
        baseDir="repos/x"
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
});
