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
const workItemComment = vi.fn(async (_rec: unknown) => ({}));
vi.mock("./api.ts", () => ({ workItemComment: (rec: unknown) => workItemComment(rec) }));

const { WorkItemReportModal } = await import("./WorkItemReportModal.tsx");
const { t } = await import("../../lib/i18n/index.ts");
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

describe("WorkItemReportModal — what is sent", () => {
  const post = async () => {
    const area = document.querySelector("textarea")!;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(area, "done");
      area.dispatchEvent(new Event("input", { bubbles: true }));
    });
    const button = [...document.querySelectorAll<HTMLButtonElement>(".ui-modal-foot button")].find((b) => b.textContent === t("wi.report_post"))!;
    await act(async () => button.click());
  };

  it("names the page for a GitLab item, whose key does not say which server it is", async () => {
    workItemComment.mockClear();
    const url = "https://git.example/gitlab/grp/proj/-/issues/3";
    await render({ ...item(url), provider: "gitlab", key: "git.example/grp/proj#3" });
    await post();
    expect(workItemComment.mock.calls).toEqual([[{ provider: "gitlab", key: "git.example/grp/proj#3", body: "done", url }]]);
  });

  it("sends a GitHub item as before", async () => {
    workItemComment.mockClear();
    await render(item("https://github.com/acme/web/issues/45"));
    await post();
    expect(workItemComment.mock.calls).toEqual([[{ provider: "github", key: "acme/web#45", body: "done" }]]);
  });
});
