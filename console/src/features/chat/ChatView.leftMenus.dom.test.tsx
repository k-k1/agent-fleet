// A chat tab's own menus and questions, on a change of user: the link menus sit around the view
// that is keyed by the user, and a confirmation is drawn by the app, outside both.
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

const api = vi.hoisted(() => ({ chatGet: vi.fn(), chatCompact: vi.fn(), assistantGet: vi.fn() }));
vi.mock("./api.ts", async (orig) => ({ ...((await orig()) as object), ...api }));
vi.mock("../settings/personal/offeredChatKinds.ts", () => {
  const kinds = new Set(["claude"]);
  return { useOfferedChatKinds: () => kinds, useOfferedAssistantKinds: () => kinds };
});
// A message body that opens the path menu, as a file link in it does.
vi.mock("./parts/ChatMarkdown.tsx", async (orig) => {
  const { usePathLinkMenu } = await import("../viewer/PathLinkMenu.tsx");
  const Body = () => {
    const open = usePathLinkMenu();
    return (
      <button type="button" className="path-link" onClick={() => open!({ path: "of-the-first.md", type: "file" }, 1, 1)}>
        link
      </button>
    );
  };
  return { ...((await orig()) as object), ChatMarkdown: Body };
});

const { ChatView } = await import("./ChatView.tsx");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
const { ConfirmProvider } = await import("../../ui/ConfirmProvider.tsx");
const { setTenant, setUser } = await import("../../core/api/client.ts");
const { useTenantStore } = await import("../../core/store/tenant.ts");
const { useWorkspaceStore } = await import("../../core/store/workspace.ts");

const conv = {
  id: "c1",
  agent: "claude",
  assistant_id: "a1",
  title: "c1",
  created_at: 1,
  updated_at: 1,
  messages: [{ role: "user", content: "See the file", ts: 1 }],
  context: { tokens: 10, window: 100 },
};

let root: Root;
let host: HTMLDivElement;
const settle = () => act(async () => await new Promise((r) => setTimeout(r, 10)));
const click = (el: Element) => act(async () => (el as HTMLElement).click());
const signIn = async (user: string) => {
  await act(async () => setUser(user));
  await settle();
};

beforeEach(async () => {
  localStorage.clear();
  api.chatGet.mockReset().mockResolvedValue(conv);
  api.chatCompact.mockReset().mockResolvedValue(conv);
  api.assistantGet.mockReset().mockResolvedValue({ id: "a1", name: "a1", agent: "claude" });
  useWorkspaceStore.setState({ state: "running" });
  useTenantStore.setState({ resolved: true, whoami: null });
  setTenant("t");
  setUser("first");
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
  await act(async () =>
    root.render(
      <ToastProvider>
        <ConfirmProvider>
          <ChatView conversationId="c1" draftAssistantId={null} paneId="p0" active />
        </ConfirmProvider>
      </ToastProvider>,
    ),
  );
  await settle();
});
afterEach(async () => {
  await act(async () => root.unmount());
  document.body.innerHTML = "";
  setTenant("");
  setUser("");
});

it("closes the menu of a link in a message", async () => {
  await click(host.querySelector(".path-link")!);
  expect(document.querySelector("ul.files-ctxmenu")).not.toBeNull();
  await signIn("second");
  expect(document.querySelector("ul.files-ctxmenu")).toBeNull();
});

it("takes back the question whether to compact", async () => {
  await click(host.querySelector("button.cb-action")!);
  expect(document.querySelector(".ui-confirm")).not.toBeNull();
  await signIn("second");
  expect(document.querySelector(".ui-confirm")).toBeNull();
  expect(api.chatCompact).not.toHaveBeenCalled();
});
