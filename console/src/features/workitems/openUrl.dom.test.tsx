import { describe, expect, it } from "vitest";
import { openWorkItemRef } from "./openUrl.ts";
import { useWorkItemModal } from "./modal.ts";
import { useWorkItemStore } from "./store.ts";
import type { WorkItem } from "./read.ts";

const row = (queryId: string): WorkItem => ({
  id: queryId,
  queryId,
  provider: "jira",
  kind: "issue",
  key: "PROJ-1",
  title: "t",
  state: "open",
  url: "https://jira.example/browse/PROJ-1",
  assignee: "",
  labels: [],
  labelColors: {},
  repo: "",
  updatedAt: "2026-12-01T10:00:00Z",
  checks: { state: "", total: 0, failed: 0, pending: 0 },
  mergeable: "",
  fetchedAt: "2026-12-01T10:00:00Z",
  observedAt: "2026-12-01T10:00:00Z",
});

describe("openWorkItemRef", () => {
  // The row's query decides the launch target the panel starts from.
  it("opens the first cached row of an item two queries list", () => {
    useWorkItemStore.setState({ payload: { items: [row("b"), row("a")], queries: [], sessions: [], fetchedAt: "", running: true } });
    openWorkItemRef({ provider: "jira", key: "proj-1" });
    expect(useWorkItemModal.getState().detail?.item.queryId).toBe("b");
    useWorkItemModal.getState().close();
    useWorkItemStore.getState().reset();
  });

  // A forge's key names its host only: a link made under the host's previous connection must not
  // open the row another server left under the same key.
  it("opens a forge's cached row only for a link to the same server", () => {
    const key = "git.example/acme/web!7";
    const page = "https://git.example/gitlab/acme/web/-/merge_requests/7";
    const mr = { ...row("q"), provider: "gitlab", kind: "pr", key, url: page };
    const open = (url: string) => {
      openWorkItemRef({ provider: "gitlab", key }, url);
      const d = useWorkItemModal.getState().detail;
      useWorkItemModal.getState().close();
      return [d?.reference, d?.item.url];
    };
    useWorkItemStore.setState({ payload: { items: [row("j"), mr], queries: [], sessions: [], fetchedAt: "", running: true } });
    expect(open(page)).toEqual([false, page]);
    expect(open("")).toEqual([false, page]); // no page recorded says nothing about the server
    const old = "https://git.example/acme/web/-/merge_requests/7";
    expect(open(old)).toEqual([true, old]);
    // Other providers still find their rows, and Jira its site from them.
    openWorkItemRef({ provider: "jira", key: "PROJ-2" });
    expect(useWorkItemModal.getState().detail?.item.url).toBe("https://jira.example/browse/PROJ-2");
    useWorkItemModal.getState().close();
    useWorkItemStore.getState().reset();
  });
});
