// What is in a chat's composer, and what a turn said, belongs to one user in one tenant. The pane can stay on screen across
// a change of either (App reloads the layout only once unsaved editors are confirmed), so these
// change the user and nothing else.
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

const api = vi.hoisted(() => ({
  chatGet: vi.fn(),
  chatCreate: vi.fn(),
  chatStream: vi.fn(),
  chatPasteImage: vi.fn(),
  chatCompact: vi.fn(),
  chatSetAgent: vi.fn(),
  chatRefreshPlan: vi.fn(),
  assistantGet: vi.fn(),
}));
vi.mock("./api.ts", async (orig) => ({ ...((await orig()) as object), ...api }));
const startTts = vi.hoisted(() => vi.fn());
vi.mock("./tts.ts", async (orig) => ({ ...((await orig()) as object), startTts }));
vi.mock("../settings/personal/offeredChatKinds.ts", () => {
  const kinds = new Set(["claude", "codex"]);
  return { useOfferedChatKinds: () => kinds, useOfferedAssistantKinds: () => kinds };
});
vi.mock("../../ui/ToastProvider.tsx", () => ({ useToast: () => () => {} }));
vi.mock("../../ui/ConfirmProvider.tsx", () => ({ useConfirm: () => () => Promise.resolve(true) }));

const { ChatView } = await import("./ChatView.tsx");
const { useChatStore } = await import("./store.ts");
const { setSetting } = await import("../../lib/settings.ts");
const { setChatSeed } = await import("./chatSeed.ts");
const { setTenant, setUser } = await import("../../core/api/client.ts");
const { getFoldScopeRev } = await import("../../lib/foldStore.ts");
const { useTenantStore } = await import("../../core/store/tenant.ts");
const { useWorkspaceStore } = await import("../../core/store/workspace.ts");
const { useLayoutStore } = await import("../../layout/store.ts");
const { allPanes, freshLayout } = await import("../../layout/ops.ts");

const conv = (id: string) => ({ id, agent: "claude", assistant_id: "a1", title: id, created_at: 1, updated_at: 1, messages: [] });

let root: Root;
let host: HTMLDivElement;
const settle = () => act(async () => await new Promise((r) => setTimeout(r, 10)));
const show = async (target: { conversationId?: string; draftAssistantId?: string }) => {
  await act(async () => root.render(<ChatView conversationId={target.conversationId ?? null} draftAssistantId={target.draftAssistantId ?? null} paneId="p0" active />));
  await settle();
};
const box = () => host.querySelector("textarea")!;
const type = async (text: string) => {
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(box(), text);
    box().dispatchEvent(new Event("input", { bubbles: true }));
  });
};
const signIn = async (user: string) => {
  await act(async () => setUser(user));
  await settle();
};
const send = () => act(async () => host.querySelector<HTMLButtonElement>("button.chat-send")!.click());
const paste = (images: number) => {
  const items = Array.from({ length: images }, () => ({ kind: "file", type: "image/png", getAsFile: () => new File(["x"], "a.png", { type: "image/png" }) }));
  return Object.assign(new Event("paste", { bubbles: true, cancelable: true }), { clipboardData: { items } });
};
/** The keys a text is stored under. */
const stored = (text: string) => Object.entries({ ...localStorage }).filter(([, v]) => String(v).includes(text)).map(([k]) => k);

beforeEach(() => {
  localStorage.clear();
  for (const f of Object.values(api)) f.mockReset();
  api.chatGet.mockImplementation(async (id: string) => conv(id));
  api.chatStream.mockResolvedValue(undefined);
  api.assistantGet.mockImplementation(async (id: string) => ({ id, name: id, agent: "claude", builtin: id === "af" }));
  useWorkspaceStore.setState({ state: "running" });
  useTenantStore.setState({ resolved: true, whoami: null });
  setTenant("t");
  setUser("first");
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
});
afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  setTenant("");
  setUser("");
});

it("does not show a seed the chat took to the next user, and keeps it for the first", async () => {
  setChatSeed("c1", "Of the first");
  await show({ conversationId: "c1" });
  expect(box().value).toBe("Of the first");
  await signIn("second");
  expect(box().value).toBe("");
  await type("Of the second");
  expect(stored("Of the first").every((k) => k.includes('"first"'))).toBe(true);
  expect(stored("Of the second").every((k) => k.includes('"second"'))).toBe(true);
  await signIn("first");
  expect(box().value).toBe("Of the first");
});

it("does not show a typed draft in another tenant, nor after it was stored and the chat reopened", async () => {
  await show({ conversationId: "c1" });
  await type("Only here");
  await act(async () => setTenant("u"));
  await settle();
  expect(box().value).toBe("");
  await show({ conversationId: "c2" });
  await show({ conversationId: "c1" });
  expect(box().value).toBe("");
  await act(async () => setTenant("t"));
  await settle();
  expect(box().value).toBe("Only here");
});

it("sends nothing and promotes no pane when another user came while the conversation was made", async () => {
  useLayoutStore.setState({ layout: freshLayout() });
  const before = useLayoutStore.getState().layout;
  let made!: (c: unknown) => void;
  api.chatCreate.mockImplementation(() => new Promise((r) => (made = r)));
  await show({ draftAssistantId: "a1" });
  await type("Of the first");
  await send();
  expect(api.chatCreate).toHaveBeenCalledTimes(1);
  await signIn("second");
  await act(async () => made(conv("c-new")));
  await settle();
  expect(api.chatStream).not.toHaveBeenCalled();
  expect(allPanes(useLayoutStore.getState().layout)).toEqual(allPanes(before));
  expect(box().value).toBe("");
  await signIn("first");
  expect(box().value).toBe("Of the first");
});

it("sends nothing when another user came right after the conversation was made", async () => {
  let made!: (c: unknown) => void;
  api.chatCreate.mockImplementation(() => new Promise((r) => (made = r)));
  await show({ draftAssistantId: "a1" });
  await type("Of the first");
  await send();
  await act(async () => {
    made(conv("c-new"));
    queueMicrotask(() => setUser("second")); // the pane has the conversation, and the send has yet to go on
  });
  await settle();
  expect(api.chatStream).not.toHaveBeenCalled();
});

it("leaves neither the conversation nor a pasted image on screen for the next user", async () => {
  URL.createObjectURL = () => "blob:x";
  URL.revokeObjectURL = () => {};
  api.chatGet.mockResolvedValueOnce({ ...conv("c1"), messages: [{ role: "user", content: "Said by the first", ts: 1 }] });
  api.chatPasteImage.mockResolvedValue({ status: 200, path: "/p/a.png", name: "a.png" });
  await show({ conversationId: "c1" });
  await act(async () => void box().dispatchEvent(paste(1)));
  await settle();
  expect(host.textContent).toContain("Said by the first");
  expect(host.querySelector('img[src="blob:x"]')).not.toBeNull();
  api.chatGet.mockResolvedValue({ error: { code: "chat_conversation_not_found", status: 404 } });
  await signIn("second");
  expect(host.textContent).not.toContain("Said by the first");
  expect(host.querySelector('img[src="blob:x"]')).toBeNull();
  expect(box().disabled).toBe(true);
});

it("keeps what was typed when a pasted image turns a draft pane into its conversation", async () => {
  useLayoutStore.setState({ layout: freshLayout() });
  useLayoutStore.getState().openTarget({ content: { kind: "chat", conversationId: null, draftAssistantId: "a1" } });
  const pane = () => {
    const { id, content } = allPanes(useLayoutStore.getState().layout).find((p) => p.content.kind === "chat")!;
    if (content.kind !== "chat") throw new Error("not a chat");
    return { id, content };
  };
  const paneId = pane().id;
  function Host() {
    useLayoutStore((s) => s.layout);
    const { conversationId, draftAssistantId } = pane().content;
    return <ChatView conversationId={conversationId ?? null} draftAssistantId={draftAssistantId ?? null} paneId={paneId} active />;
  }
  api.chatCreate.mockResolvedValue(conv("c-new"));
  api.chatPasteImage.mockImplementation(() => new Promise(() => {}));
  await act(async () => root.render(<Host />));
  await settle();
  await type("Half a sentence");
  await act(async () => void box().dispatchEvent(paste(1)));
  await settle();
  expect(pane().content.conversationId).toBe("c-new");
  expect(box().value).toBe("Half a sentence");
  expect(stored("Half a sentence")).toEqual(['af.chat-draft.["first","t","conv","c-new"]']);
});

it("uploads no further image once another user came", async () => {
  await show({ conversationId: "c1" });
  let up!: (r: unknown) => void;
  api.chatPasteImage.mockImplementation(() => new Promise((r) => (up = r)));
  await act(async () => void box().dispatchEvent(paste(2)));
  expect(api.chatPasteImage).toHaveBeenCalledTimes(1);
  await signIn("second");
  await act(async () => up({ status: 500 }));
  await settle();
  expect(api.chatPasteImage).toHaveBeenCalledTimes(1);
});

it("takes over a draft of the old key once the server gave the member the conversation", async () => {
  localStorage.setItem("af.chat-draft.c1", "From before");
  let answer!: (c: unknown) => void;
  api.chatGet.mockImplementation(() => new Promise((r) => (answer = r)));
  await show({ conversationId: "c1" });
  expect(box().value).toBe("");
  await act(async () => answer(conv("c1")));
  await settle();
  expect(box().value).toBe("From before");
  expect(localStorage.getItem("af.chat-draft.c1")).toBeNull();
  await signIn("second");
  expect(box().value).toBe("");
});

it("does not take over a draft of the old key for a conversation that is refused", async () => {
  localStorage.setItem("af.chat-draft.c1", "From before");
  api.chatGet.mockResolvedValue({ error: { code: "chat_conversation_not_found", status: 404 } });
  await show({ conversationId: "c1" });
  expect(box().value).toBe("");
  expect(stored("From before")).toEqual(["af.chat-draft.c1"]);
});

it("does not take over a draft of the old key when the answer comes after a change of user", async () => {
  localStorage.setItem("af.chat-draft.c1", "From before");
  const answers: ((c: unknown) => void)[] = [];
  api.chatGet.mockImplementation(() => new Promise((r) => answers.push(r)));
  await show({ conversationId: "c1" });
  await act(async () => {
    answers[0](conv("c1"));
    setUser("second"); // before the answer is read, and before React draws the change
  });
  await settle();
  expect(box().value).toBe("");
  expect(stored("From before")).toEqual(["af.chat-draft.c1"]);
});

it("keeps a seed over a draft of the old key, which does not come back later", async () => {
  localStorage.setItem("af.chat-draft.c1", "From before");
  setChatSeed("c1", "Seeded");
  await show({ conversationId: "c1" });
  expect(box().value).toBe("Seeded");
  expect(stored("From before")).toEqual([]);
  expect(stored("Seeded")).toEqual(['af.chat-draft.["first","t","conv","c1"]']);
});

it("takes over the old draft for an assistant of the member's own, and not for a built-in one", async () => {
  localStorage.setItem("af.chat-draft.asst.a1", "To mine");
  localStorage.setItem("af.chat-draft.asst.af", "To the built-in one");
  await show({ draftAssistantId: "a1" });
  expect(box().value).toBe("To mine");
  await show({ draftAssistantId: "af" });
  expect(box().value).toBe("");
  expect(stored("To the built-in one")).toEqual(["af.chat-draft.asst.af"]);
});

it("lets nothing be typed before the member is known", async () => {
  setUser("");
  useTenantStore.setState({ resolved: false });
  await show({ conversationId: "c1" });
  expect(box().disabled).toBe(true);
  await act(async () => {
    setUser("first");
    useTenantStore.setState({ resolved: true });
  });
  await settle();
  expect(box().disabled).toBe(false);
});

it("stores nothing for a member without a name, and does not carry the text to another chat", async () => {
  setUser("");
  await show({ conversationId: "c1" });
  await type("Of nobody");
  expect(stored("Of nobody")).toEqual([]);
  await show({ conversationId: "c2" });
  expect(box().value).toBe("");
  await type("Of nobody");
  await show({ draftAssistantId: "a1" });
  expect(box().value).toBe("");
});

it("stores the draft of the fixed user of a deployment without a login", async () => {
  setUser("");
  useTenantStore.setState({ whoami: { auth_mode: "dev", resolved_user: "me" } as never });
  await show({ conversationId: "c1" });
  await type("Kept");
  await show({ conversationId: "c2" });
  expect(box().value).toBe("");
  await show({ conversationId: "c1" });
  expect(box().value).toBe("Kept");
});

type Turn = import("./api.ts").ChatStreamHandlers;
const REFUSED = { error: { code: "chat_conversation_not_found", status: 404 } };
const answered = (text: string) => ({ ...conv("c1"), updated_at: 2, messages: [{ role: "user" as const, content: "Asked by the first", ts: 1 }, { role: "assistant" as const, content: text, ts: 2 }] });
/** Sends a message in c1 and hands over the stream, which stays open until end(). */
const startTurn = async () => {
  let turn!: Turn;
  let end!: () => void;
  api.chatStream.mockImplementation((_id: string, _text: string, h: Turn) => {
    turn = h;
    return new Promise<void>((r) => (end = r));
  });
  await show({ conversationId: "c1" });
  await type("Asked by the first");
  await send();
  expect(api.chatStream).toHaveBeenCalledTimes(1);
  return { turn, end: () => act(async () => end()) };
};

it("does not show a turn that finished in this tab to the next user", async () => {
  const { turn, end } = await startTurn();
  await act(async () => turn.onDone!(answered("Told to the first") as never));
  await end();
  expect(host.textContent).toContain("Told to the first");
  api.chatGet.mockResolvedValue(REFUSED);
  await signIn("second");
  expect(host.textContent).not.toContain("by the first");
  expect(host.textContent).not.toContain("to the first");
});

it.each([
  ["user", () => setUser("second")],
  ["tenant", () => setTenant("u")],
])("shows nothing of a turn that goes on after the %s changed, and reads none of it out", async (_what, change) => {
  setSetting("ttsEnabled", true);
  startTts.mockReturnValue({ push: () => {}, flush: () => {}, stop: () => {} });
  try {
    const { turn, end } = await startTurn();
    await act(async () => turn.onDelta!("Half of it"));
    expect(host.textContent).toContain("Half of it");
    api.chatGet.mockResolvedValue(REFUSED);
    await act(async () => change());
    await settle();
    expect(host.textContent).not.toContain("Half of it");
    startTts.mockClear();
    await act(async () => {
      turn.onDelta!(", and more");
      turn.onStep!({ text: "Looked at a file" } as never);
      turn.onDelta!("The rest");
    });
    expect(host.textContent).not.toMatch(/Half of it|and more|Looked at|The rest/);
    await act(async () => turn.onDone!(answered("Told to the first") as never));
    await end();
    await settle();
    expect(host.textContent).not.toContain("to the first");
    expect(host.textContent).not.toContain("by the first");
    const { busy, live, snapshots } = useChatStore.getState();
    expect([busy, live, snapshots]).toEqual([{}, {}, {}]);
    expect(startTts).not.toHaveBeenCalled();
  } finally {
    setSetting("ttsEnabled", false);
  }
});

it("still hands a turn to the pane that is opened again by the same user", async () => {
  const { turn, end } = await startTurn();
  await show({ conversationId: "c2" });
  await act(async () => turn.onDelta!("Half of it"));
  await show({ conversationId: "c1" });
  expect(host.textContent).toContain("Half of it");
  await act(async () => turn.onDone!(answered("Told to the first") as never));
  await end();
  expect(host.textContent).toContain("Told to the first");
});

const press = async (find: () => Element | null | undefined) => {
  await act(async () => (find() as HTMLElement).click());
  await settle();
};
it.each([
  ["a compaction", api.chatCompact, () => press(() => host.querySelector(".cb-action"))],
  ["a switch of the agent", api.chatSetAgent, async () => {
    await press(() => host.querySelector(".chat-agent-caret")!.closest("button"));
    await press(() => document.querySelector('.chat-agent-menu [aria-checked="false"]'));
  }],
  ["a new plan", api.chatRefreshPlan, async () => {
    await press(() => host.querySelector(".codicon-checklist")!.closest("button"));
    await press(() => host.querySelector(".chat-plan .cp-btn"));
  }],
])("keeps the result of %s from the next user, whose own turn goes on", async (_what, call, start) => {
  let answer!: (c: unknown) => void;
  call.mockImplementation(() => new Promise((r) => (answer = r)));
  api.chatGet.mockResolvedValue({ ...conv("c1"), context: { tokens: 10, read: 10 } });
  await show({ conversationId: "c1" });
  await start();
  expect(call).toHaveBeenCalledTimes(1);
  api.chatGet.mockResolvedValue(REFUSED);
  await signIn("second");
  // The second user's own turn in a conversation of the same id.
  await act(async () => useChatStore.getState().markBusy("c1", true, getFoldScopeRev()));
  await act(async () => answer(answered("Told to the first")));
  await settle();
  expect(host.textContent).not.toContain("to the first");
  expect([useChatStore.getState().busy, useChatStore.getState().snapshots]).toEqual([{ c1: true }, {}]);
});
