// A chat menu or dialog holds the conversation or assistant it was opened on. The rail and a chat
// tab stay on screen across a change of user or tenant (App reloads the layout only once unsaved
// editors are confirmed), so what is open there has to close with the change.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { scrollRail } from "../../test/scrollRail.ts";
import { Pane } from "../panes/Pane.tsx";
import { AssistantSection } from "./AssistantSection.tsx";
import { ChatPlan } from "./ChatPlan.tsx";
import { askUntilLeft } from "./useLeft.ts";
import { useChatStore } from "./store.ts";
import { useWorkspaceStore } from "../../core/store/workspace.ts";
import { useTenantStore } from "../../core/store/tenant.ts";
import { setFoldScope } from "../../lib/foldStore.ts";
import { ToastProvider } from "../../ui/ToastProvider.tsx";
import { ConfirmProvider, useConfirm, type ConfirmOptions } from "../../ui/ConfirmProvider.tsx";
import type { Cell, PaneView } from "../../layout/types.ts";
import type { ConversationMeta } from "../../types/chat.ts";

const api = vi.hoisted(() => ({
  chatList: vi.fn(),
  chatDelete: vi.fn(),
  chatSetPlan: vi.fn(),
  assistantList: vi.fn(),
  assistantCreate: vi.fn(),
  assistantDelete: vi.fn(),
}));
vi.mock("./api.ts", async (orig) => ({ ...(await orig<typeof import("./api.ts")>()), ...api }));
vi.mock("./ChatView.tsx", () => ({ ChatView: () => <div className="chat-stub" /> }));
vi.mock("../viewer/MarkdownView.tsx", () => ({ MarkdownView: () => <div /> }));
vi.mock("../settings/personal/offeredChatKinds.ts", () => {
  const kinds = new Set(["claude"]);
  return { useOfferedChatKinds: () => kinds, useOfferedAssistantKinds: () => kinds };
});

const conv: ConversationMeta = { id: "c1", slug: "ac1", agent: "claude", title: "Of the first", created_at: 0, updated_at: 0, message_count: 2 };
const mine = { id: "asst-1", name: "Helper of the first", agent: "claude", builtin: false };
const chatView: PaneView = {
  id: "v-chat",
  session: null,
  content: { kind: "chat", conversationId: "c1", draftAssistantId: null },
  wrap: null,
};
const cell: Cell = { id: "cell1", selectedViewId: "v-chat", views: [chatView] };
const noop = () => {};

let root: Root;
let host: HTMLDivElement;
let ask: (opts: ConfirmOptions) => Promise<boolean>;
const Grab = () => {
  ask = useConfirm();
  return null;
};

const render = async (node: React.ReactNode) => {
  await act(async () =>
    root.render(
      <ToastProvider>
        <ConfirmProvider>
          <Grab />
          {node}
        </ConfirmProvider>
      </ToastProvider>,
    ),
  );
  await act(async () => {});
};
const rail = () => render(<AssistantSection />);
const tab = () =>
  render(<Pane cell={cell} pane={chatView} sessionMeta={null} tabbed onActivate={noop} onClose={noop} onSwap={noop} onDropSplit={noop} />);

const click = (el: Element) => act(async () => void el.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true })));
const ctx = (el: Element) =>
  act(async () => void el.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 20, clientY: 20 })));
const items = () => [...document.querySelectorAll<HTMLElement>("ul.ui-menu .ui-menu-item")];
/** The rename dialog and the assistant form; a confirm has its own class. */
const modals = () => document.querySelectorAll(".ui-modal");
const confirm = () => document.querySelector(".ui-confirm");
const picker = () => host.querySelector(".assistant-picker-wrap > button")!;
const fromPicker = async (pick: () => Element) => {
  await click(picker());
  await click(pick());
};
const assistantMenu = async () => {
  await click(picker());
  await ctx(document.querySelector(".assistant-picker-row .assistant-picker-open")!);
};
const createItem = () => document.querySelector(".assistant-picker > .assistant-picker-open")!;

const changes = [
  ["user", () => setFoldScope({ user: "b@example.com" })],
  ["tenant", () => setFoldScope({ tenant: "two" })],
] as const;
const change = (to: () => void) => act(async () => to());

beforeEach(() => {
  vi.clearAllMocks();
  setFoldScope({ user: "a@example.com", tenant: "one" });
  useTenantStore.setState({ resolved: true });
  useWorkspaceStore.setState({ state: "running" });
  useChatStore.setState({ convs: [conv], titles: {} });
  api.chatList.mockResolvedValue({ conversations: [conv] });
  api.assistantList.mockResolvedValue({ assistants: [mine] });
  api.assistantDelete.mockResolvedValue({ ok: true });
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
});
afterEach(async () => {
  await act(async () => root.unmount());
  document.body.innerHTML = "";
  useChatStore.setState({ convs: null, titles: {} });
  useTenantStore.setState({ resolved: false });
  setFoldScope({ user: "", tenant: "" });
});

describe.each(changes)("on a change of %s", (_, to) => {
  const row = () => host.querySelector(".chat-row:not(.chat-row--main) .chat-open")!;
  const tabEl = () => host.querySelector(".pane-tab")!;

  it.each([
    ["rail row", rail, row],
    ["chat tab", tab, tabEl],
  ])("closes the conversation menu of the %s, and opens it again for the next", async (_where, show, on) => {
    await show();
    await ctx(on());
    expect(items().length).toBeGreaterThan(0);
    await change(to);
    expect(items()).toHaveLength(0);
    useChatStore.setState({ convs: [conv] }); // the change emptied the list
    await act(async () => {});
    await ctx(on());
    expect(items().length).toBeGreaterThan(0);
  });

  it.each([
    ["rail row", rail, row],
    ["chat tab", tab, tabEl],
  ])("closes the rename dialog opened from the %s", async (_where, show, on) => {
    await show();
    await ctx(on());
    await click(items()[1]);
    expect(document.querySelector<HTMLInputElement>(".ui-modal input")!.value).toBe("Of the first");
    await change(to);
    expect(modals()).toHaveLength(0);
  });

  it("closes the menu of an assistant", async () => {
    await rail();
    await assistantMenu();
    expect(items().length).toBeGreaterThan(0);
    await change(to);
    expect(document.querySelector("ul.ui-menu")).toBeNull();
    await assistantMenu();
    expect(items().length).toBeGreaterThan(0);
  });

  it("closes the dialog that edits an assistant", async () => {
    await rail();
    const edit = async () => {
      await assistantMenu();
      await click(items()[2]);
    };
    await edit();
    expect(modals()).toHaveLength(1);
    await change(to);
    expect(modals()).toHaveLength(0);
    await edit();
    expect(modals()).toHaveLength(1);
  });

  it("closes the dialog that creates an assistant", async () => {
    await rail();
    await fromPicker(createItem);
    expect(modals()).toHaveLength(1);
    await change(to);
    expect(modals()).toHaveLength(0);
    await fromPicker(createItem);
    expect(modals()).toHaveLength(1);
  });

  it("takes back the question whether to delete an assistant", async () => {
    await rail();
    await assistantMenu();
    await click(items()[3]);
    expect(confirm()!.textContent).toContain("Helper of the first");
    await change(to);
    expect(confirm()).toBeNull();
    expect(api.assistantDelete).not.toHaveBeenCalled();
  });

  it("takes back the question whether to clear a plan", async () => {
    await render(<ChatPlan conversationId="c1" plan="Lane A" onUpdated={noop} onClose={noop} />);
    await click(host.querySelector(".codicon-trash")!.closest("button")!);
    expect(confirm()).not.toBeNull();
    await change(to);
    expect(confirm()).toBeNull();
    expect(api.chatSetPlan).not.toHaveBeenCalled();
  });
});

it("keeps a dialog open while the member only becomes known", async () => {
  useTenantStore.setState({ resolved: false });
  await rail();
  await fromPicker(createItem);
  await change(() => setFoldScope({ user: "b@example.com" }));
  await act(async () => useTenantStore.setState({ resolved: true }));
  expect(modals()).toHaveLength(1);
});

it("does not let a save that ends after a change close the next one's dialog", async () => {
  let saved!: (r: unknown) => void;
  api.assistantCreate.mockImplementation(() => new Promise((r) => (saved = r)));
  await rail();
  await fromPicker(createItem);
  const name = document.querySelector<HTMLInputElement>(".ui-modal input")!;
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(name, "New one");
    name.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await click(document.querySelector(".ui-modal button[type=submit]")!);
  expect(api.assistantCreate).toHaveBeenCalledTimes(1);
  await change(() => setFoldScope({ user: "b@example.com" }));
  await fromPicker(createItem);
  await act(async () => saved({ id: "new" }));
  expect(modals()).toHaveLength(1);
});

describe("askUntilLeft", () => {
  it("answers no to a yes given just before the change", async () => {
    let yes!: (v: boolean) => void;
    const answer = askUntilLeft(() => new Promise((r) => (yes = r)), {});
    yes(true);
    setFoldScope({ user: "b@example.com" });
    await expect(answer).resolves.toBe(false);
  });

  it("answers as the member did when nobody else came", async () => {
    await expect(askUntilLeft(async () => true, {})).resolves.toBe(true);
    await expect(askUntilLeft(async () => false, {})).resolves.toBe(false);
  });

  it("answers the waiting caller when the dialog is taken back", async () => {
    await render(null);
    let answer!: Promise<boolean>;
    await act(async () => void (answer = askUntilLeft(ask, { title: "old" })));
    expect(confirm()).not.toBeNull();
    await change(() => setFoldScope({ user: "b@example.com" }));
    await expect(answer).resolves.toBe(false);
  });

  it("leaves a later question alone", async () => {
    await render(null);
    const abort = new AbortController();
    let first!: Promise<boolean>;
    await act(async () => void (first = ask({ title: "first", signal: abort.signal })));
    await act(async () => void ask({ title: "second" }));
    await act(async () => abort.abort());
    await expect(first).resolves.toBe(false);
    expect(confirm()!.textContent).toContain("second");
  });

  it("asks nothing with a signal that has already aborted", async () => {
    await render(null);
    const abort = new AbortController();
    abort.abort();
    await expect(ask({ title: "late", signal: abort.signal })).resolves.toBe(false);
    expect(confirm()).toBeNull();
  });
});

describe("assistant section menus under a scroll", () => {
  const closesOnScroll = async (menu: string, anchor: () => Element) => {
    expect(document.querySelector(menu)).not.toBeNull();
    await scrollRail(host, anchor(), false);
    expect(document.querySelector(menu)).not.toBeNull();
    await scrollRail(host, anchor());
    expect(document.querySelector(menu)).toBeNull();
  };
  const newChat = () => host.querySelector(".assistant-picker-wrap")!;
  const row = () => host.querySelector(".chat-row:not(.chat-row--main)")!;

  it("closes the new-chat picker when a scroll moves its button", async () => {
    await rail();
    await click(picker());
    await closesOnScroll(".assistant-picker", newChat);
  });

  it("closes an assistant's menu when a scroll moves the new-chat button", async () => {
    await rail();
    await assistantMenu();
    await closesOnScroll("body > ul.ui-menu", newChat);
  });

  it.each([
    ["right-click", () => ctx(row().querySelector(".chat-open")!)],
    ["⋯ button", () => click(row().querySelector(".chat-menu-btn")!)],
  ])("closes a conversation menu opened by %s when a scroll moves its row", async (_, open) => {
    await rail();
    await open();
    await closesOnScroll("body > ul.ui-menu", row);
  });
});
