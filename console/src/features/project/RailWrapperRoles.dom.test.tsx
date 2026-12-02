// The wrapper <li> around a session row: in a tree it is presentation and the treeitem carries
// its level (the DOM nesting cannot), in the workspace-stopped history list it stays a listitem.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import type { Session } from "../../types/session.ts";

vi.mock("../../core/api/client.ts", () => ({
  apiJSON: async () => ({}),
  api: vi.fn(async () => ({})),
  isTransientErr: () => false,
  getTenant: () => "",
  getUser: () => "",
}));

const { OtherSessionsSection } = await import("./OtherSessionsSection.tsx");
const { StoppedSessionsSection } = await import("./StoppedSessionsSection.tsx");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
const { ConfirmProvider } = await import("../../ui/ConfirmProvider.tsx");
const { useSessionsStore } = await import("../sessions/store.ts");
const { useReposStore } = await import("../repos/store.ts");
const { useProjectFilter } = await import("./filter.ts");

let root: Root | null = null;
let host: HTMLDivElement;
const sess = (name: string): Session => ({ name, title: name, kind: "claude", alive: true, repo: "gone" });

async function render(el: React.ReactNode): Promise<void> {
  await act(async () => {
    root!.render(
      <ToastProvider>
        <ConfirmProvider>{el}</ConfirmProvider>
      </ToastProvider>,
    );
  });
}

beforeEach(() => {
  localStorage.clear();
  useProjectFilter.setState({ q: "" });
  useReposStore.setState({ repos: [] });
  useSessionsStore.setState({ sessions: [sess("a")] });
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root?.unmount());
  root = null;
  host.remove();
});

describe("session row wrappers", () => {
  it("Other sessions: presentation wrapper, treeitem at level 1", async () => {
    await render(<OtherSessionsSection />);
    const item = host.querySelector<HTMLElement>("[role=tree] [role=treeitem]")!;
    expect(item.getAttribute("aria-level")).toBe("1");
    expect(item.closest("li")!.getAttribute("role")).toBe("presentation");
  });

  it("the history list keeps its listitems", async () => {
    await render(<StoppedSessionsSection />);
    const li = host.querySelector<HTMLElement>("li.sess-row")!;
    expect(li.getAttribute("role")).toBeNull();
  });
});
