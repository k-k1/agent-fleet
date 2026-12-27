// openChatAsked tells whether the chat opened, and leaves nothing behind when it did not.
import { afterEach, expect, it } from "vitest";
import { useLayoutStore } from "../../layout/store.ts";
import { allPanes } from "../../layout/ops.ts";
import { openChatAsked } from "./open.ts";
import { takeChatSeed } from "./chatSeed.ts";

const { commitAction } = useLayoutStore.getState();
afterEach(() => useLayoutStore.setState({ commitAction }));

it("opens the chat with its seed", async () => {
  expect(await openChatAsked("c1", "Hello")).toBe(true);
  expect(allPanes(useLayoutStore.getState().layout).some((p) => p.content.kind === "chat" && p.content.conversationId === "c1")).toBe(true);
  expect(takeChatSeed("c1")).toBe("Hello");
});

it("drops the seed when the member keeps what is open", async () => {
  useLayoutStore.setState({ commitAction: async () => false });
  expect(await openChatAsked("c2", "Hello")).toBe(false);
  expect(takeChatSeed("c2")).toBeFalsy();
});
