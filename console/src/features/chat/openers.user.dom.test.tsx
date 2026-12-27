// The places that make a chat out of a text of the member's: the memo send dialog, the selection
// send dialog and translate / summarize. Another user comes while each waits for its conversation.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import type { Memo } from "../../types/memo.ts";

const api = vi.hoisted(() => ({ chatCreate: vi.fn(), chatGet: vi.fn(), chatDelete: vi.fn() }));
vi.mock("./api.ts", async (orig) => ({
  ...((await orig()) as object),
  ...api,
  assistantList: async () => ({ assistants: [{ id: "a1", name: "Helper", agent: "claude", builtin: false }] }),
}));
vi.mock("../memo/api.ts", async (orig) => ({ ...((await orig()) as object), memoList: async () => [] }));
const addedToSet = vi.hoisted(() => vi.fn());
vi.mock("../../lib/workingSetsStore.ts", async (orig) => ({ ...((await orig()) as object), autoAddToActiveWorkingSet: addedToSet }));

const { SendMemoModal } = await import("../memo/SendMemoModal.tsx");
const { SendSelectionModal } = await import("../memo/SendSelectionModal.tsx");
const { useVerbChat } = await import("../project/PathMenuItems.tsx");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
const { setTenant, setUser } = await import("../../core/api/client.ts");
const { useTenantStore } = await import("../../core/store/tenant.ts");
const { useSessionsStore } = await import("../sessions/store.ts");
const { useLayoutStore } = await import("../../layout/store.ts");
const { allPanes, freshLayout } = await import("../../layout/ops.ts");
const { cancelDirtyGuardRequest, clearDirtyRegistryForTests, currentDirtyGuardRequest, registerDirtyEditor } = await import("../editor/dirtyRegistry.ts");
const { takeChatSeed } = await import("./chatSeed.ts");
const { setLocale } = await import("../../lib/i18n/index.ts");

const TEXT = "Of the first user";
const memo = { id: "m", repo: "", category: "", kind: "text", body: TEXT, refPath: "", position: 0, createdAt: "", sentAt: "" } as unknown as Memo;
const onClose = vi.fn();

let root: Root;
let host: HTMLDivElement;
let made: (c: unknown) => void;
const settle = () => act(async () => await new Promise((r) => setTimeout(r, 5)));
const render = async (el: ReactNode) => {
  await act(async () => root.render(<ToastProvider>{el}</ToastProvider>));
  await settle();
};
const click = (el: Element | undefined | null) => act(async () => (el as HTMLElement).click());
const lastButton = () => [...document.querySelectorAll("footer button")].at(-1);

function Verb() {
  const open = useVerbChat();
  return <button type="button" onClick={() => void open("repos/x/a.md", "summarize")}>verb</button>;
}

// Each starts the action and leaves it waiting for its conversation.
const openers: Record<string, () => Promise<void>> = {
  "the memo send dialog": async () => {
    await render(<SendMemoModal memos={[memo]} onClose={onClose} onSent={() => {}} />);
    await click([...document.querySelectorAll(".memo-tgt")].find((b) => b.textContent?.includes("Helper")));
    await click(lastButton());
  },
  "the selection send dialog": async () => {
    await render(<SendSelectionModal filePath="repos/x/a.md" quote={TEXT} startLine={1} endLine={1} onClose={onClose} />);
    await click(lastButton());
  },
  "translate / summarize": async () => {
    await render(<Verb />);
    await click(host.querySelector("button"));
  },
};

beforeEach(() => {
  setLocale("en");
  localStorage.clear();
  onClose.mockClear();
  addedToSet.mockClear();
  api.chatGet.mockReset().mockResolvedValue(null);
  api.chatDelete.mockReset();
  api.chatCreate.mockReset().mockImplementation(() => new Promise((r) => (made = r)));
  useSessionsStore.setState({ sessions: [] });
  useTenantStore.setState({ resolved: true });
  setTenant("t");
  setUser("first");
  useLayoutStore.setState({ layout: freshLayout() });
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
});
afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  clearDirtyRegistryForTests();
  takeChatSeed("c1");
  setTenant("");
  setUser("");
});

const chats = () => allPanes(useLayoutStore.getState().layout).filter((p) => p.content.kind === "chat");

describe.each(Object.keys(openers))("%s", (name) => {
  it("opens the chat with the text", async () => {
    await openers[name]();
    expect(api.chatCreate).toHaveBeenCalledTimes(1);
    await act(async () => made({ id: "c1", seed: TEXT, updated_at: 1, messages: [] }));
    await settle();
    expect(chats()).toHaveLength(1);
    expect(takeChatSeed("c1")).toContain(TEXT);
    if (name === "translate / summarize") expect(addedToSet).toHaveBeenCalledWith("convs", "c1");
    else expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("opens, shows and keeps nothing for a user who came meanwhile", async () => {
    await openers[name]();
    expect(api.chatCreate).toHaveBeenCalledTimes(1);
    await act(async () => setUser("second"));
    await settle();
    expect(document.body.textContent).not.toContain(TEXT);
    expect([...document.querySelectorAll("textarea")].map((t) => t.value).join()).not.toContain(TEXT);
    if (name !== "translate / summarize") expect(onClose).toHaveBeenCalledTimes(1);
    await act(async () => made({ id: "c1", seed: TEXT, updated_at: 1, messages: [] }));
    await settle();
    expect(chats()).toHaveLength(0);
    expect(addedToSet).not.toHaveBeenCalled();
    expect(JSON.stringify({ ...localStorage })).not.toContain(TEXT);
    // Not left behind for the first user either.
    await act(async () => setUser("first"));
    expect(takeChatSeed("c1")).toBeUndefined();
  });

  it("stays as it was when the member keeps the unsaved editor", async () => {
    useLayoutStore.getState().openTarget({ content: { kind: "file", filePath: "a.txt" } } as never);
    const paneId = allPanes(useLayoutStore.getState().layout).find((p) => p.content.kind === "file")!.id;
    registerDirtyEditor({ paneId, label: "a.txt", isDirty: () => true, save: async () => true, discard: () => {} });
    await openers[name]();
    await act(async () => made({ id: "c1", seed: TEXT, updated_at: 1, messages: [] }));
    await act(async () => cancelDirtyGuardRequest(currentDirtyGuardRequest()!.id));
    await settle();
    expect(chats()).toHaveLength(0);
    expect(addedToSet).not.toHaveBeenCalled();
    expect(document.body.textContent).not.toContain("Failed");
    if (name === "translate / summarize") return;
    expect(onClose).not.toHaveBeenCalled();
    expect(document.body.textContent + [...document.querySelectorAll("textarea")].map((t) => t.value).join()).toContain(TEXT);
    expect((lastButton() as HTMLButtonElement).disabled).toBe(false);
  });

  it("goes on for the same person whose name comes late", async () => {
    setUser("");
    useTenantStore.setState({ resolved: false });
    await openers[name]();
    expect(api.chatCreate).not.toHaveBeenCalled();
    await act(async () => {
      setUser("first");
      useTenantStore.setState({ resolved: true });
    });
    await settle();
    expect(onClose).not.toHaveBeenCalled();
    await act(async () => made({ id: "c1", seed: TEXT, updated_at: 1, messages: [] }));
    await settle();
    expect(takeChatSeed("c1")).toContain(TEXT);
  });
});
