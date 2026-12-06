// ChatMarkdown routes a plain click on an image path link to the ChatView lightbox provided
// through ChatImageOpenContext (#5525); without a provider the File-pane route stays.
import { afterEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

const toast = () => {};
vi.mock("../../../ui/ToastProvider.tsx", () => ({ useToast: () => toast }));
vi.mock("../../../core/api/client.ts", () => ({
  getTenant: () => "",
  api: vi.fn(async () => ({ entries: [{ name: "a.png", type: "file" }] })),
  apiJSON: vi.fn(async () => ({ resolved: {} })),
  downloadURL: (p: string) => "/dl/" + p,
}));
const openTargetInNew = vi.fn();
vi.mock("../../../layout/store.ts", () => ({
  useLayoutStore: (sel: (s: unknown) => unknown) => sel({ openTargetInNew }),
}));

const { ChatMarkdown, ChatImageOpenContext } = await import("./ChatMarkdown.tsx");

let root: Root | null = null;
let host: HTMLDivElement | null = null;
afterEach(() => {
  act(() => root?.unmount());
  host?.remove();
  openTargetInNew.mockClear();
});

const clickLink = async (provider?: (u: string) => void) => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  await act(async () =>
    root!.render(
      <ChatImageOpenContext.Provider value={provider}>
        <ChatMarkdown source="[pic](a.png)" />
      </ChatImageOpenContext.Provider>,
    ),
  );
  await act(async () => {
    host!.querySelector("a.repo-link")!.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
    for (let i = 0; i < 4; i++) await Promise.resolve();
  });
};

describe("chat image link", () => {
  it("opens the chat lightbox", async () => {
    const seen: string[] = [];
    await clickLink((u) => seen.push(u));
    expect(seen).toEqual(["/dl/a.png"]);
    expect(openTargetInNew).not.toHaveBeenCalled();
  });
  it("falls back to a pane without a provider", async () => {
    await clickLink(undefined);
    expect(openTargetInNew).toHaveBeenCalledTimes(1);
  });
});
