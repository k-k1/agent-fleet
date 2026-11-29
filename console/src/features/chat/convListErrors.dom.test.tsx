// The shared conversation list (useChatStore.convs) is read by the Schedules view to decide whether
// an assistant schedule's conversation still exists. api() RESOLVES an error body (a 429, a 502)
// instead of throwing, so every writer of the list has to tell it from an empty list: written as one,
// it would call every existing conversation missing.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { AssistantSection } from "./AssistantSection.tsx";
import { refreshConversations } from "./ConversationMenu.tsx";
import { useChatStore } from "./store.ts";
import { useWorkspaceStore } from "../../core/store/workspace.ts";
import { ToastProvider } from "../../ui/ToastProvider.tsx";
import { ConfirmProvider } from "../../ui/ConfirmProvider.tsx";
import type { ConversationMeta } from "../../types/chat.ts";

const api = vi.hoisted(() => ({ chatList: vi.fn(), assistantList: vi.fn() }));
vi.mock("./api.ts", async (orig) => ({ ...(await orig<typeof import("./api.ts")>()), ...api }));

const conv = { id: "c1", slug: "abcdefg", agent: "claude", title: "t", created_at: 0, updated_at: 0, message_count: 2 } as ConversationMeta;
const rateLimited = { error: { code: "rate_limited", status: 429 } };

let root: Root | null = null;
let host: HTMLDivElement;

async function mountSection() {
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  await act(async () => {
    root!.render(
      <ToastProvider>
        <ConfirmProvider>
          <AssistantSection />
        </ConfirmProvider>
      </ToastProvider>,
    );
  });
  await act(async () => {});
}

beforeEach(() => {
  vi.clearAllMocks();
  useWorkspaceStore.setState({ state: "running" });
  useChatStore.setState({ convs: [conv], titles: {} });
  api.assistantList.mockResolvedValue({ assistants: [] });
});
afterEach(async () => {
  if (root) await act(async () => root!.unmount());
  host?.remove();
  root = null;
});

describe("conversation list writers and error bodies", () => {
  it("the rail's read keeps the list it has when the answer is an error body (running)", async () => {
    api.chatList.mockResolvedValue(rateLimited);
    await mountSection();
    expect(api.chatList).toHaveBeenCalled();
    expect(useChatStore.getState().convs).toEqual([conv]);
  });

  it("while stopped an error body puts the list back to 'not loaded', never to an empty list", async () => {
    useWorkspaceStore.setState({ state: "stopped" });
    api.chatList.mockResolvedValue({ error: { code: "http_502", status: 502 } });
    await mountSection();
    expect(useChatStore.getState().convs).toBeNull();
  });

  it("the rail's and the menu's reads keep the list on an answer without a conversations array", async () => {
    api.chatList.mockResolvedValue({});
    await mountSection();
    expect(useChatStore.getState().convs).toEqual([conv]);
    refreshConversations();
    await act(async () => {});
    expect(useChatStore.getState().convs).toEqual([conv]);
    api.chatList.mockResolvedValue({ conversations: null });
    refreshConversations();
    await act(async () => {});
    expect(useChatStore.getState().convs).toEqual([conv]);
  });

  it("the rail's read still publishes a real empty list", async () => {
    api.chatList.mockResolvedValue({ conversations: [] });
    await mountSection();
    expect(useChatStore.getState().convs).toEqual([]);
  });

  it("refreshConversations keeps the list on an error body and replaces it on a good answer", async () => {
    api.chatList.mockResolvedValue({ error: { code: "http_502", status: 502 } });
    refreshConversations();
    await act(async () => {});
    expect(useChatStore.getState().convs).toEqual([conv]);
    api.chatList.mockResolvedValue({ conversations: [] });
    refreshConversations();
    await act(async () => {});
    expect(useChatStore.getState().convs).toEqual([]);
  });
});
