// openNewChat opens a new conversation with a text only for whom the action began under. The layout,
// the seed and the confirmation of unsaved editors are the real ones.
import { afterEach, beforeEach, expect, it, vi } from "vitest";

const api = vi.hoisted(() => ({ chatGet: vi.fn(), chatDelete: vi.fn() }));
vi.mock("./api.ts", () => api);

import { useTenantStore } from "../../core/store/tenant.ts";
import { useLayoutStore } from "../../layout/store.ts";
import { allPanes, freshLayout } from "../../layout/ops.ts";
import { cancelDirtyGuardRequest, clearDirtyRegistryForTests, currentDirtyGuardRequest, discardDirtyGuardRequest, registerDirtyEditor } from "../editor/dirtyRegistry.ts";
import { setFoldScope } from "../../lib/foldStore.ts";
import type { Conversation } from "../../types/chat.ts";
import { takeChatSeed } from "./chatSeed.ts";
import { openNewChat } from "./openNew.ts";

const made = { id: "c1", updated_at: 1, messages: [] } as unknown as Conversation;
const layout = () => useLayoutStore.getState().layout;
const shows = (id: string) => allPanes(layout()).some((p) => p.content.kind === "chat" && p.content.conversationId === id);
const tick = () => new Promise((r) => setTimeout(r, 0));

/** An unsaved editor in the pane the chat would take. */
function unsaved(): void {
  useLayoutStore.getState().openTarget({ content: { kind: "file", filePath: "a.txt" } } as never);
  let dirty = true;
  const paneId = allPanes(layout()).find((p) => p.content.kind === "file")!.id;
  registerDirtyEditor({ paneId, label: "a.txt", isDirty: () => dirty, save: async () => true, discard: () => void (dirty = false) });
}

beforeEach(() => {
  api.chatGet.mockReset().mockResolvedValue(made);
  api.chatDelete.mockReset().mockResolvedValue({});
  setFoldScope({ user: "first", tenant: "t" });
  useTenantStore.setState({ resolved: true });
  useLayoutStore.setState({ layout: freshLayout() });
});
afterEach(() => {
  vi.useRealTimers();
  clearDirtyRegistryForTests();
  takeChatSeed("c1");
  setFoldScope({ user: "", tenant: "" });
});

it("opens the conversation with the text made from it", async () => {
  expect(await openNewChat(async () => made, (c) => "Of " + c.id)).toBe("opened");
  expect(shows("c1")).toBe(true);
  expect(takeChatSeed("c1")).toBe("Of c1");
});

it("opens nothing for another user, and touches no conversation as them", async () => {
  let done!: (c: Conversation) => void;
  const r = openNewChat(() => new Promise((f) => (done = f)), () => "Hello");
  setFoldScope({ user: "second" });
  done(made);
  expect(await r).toBe("left");
  expect(shows("c1")).toBe(false);
  expect(takeChatSeed("c1")).toBeUndefined();
  expect(api.chatGet).not.toHaveBeenCalled();
});

it("opens nothing for another user who came while an unsaved editor was being confirmed", async () => {
  unsaved();
  const r = openNewChat(async () => made, () => "Hello");
  await tick();
  setFoldScope({ user: "second" });
  await discardDirtyGuardRequest(currentDirtyGuardRequest()!.id);
  expect(await r).toBe("left");
  expect(shows("c1")).toBe(false);
  setFoldScope({ user: "first" });
  expect(takeChatSeed("c1")).toBeUndefined();
  expect(api.chatGet).not.toHaveBeenCalled();
});

it("gives the conversation back when the member keeps the unsaved editor", async () => {
  unsaved();
  const r = openNewChat(async () => made, () => "Hello");
  await tick();
  cancelDirtyGuardRequest(currentDirtyGuardRequest()!.id);
  expect(await r).toBe("kept");
  await tick();
  expect(api.chatDelete).toHaveBeenCalledWith("c1");
  expect(takeChatSeed("c1")).toBeUndefined();
});

it.each([
  ["has a message by now", { ...made, messages: [{ role: "user", content: "x", ts: 1 }] }],
  ["was changed by now", { ...made, updated_at: 2 }],
  ["cannot be read", { error: { code: "http_502" } }],
])("keeps a conversation that was not opened and %s", async (_, now) => {
  unsaved();
  api.chatGet.mockResolvedValue(now);
  const r = openNewChat(async () => made, () => "Hello");
  await tick();
  cancelDirtyGuardRequest(currentDirtyGuardRequest()!.id);
  expect(await r).toBe("kept");
  await tick();
  expect(api.chatGet).toHaveBeenCalledWith("c1");
  expect(api.chatDelete).not.toHaveBeenCalled();
});

it("waits for the member to be known, and hands the text to the same person", async () => {
  setFoldScope({ user: "", tenant: "" });
  useTenantStore.setState({ resolved: false });
  const create = vi.fn(async () => made);
  const r = openNewChat(create, () => "Hello");
  await tick();
  expect(create).not.toHaveBeenCalled();
  setFoldScope({ user: "first", tenant: "t" });
  useTenantStore.setState({ resolved: true });
  expect(await r).toBe("opened");
  expect(takeChatSeed("c1")).toBe("Hello");
});

it("gives up when nobody is known for long, and creates nothing", async () => {
  vi.useFakeTimers();
  useTenantStore.setState({ resolved: false });
  const create = vi.fn(async () => made);
  const r = openNewChat(create, () => "Hello");
  await vi.advanceTimersByTimeAsync(10_000);
  expect(await r).toBe("failed");
  expect(create).not.toHaveBeenCalled();
});

it("says that no conversation was made, for an error answer and for a lost request", async () => {
  expect(await openNewChat(async () => ({ error: {} }) as never, () => "Hello")).toBe("failed");
  expect(await openNewChat(() => Promise.reject(new Error("network")), () => "Hello")).toBe("failed");
});
