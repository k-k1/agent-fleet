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
// client.ts binds window.fetch when it loads, so the answers run through the real client.
const fetchSpy = vi.fn(async (_url: unknown, _init?: RequestInit) => new Response('{"url":"u"}'));
window.fetch = fetchSpy as unknown as typeof window.fetch;
const sent = () => fetchSpy.mock.calls.map(([, init]) => JSON.parse(String(init?.body)));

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

const onClose = vi.fn();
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
        <WorkItemReportModal item={it} sessions={[]} sessionRef={() => ({}) as never} onClose={onClose} />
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
    fetchSpy.mockClear();
    const url = "https://git.example/gitlab/grp/proj/-/issues/3";
    await render({ ...item(url), provider: "gitlab", key: "git.example/grp/proj#3" });
    await post();
    expect(sent()).toEqual([{ provider: "gitlab", key: "git.example/grp/proj#3", body: "done", url }]);
  });

  it("sends a GitHub item as before", async () => {
    fetchSpy.mockClear();
    await render(item("https://github.com/acme/web/issues/45"));
    await post();
    expect(sent()).toEqual([{ provider: "github", key: "acme/web#45", body: "done" }]);
  });

  it("lets no redirect send the comment on to another server", async () => {
    fetchSpy.mockClear();
    await render(item("https://github.com/acme/web/issues/45"));
    await post();
    expect(fetchSpy.mock.calls[0][1]?.redirect).toBe("error");
  });

  it("keeps the draft and sends the reader to the page when the outcome is not known", async () => {
    const url = "https://git.example/grp/proj/-/issues/3";
    const unknown = t("wi.report_unknown");
    const answered = (status: number, body: string) => async () => new Response(body, { status });
    const cutShort = (status: number) => async () =>
      new Response(new ReadableStream({ start: (s) => s.error(new TypeError("network error")) }), { status });
    const cases: [string, () => Promise<Response>, string][] = [
      ["a refusal whose body broke off", cutShort(409), t("wi.report_failed")],
      ["a success whose body broke off", cutShort(200), unknown],
      ["the Agent's answer was lost", answered(502, '{"error":{"code":"agent_unreachable","message":"EOF"}}'), unknown],
      ["a relay's own page", answered(504, "<html>"), unknown],
      ["a relay's own code", answered(504, '{"error":{"code":"upstream_timeout","message":"late"}}'), unknown],
      ["a relay's JSON with a url", answered(502, '{"message":"Bad Gateway","url":"https://proxy.example/help"}'), unknown],
      ["no body", answered(200, ""), unknown],
      ["the connection broke", async () => Promise.reject(new TypeError("Failed to fetch")), unknown],
      ["a refusal", answered(502, '{"error":{"code":"provider_error","message":"GitLab refused the comment"}}'), "GitLab refused the comment"],
    ];
    for (const [name, answer, shown] of cases) {
      onClose.mockClear();
      fetchSpy.mockImplementationOnce(answer);
      await render({ ...item(url), provider: "gitlab", key: "git.example/grp/proj#3" });
      await post();
      expect(document.body.textContent, name).toContain(shown);
      expect(onClose, name).not.toHaveBeenCalled();
      expect(document.querySelector("textarea")!.value, name).toBe("done");
      act(() => root.unmount());
      root = createRoot(host);
    }
    await render({ ...item(url), provider: "gitlab", key: "git.example/grp/proj#3" });
    await post();
    expect(onClose).toHaveBeenCalledTimes(1);
  });
});
