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
});
