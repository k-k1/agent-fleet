// The shared conversation list (useChatStore.convs) is read by the Schedules view to decide whether
// an assistant schedule's conversation still exists. api() RESOLVES an error body (a 429, a 502)
// instead of throwing, so every writer of the list has to tell it from an empty list: written as one,
// it would call every existing conversation missing.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { AssistantSection } from "./AssistantSection.tsx";
import { ConversationMenu, refreshConversations } from "./ConversationMenu.tsx";
import { useChatStore } from "./store.ts";
import { setUser } from "../../core/api/client.ts";
import { useTenantStore } from "../../core/store/tenant.ts";
import { useWorkspaceStore } from "../../core/store/workspace.ts";
import { ToastProvider } from "../../ui/ToastProvider.tsx";
import { ConfirmProvider } from "../../ui/ConfirmProvider.tsx";
import type { ConversationMeta } from "../../types/chat.ts";

const api = vi.hoisted(() => ({ chatList: vi.fn(), assistantList: vi.fn(), chatSetLock: vi.fn() }));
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

describe("conversation list and assistants across a change of user", () => {
  // As refreshWhoami does it: the scope first, then the revision the Console re-reads on.
  const signIn = (user: string) => {
    setUser(user);
    useTenantStore.setState((s) => ({ identityRev: s.identityRev + 1 }));
  };
  const later = () => {
    let answer!: (r: unknown) => void;
    return { asked: new Promise((r) => (answer = r)), answer: (r: unknown) => act(async () => answer(r)) };
  };
  const of = (title: string) => ({ conversations: [{ ...conv, title }] });
  afterEach(() => setUser(""));

  it("the rail reads both again, and drops the ones asked for the earlier user", async () => {
    setUser("first");
    api.chatList.mockResolvedValue(of("Of the first"));
    api.assistantList.mockResolvedValue({ assistants: [{ id: "a1", name: "Helper of the first", agent: "claude" }] });
    await mountSection();
    expect(useChatStore.getState().convs?.[0].title).toBe("Of the first");
    await act(async () => host.querySelector<HTMLButtonElement>(".assistant-picker-wrap button")!.click());
    const picker = () => document.querySelector(".assistant-picker")!.textContent;
    expect(picker()).toContain("Helper of the first");
    const late = later();
    const next = later();
    api.chatList.mockReturnValueOnce(late.asked);
    await act(async () => useChatStore.getState().bumpList());
    api.chatList.mockReturnValueOnce(next.asked);
    await act(async () => signIn("second"));
    expect(useChatStore.getState().convs).toBeNull();
    expect(host.textContent).not.toContain("Of the first");
    expect(picker()).not.toContain("Helper of the first");
    await late.answer(of("Of the first"));
    expect(useChatStore.getState().convs).toBeNull();
    api.assistantList.mockResolvedValue({ assistants: [] });
    await next.answer(of("Of the second"));
    expect(useChatStore.getState().convs?.[0].title).toBe("Of the second");
  });

  it("the rail drops an answer that lands between the change and the next read", async () => {
    setUser("first");
    const late = later();
    api.chatList.mockReturnValue(late.asked);
    await mountSection();
    await act(async () => setUser("second"));
    await late.answer(of("Of the first"));
    expect(useChatStore.getState().convs).toBeNull();
  });

  it("refreshConversations drops an answer asked for the earlier user", async () => {
    setUser("first");
    const late = later();
    api.chatList.mockReturnValue(late.asked);
    refreshConversations();
    setUser("second");
    await late.answer(of("Of the first"));
    expect(useChatStore.getState().convs).toBeNull();
  });

  it("a lock set while the list is not loaded does not make it an empty one", async () => {
    useChatStore.setState({ convs: null });
    api.chatSetLock.mockResolvedValue({ locked: true });
    api.chatList.mockReturnValue(new Promise(() => {}));
    host = document.body.appendChild(document.createElement("div"));
    root = createRoot(host);
    await act(async () =>
      root!.render(
        <ToastProvider>
          <ConfirmProvider>
            <ConversationMenu c={conv} open place={() => {}} onClose={() => {}} />
          </ConfirmProvider>
        </ToastProvider>,
      ),
    );
    const item = [...document.querySelectorAll<HTMLElement>(".ui-menu-item")].find((e) => e.querySelector('[class*="lock"]'))!;
    await act(async () => item.click());
    expect(api.chatSetLock).toHaveBeenCalledWith("c1", true);
    expect(useChatStore.getState().convs).toBeNull();
  });
});
