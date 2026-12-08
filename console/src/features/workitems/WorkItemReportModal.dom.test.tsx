// Where the report goes is named before anything else; it links to the tracker only when the row
// carries the item's own page.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

vi.mock("../../core/api/client.ts", async (original) => ({
  ...(await original<typeof import("../../core/api/client.ts")>()),
  api: async () => ({ files: [] }),
  apiJSON: async () => ({}),
}));
vi.mock("./api.ts", () => ({ workItemComment: async () => ({}) }));

const { WorkItemReportModal } = await import("./WorkItemReportModal.tsx");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
type WorkItem = import("./read.ts").WorkItem;

const item = (url: string): WorkItem => ({
  id: "i1",
  queryId: "q1",
  provider: "github",
  kind: "issue",
  key: "acme/web#45",
  title: "t",
  state: "open",
  url,
  assignee: "",
  labels: [],
  labelColors: {},
  repo: "acme/web",
  updatedAt: "",
  checks: { state: "", total: 0, failed: 0, pending: 0 },
  mergeable: "",
});

let root: Root;
let host: HTMLDivElement;
beforeEach(() => {
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

const render = async (it: WorkItem) => {
  await act(async () => {
    root.render(
      <ToastProvider>
        <WorkItemReportModal item={it} sessions={[]} sessionRef={() => ({}) as never} onClose={() => {}} />
      </ToastProvider>,
    );
  });
  return document.querySelector(".wi-rtarget")!;
};

describe("WorkItemReportModal — the destination", () => {
  it("links to the item's page", async () => {
    const target = await render(item("https://github.com/acme/web/issues/45"));
    expect(target.querySelector("a")?.getAttribute("href")).toBe("https://github.com/acme/web/issues/45");
  });

  it("names it without a link when the row has no page", async () => {
    const target = await render(item(""));
    expect(target.querySelector("a")).toBeNull();
    expect(target.textContent).toContain("acme/web#45");
  });
});
