// A plain click on an image path link in an assistant reply reaches the mirror's lightbox
// (caps.openImage) through the real TranscriptView → TranscriptTurn → MarkdownView wiring (#5525).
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

const { TranscriptView } = await import("./TranscriptView.tsx");
const { groupTurns } = await import("./model.ts");
import type { Turn } from "./types.ts";

let root: Root | null = null;
let host: HTMLDivElement | null = null;
afterEach(() => {
  act(() => root?.unmount());
  host?.remove();
});

describe("mirror image link", () => {
  it("opens the lightbox, not a pane", async () => {
    const turns: Turn[] = [{ role: "assistant", idx: 1, cwd: "repos/x", parts: [{ kind: "text", text: "[pic](a.png)" }] }];
    const zoomed: string[] = [];
    const opened: string[] = [];
    const caps = {
      agentName: "Claude",
      session: "s1",
      openFile: (p: string) => opened.push(p),
      openImage: (_u: string, p?: string) => zoomed.push(p ?? ""),
    };
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
    await act(async () => root!.render(<TranscriptView groups={groupTurns(turns)} caps={caps as never} />));
    const a = host.querySelector("a.repo-link")!;
    await act(async () => {
      a.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
      for (let i = 0; i < 4; i++) await Promise.resolve();
    });
    expect(zoomed).toEqual(["repos/x/a.png"]);
    expect(opened).toEqual([]);
  });
});
