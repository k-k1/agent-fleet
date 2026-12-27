// openChatAsked tells whether the chat opened, and leaves nothing behind when it did not. The
// confirmation of unsaved editors is the real one: what changes while it is open is the point.
import { afterEach, beforeEach, expect, it } from "vitest";
import { useLayoutStore } from "../../layout/store.ts";
import { allPanes, freshLayout } from "../../layout/ops.ts";
import {
  cancelDirtyGuardRequest,
  clearDirtyRegistryForTests,
  currentDirtyGuardRequest,
  discardDirtyGuardRequest,
  registerDirtyEditor,
} from "../editor/dirtyRegistry.ts";
import { openChatAsked } from "./open.ts";
import { setChatSeed, takeChatSeed } from "./chatSeed.ts";

const layout = () => useLayoutStore.getState().layout;
const shows = (id: string) => allPanes(layout()).some((p) => p.content.kind === "chat" && p.content.conversationId === id);

beforeEach(() => useLayoutStore.setState({ layout: freshLayout() }));
afterEach(() => {
  clearDirtyRegistryForTests();
  takeChatSeed("c1");
});

/** An unsaved editor in the pane the chat would take. */
function unsaved(): void {
  useLayoutStore.getState().openTarget({ content: { kind: "file", filePath: "a.txt" } } as never);
  let dirty = true;
  const paneId = allPanes(layout()).find((p) => p.content.kind === "file")!.id;
  registerDirtyEditor({ paneId, label: "a.txt", isDirty: () => dirty, save: async () => true, discard: () => void (dirty = false) });
}

it("opens the chat with its seed", async () => {
  expect(await openChatAsked("c1", "Hello", () => true)).toBe(true);
  expect(shows("c1")).toBe(true);
  expect(takeChatSeed("c1")).toBe("Hello");
});

it("opens once the member gave the unsaved editor up", async () => {
  unsaved();
  const opened = openChatAsked("c1", "Hello", () => true);
  expect(shows("c1")).toBe(false);
  expect(takeChatSeed("c1")).toBeUndefined();
  await discardDirtyGuardRequest(currentDirtyGuardRequest()!.id);
  expect(await opened).toBe(true);
  expect(shows("c1")).toBe(true);
  expect(takeChatSeed("c1")).toBe("Hello");
});

it("leaves the layout and another seed alone when the member keeps the editor", async () => {
  unsaved();
  setChatSeed("c1", "Of another opening");
  const before = layout();
  const opened = openChatAsked("c1", "Hello", () => true);
  cancelDirtyGuardRequest(currentDirtyGuardRequest()!.id);
  expect(await opened).toBe(false);
  expect(layout()).toBe(before);
  expect(takeChatSeed("c1")).toBe("Of another opening");
});

it("opens nothing when it is no longer wanted after the confirmation, though the layout is the same", async () => {
  unsaved();
  const before = layout();
  let user = "first";
  const opened = openChatAsked("c1", "Hello", () => user === "first");
  user = "second";
  await discardDirtyGuardRequest(currentDirtyGuardRequest()!.id);
  expect(await opened).toBe(false);
  expect(layout()).toBe(before);
  expect(takeChatSeed("c1")).toBeUndefined();
});
