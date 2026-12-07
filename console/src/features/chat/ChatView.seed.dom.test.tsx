// openChat's seed carries text from elsewhere in the Console (a memo, a selection, a file path)
// into a conversation. It must only prefill the composer: the turn is streamed once the member
// presses Send, so consent is bound to a UI action and not to the text of the seed.
import { describe, it, expect, vi } from "vitest";
import { act } from "react";
import { createRoot } from "react-dom/client";
import type { Conversation } from "../../types/chat.ts";

const CONV: Conversation = {
  id: "c9",
  agent: "claude",
  active_agent: "claude",
  assistant_id: "a1",
  title: "seeded",
  model: "claude-opus-5",
  created_at: 1_700_000_000_000,
  updated_at: 1_700_000_000_000,
  messages: [],
} as Conversation;

const streams: unknown[][] = [];
vi.mock("./api.ts", async (orig) => ({
  ...((await orig()) as Record<string, unknown>),
  chatGet: () => Promise.resolve(CONV),
  chatStream: (...a: unknown[]) => {
    streams.push(a);
    return Promise.resolve();
  },
  assistantGet: () => Promise.resolve({ id: "a1", name: "A", agent: "claude", icon: "beaker", voice: "" }),
}));
vi.mock("../../core/api/client.ts", async (orig) => ({
  ...((await orig()) as Record<string, unknown>),
  api: () => Promise.resolve({}),
  apiJSON: () => Promise.resolve({}),
  chatList: () => Promise.resolve([]),
  chatSuggestReplies: () => Promise.resolve({ suggestions: [] }),
  raw: () => Promise.resolve(new Response("")),
  rel: (p: string) => p,
  errText: (e: { message?: string }) => e?.message || "",
  isTransientErr: () => false,
}));
vi.mock("../../ui/ToastProvider.tsx", () => ({ useToast: () => () => {} }));
vi.mock("../../ui/ConfirmProvider.tsx", () => ({ useConfirm: () => () => Promise.resolve(true) }));

import { ChatView } from "./ChatView.tsx";
import { openChat } from "./open.ts";
import { useWorkspaceStore } from "../../core/store/workspace.ts";

describe("chat seed", () => {
  it("prefills the composer, sends nothing, and streams only after Send", async () => {
    useWorkspaceStore.setState({ state: "running" });
    const host = document.createElement("div");
    document.body.appendChild(host);
    const root = createRoot(host);
    openChat("c9", "look at src-session");
    await act(async () => {
      root.render(<ChatView conversationId="c9" paneId="p0" active />);
    });
    await act(async () => {
      await new Promise((r) => setTimeout(r, 300));
    });
    const ta = host.querySelector("textarea") as HTMLTextAreaElement | null;
    expect(ta?.value).toContain("src-session"); // positive control: the seed arrived
    expect(streams.length).toBe(0);

    await act(async () => {
      (host.querySelector("button.chat-send") as HTMLButtonElement).click();
      await new Promise((r) => setTimeout(r, 50));
    });
    expect(streams.length).toBe(1);
    expect(String(streams[0][1])).toContain("src-session");
    await act(async () => root.unmount());
    host.remove();
  });
});
