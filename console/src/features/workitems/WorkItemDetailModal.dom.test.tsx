// Render test for the item details' session list (#3166): which sessions offer Remove, the
// confirmation it goes through, and what a failed removal leaves on screen.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

const workItemDetail = vi.fn();
vi.mock("./api.ts", async (orig) => ({
  ...(await orig<typeof import("./api.ts")>()),
  workItemDetail: (...a: unknown[]) => workItemDetail(...a),
}));

const { WorkItemDetailModal } = await import("./WorkItemDetailModal.tsx");
const { t } = await import("../../lib/i18n/index.ts");
type WorkItem = import("./read.ts").WorkItem;
type WorkItemSessionRef = import("./read.ts").WorkItemSessionRef;

let root: Root | null = null;
let host: HTMLDivElement;

const item: WorkItem = {
  id: "1",
  queryId: "q1",
  provider: "jira",
  kind: "issue",
  key: "PROJ-1",
  title: "Login",
  state: "open",
  url: "",
  assignee: "",
  labels: [],
  labelColors: {},
  repo: "",
  updatedAt: "2026-11-01T00:00:00Z",
  checks: { state: "", total: 0, failed: 0, pending: 0 },
  mergeable: "",
};

const ref = (name: string, over: Partial<WorkItemSessionRef> = {}): WorkItemSessionRef => ({
  id: `link:${name}`,
  provider: "jira",
  itemKey: "PROJ-1",
  sessionName: name,
  repo: "",
  branch: "",
  createdAt: "",
  ...over,
});

const render = async (
  started: WorkItemSessionRef[],
  onUnlink?: (name: string) => Promise<string>,
  row: WorkItem = item,
  reference = false,
) => {
  await act(async () => {
    root!.render(
      <WorkItemDetailModal
        item={row}
        reference={reference}
        repos={[]}
        defaultRepo=""
        started={started}
        onClose={() => {}}
        onPick={() => {}}
        onStartHub={() => {}}
        sessionRef={() => ({ state: "live", title: "" })}
        onOpenSession={() => {}}
        onReport={() => {}}
        onUnlink={onUnlink}
      />,
    );
  });
};

const rows = () => [...document.querySelectorAll<HTMLLIElement>(".wi-dsrow")];
const removeOf = (li: HTMLLIElement) => li.querySelector<HTMLButtonElement>(".wi-dunlink");
const confirmButton = () =>
  [...document.querySelectorAll<HTMLButtonElement>(".confirm-actions button")].find(
    (b) => b.textContent === t("wi.unlink_confirm"),
  );

beforeEach(() => {
  localStorage.clear();
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root?.unmount());
  host.remove();
  root = null;
});

describe("WorkItemDetailModal session list", () => {
  it("offers Remove for a link but never for a launch, and tags a finished PR with its state", async () => {
    await render(
      [
        ref("sledger", { id: "1" }), // a ledger row: a launch
        ref("sstart", { role: "started" }),
        ref("swork", { role: "working", state: "merged" }),
      ],
      async () => "",
    );
    expect(rows().map((li) => !!removeOf(li))).toEqual([false, false, true]);
    expect(rows()[2].textContent).toContain(t("srow.pr_state.merged"));
  });

  it("draws no Remove button without a handler", async () => {
    await render([ref("swork", { role: "working" })]);
    expect(rows().map((li) => !!removeOf(li))).toEqual([false]);
  });

  it("removes only after the confirmation, and hides the row once the Agent agreed", async () => {
    const onUnlink = vi.fn(async () => "");
    await render([ref("swork", { role: "working" }), ref("swatch", { role: "watching" })], onUnlink);
    await act(async () => removeOf(rows()[0])!.click());
    expect(onUnlink).not.toHaveBeenCalled();
    await act(async () => confirmButton()!.click());
    expect(onUnlink).toHaveBeenCalledWith("swork");
    expect(rows().map((li) => li.textContent?.includes("swatch"))).toEqual([true]);
    expect(confirmButton()).toBeUndefined();
  });

  it("keeps the row and shows the error when the removal fails", async () => {
    await render([ref("swork", { role: "working" })], async () => "nope");
    await act(async () => removeOf(rows()[0])!.click());
    await act(async () => confirmButton()!.click());
    expect(rows()).toHaveLength(1);
    expect(document.querySelector(".confirm [role=alert]")?.textContent).toBe("nope");
  });
});

describe("WorkItemDetailModal removed rows", () => {
  it("shows a removed session again once it is linked again after the list dropped it", async () => {
    const onUnlink = vi.fn(async () => "");
    const swork = ref("swork", { role: "working" });
    await render([swork], onUnlink);
    await act(async () => removeOf(rows()[0])!.click());
    await act(async () => confirmButton()!.click());
    expect(rows()).toHaveLength(0);
    await render([], onUnlink); // the next poll drops it
    await render([swork], onUnlink); // linked again later
    expect(rows()).toHaveLength(1);
  });
});

describe("WorkItemDetailModal Kind row", () => {
  const kindValue = () => {
    const dt = [...document.querySelectorAll("dt")].find((e) => e.textContent === t("wi.detail_kind"));
    return dt?.nextElementSibling?.textContent;
  };

  it("shows the tracker's issue type as-is", async () => {
    await render([], undefined, { ...item, type: "Epic" });
    expect(kindValue()).toBe("Epic");
  });

  const liveDetail = (over: Record<string, unknown>) => ({
    provider: "jira",
    key: "PROJ-1",
    kind: "issue",
    title: "Login",
    state: "open",
    url: "https://example.invalid/browse/PROJ-1",
    ...over,
  });

  it("prefers the live read's type over the row's", async () => {
    workItemDetail.mockResolvedValue(liveDetail({ type: "Task" }));
    await render([], undefined, { ...item, type: "Epic" }, true);
    expect(kindValue()).toBe("Task");
  });

  it("falls back to the row's type when the live read names none", async () => {
    workItemDetail.mockResolvedValue(liveDetail({}));
    await render([], undefined, { ...item, type: "Epic" }, true);
    expect(kindValue()).toBe("Epic");
  });

  it("falls back to Issue when the tracker names no type", async () => {
    await render([], undefined, item);
    expect(kindValue()).toBe(t("wi.kind_issue"));
  });

  it("reads Pull request for a PR even when the row carries a type", async () => {
    await render([], undefined, { ...item, provider: "github", kind: "pr", type: "Epic" });
    expect(kindValue()).toBe(t("wi.kind_pr"));
  });
});

// #5501: the panel's live read of a pull request is applied to the rail rows of the same pull
// request in this tab at once; the CP has written it into its cache for every other tab.
describe("WorkItemDetailModal live read and the rail", () => {
  it("applies a pull request's live read to its rail rows", async () => {
    const { useWorkItemStore } = await import("./store.ts");
    const pr: WorkItem = { ...item, provider: "github", kind: "pr", key: "acme/web#7", title: "listed", mergeable: "unknown" };
    useWorkItemStore.setState({
      payload: { items: [pr, { ...pr, id: "2", queryId: "q2" }], queries: [], sessions: [], fetchedAt: "", running: true },
    });
    workItemDetail.mockResolvedValue({
      provider: "github",
      key: "acme/web#7",
      kind: "pr",
      title: "live",
      state: "open",
      url: "https://example.invalid/acme/web/pull/7",
      mergeable: "clean",
      checks: { state: "pending", total: 19, failed: 0, pending: 8 },
    });
    await render([], undefined, pr);
    const rows = useWorkItemStore.getState().payload!.items;
    expect(rows.map((r) => [r.title, r.mergeable, r.checks.pending])).toEqual([
      ["live", "clean", 8],
      ["live", "clean", 8],
    ]);
    useWorkItemStore.getState().reset();
  });
});
