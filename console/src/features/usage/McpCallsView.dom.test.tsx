// The MCP call count views (ADR 0149 decision 5): a never-collected day reads "Not collected",
// never 0; Google's servers get Google's billing links and the sent-vs-billed note, others do not.
import { describe, it, expect, beforeAll, afterEach, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

const api = vi.fn();
vi.mock("../../core/api/client.ts", () => ({
  apiJSON: async () => ({}),
  api: (p: string) => api(p),
  errText: (e: { message?: string }) => e?.message || "",
  rel: (p: string) => p,
}));

const { MyMcpCallsView, TenantMcpCallsView, GOOGLE_COST_ESTIMATOR, GOOGLE_BILLING_USAGE } = await import("./McpCallsView.tsx");
const { setLocale } = await import("../../lib/i18n/index.ts");

beforeAll(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  setLocale("en");
});

const today = new Date().toISOString().slice(0, 10);
const daysAgo = (n: number) => new Date(Date.now() - n * 86_400_000).toISOString().slice(0, 10);

const member = (over: Record<string, unknown> = {}) => ({
  membership_id: "m1",
  user_key: "w-acme",
  email: "w@acme.example",
  days: [
    {
      day: daysAgo(1),
      closed: true,
      partial: false,
      collected_at: "",
      counts: [{ server_id: "gmail", sent: 7, assumed: 2, limited: 0, partial: false }],
    },
    { day: today, closed: false, partial: true, collected_at: "", counts: [] },
  ],
  ...over,
});

const resp = (servers: unknown[], members: unknown[]) => ({ tenant: "sales", from: "", to: "", retention_days: 400, servers, members });

let root: Root | null = null;
let host: HTMLElement | null = null;
async function mount(node: React.ReactNode) {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  await act(async () => root!.render(node));
  await act(async () => {});
  return host;
}
afterEach(async () => {
  await act(async () => root?.unmount());
  host?.remove();
  api.mockReset();
});

describe("MyMcpCallsView", () => {
  it("shows collected days, and a day never collected as 'Not collected', not 0", async () => {
    api.mockResolvedValue(resp([{ id: "gmail", name: "gmail", label: "Gmail" }], [member()]));
    const h = await mount(<MyMcpCallsView />);
    expect(api.mock.calls[0][0]).toMatch(/^api\/usage\/me\/mcp-calls\?from=\d{4}-\d{2}-\d{2}&to=\d{4}-\d{2}-\d{2}$/);
    const rows = [...h.querySelectorAll("tbody tr")];
    expect(rows).toHaveLength(30);
    // the range drawn is named, since it is worked out from what was collected
    expect(h.querySelector(".mcp-calls-shown")!.textContent).toContain(`${daysAgo(29)} to ${today} (metering dates)`);
    const cells = (r: Element) => [...r.querySelectorAll("td")].map((t) => t.textContent);
    expect(cells(rows[0])).toEqual([today, "No calls", "0", "0", "0", "Open", "Partial"]);
    expect(cells(rows[1])).toEqual([daysAgo(1), "Gmail", "7", "2", "0", "Closed", "Complete"]);
    expect(cells(rows[2])).toEqual([daysAgo(2), "Not collected"]);
    expect(rows[2].hasAttribute("data-missing")).toBe(true);
    expect(h.querySelector("[data-testid=mcp-calls-google]")).toBeNull();
  });

  it("says nothing was collected rather than drawing a table of zeros", async () => {
    api.mockResolvedValue(resp([], []));
    const h = await mount(<MyMcpCallsView />);
    expect(h.querySelector("table")).toBeNull();
    expect(h.textContent).toContain("Nothing has been collected for you");
  });

  it("reports a failed load", async () => {
    api.mockResolvedValue({ error: "boom" });
    const h = await mount(<MyMcpCallsView />);
    expect(h.textContent).toContain("Could not load the MCP call counts.");
  });

  it("asks again for a longer range", async () => {
    api.mockResolvedValue(resp([], []));
    const h = await mount(<MyMcpCallsView />);
    const sel = h.querySelector("select")!;
    await act(async () => {
      sel.value = "90";
      sel.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await act(async () => {});
    const q = new URLSearchParams(String(api.mock.calls.at(-1)![0]).split("?")[1]);
    const span = (Date.parse(q.get("to")!) - Date.parse(q.get("from")!)) / 86_400_000;
    // 90 days drawn, the query a day past each end of them
    expect(span).toBe(91);
  });
});

describe("TenantMcpCallsView", () => {
  it("lists each member with totals, and links Google's billing for a Google server", async () => {
    api.mockResolvedValue(
      resp(
        [
          { id: "gmail", name: "gmail", label: "Gmail", google: true },
          { id: "jira", name: "jira" },
        ],
        [
          member(),
          // collected only on a date the query reaches but the range drawn does not: not listed
          member({ membership_id: "m2", user_key: "v-acme", email: "v@acme.example", days: [{ day: daysAgo(31), closed: true, partial: false, collected_at: "", counts: [] }] }),
          member({ membership_id: "m3", user_key: "u-acme", email: "u@acme.example", days: [{ day: daysAgo(3), closed: true, partial: false, collected_at: "", counts: [] }] }),
        ],
      ),
    );
    const h = await mount(<TenantMcpCallsView slug="sa les" />);
    expect(api.mock.calls[0][0]).toMatch(/^api\/admin\/tenants\/sa%20les\/mcp-calls\?/);
    const blocks = [...h.querySelectorAll("details.mcp-calls-member")];
    expect(blocks).toHaveLength(2);
    expect(blocks[0].querySelector("summary")!.textContent).toContain("w@acme.example");
    expect(blocks[0].querySelector("summary")!.textContent).toContain("7 sent (2 assumed) · 0 refused by the limit · 1 partial days · 28 days not collected");
    expect(blocks[1].querySelector("summary")!.textContent).toContain("u@acme.example");
    expect(blocks[1].querySelector("summary")!.textContent).toContain("0 sent (0 assumed) · 0 refused by the limit · 0 partial days · 29 days not collected");
    expect(h.textContent).not.toContain("v@acme.example");
    const note = h.querySelector("[data-testid=mcp-calls-google]")!;
    expect(note.textContent).toContain("Google bills successful requests");
    expect([...note.querySelectorAll("a")].map((a) => a.getAttribute("href"))).toEqual([GOOGLE_COST_ESTIMATOR, GOOGLE_BILLING_USAGE]);
  });

  it("names a definition deleted since its counts were collected", async () => {
    api.mockResolvedValue(resp([], [member()]));
    const h = await mount(<TenantMcpCallsView slug="sales" />);
    expect(h.textContent).toContain("Removed definition gmail");
    expect(h.querySelector("[data-testid=mcp-calls-google]")).toBeNull();
  });

  it("says which limits a member's workspace has not taken yet", async () => {
    api.mockResolvedValue(
      resp(
        [{ id: "gmail", name: "gmail", label: "Gmail", limit_revision: 4, daily_call_limit: 5 }],
        [
          member({ adopted: [{ server_id: "gmail", revision: 3, reported_at: "" }] }),
          member({ membership_id: "m3", user_key: "u-acme", email: "u@acme.example", adopted: [{ server_id: "gmail", revision: 4, reported_at: "" }] }),
        ],
      ),
    );
    const h = await mount(<TenantMcpCallsView slug="sales" />);
    const blocks = [...h.querySelectorAll("details.mcp-calls-member")];
    expect(blocks[0].querySelector("[data-testid=mcp-calls-pending]")!.textContent).toContain("has not taken the current settings of Gmail yet");
    expect(blocks[1].querySelector("[data-testid=mcp-calls-pending]")).toBeNull();
  });

  it("says when nothing was collected for anyone", async () => {
    api.mockResolvedValue(resp([], []));
    const h = await mount(<TenantMcpCallsView slug="sales" />);
    expect(h.textContent).toContain("No MCP call counts have been collected in this period yet.");
  });
});
