// Two cards of one call's text, mounted together against the REAL translation store (the other
// card tests mock useTranslate): a held translation must come up on both, whichever order the
// effects run in and however late the held list arrives.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

let entries: Record<string, string> = {};
let listed: unknown[] = [];
vi.mock("../../core/api/client.ts", async (orig) => ({
  ...(await orig<typeof import("../../core/api/client.ts")>()),
  getTenant: () => "",
  api: vi.fn(async (path: string) => {
    if (path === "api/mcp-elicitations") return { elicitations: listed };
    if (path.includes("/translations")) return { entries };
    return {};
  }),
  apiJSON: vi.fn(async () => ({ ok: true })),
}));
vi.mock("../../ui/ToastProvider.tsx", () => ({ useToast: () => () => {} }));

const { McpElicitCard } = await import("./McpElicitCard.tsx");
const { useMcpElicitStore } = await import("./store.ts");
const { elicitQuestions, HEAD } = await import("./translate.ts");
const { questionTranslateSource } = await import("../mirror/questionTranslate.ts");
const { translateHash } = await import("../mirror/translate.ts");
const { setSettings } = await import("../../lib/settings.ts");
const { useTenantStore } = await import("../../core/store/tenant.ts");

const card = (id: string) => ({
  id,
  serverId: "mcp-1",
  server: "gmail",
  origin: "https://gmailmcp.googleapis.com",
  tool: "get_message",
  session: "s-shared",
  arguments: `{"id":"abc"}`,
  inputs: [
    {
      key: "k",
      message: "This agent needs your permission.",
      fields: [{ name: "f", title: "How?", required: true, options: [{ value: "SOMETHING_NEW", label: "Allow for this sender" }] }],
    },
  ],
  createdAt: "2026-11-28T00:00:00Z",
  deadline: "2000-01-01T00:00:00Z",
  expiresInMs: 600_000,
});

let root: Root | null = null;
let host: HTMLDivElement;
beforeEach(async () => {
  setSettings({ outputLanguage: "ja", mirrorTranslateEnabled: true, mirrorAutoTranslate: false });
  listed = [card("a"), card("b")];
  const source = questionTranslateSource(elicitQuestions(card("a") as never).questions, HEAD);
  entries = { [translateHash(source)]: "`Q1.header` どう？\n\n`Q1.text` 許可が必要です。\n\n`Q1.O1.label` この送信者を許可" };
  useTenantStore.setState({ resolved: true });
  useMcpElicitStore.getState().reset();
  await useMcpElicitStore.getState().refresh();
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root?.unmount());
  host.remove();
});

describe("a held translation on two cards of the same text", () => {
  it("shows the translation on both, though the held list arrives after they mount", async () => {
    await act(async () => {
      root!.render(
        <>
          <McpElicitCard id="a" />
          <McpElicitCard id="b" />
        </>,
      );
    });
    const cards = [...host.querySelectorAll(".mcp-elicit")];
    expect(cards).toHaveLength(2);
    for (const c of cards) {
      expect(c.textContent).toContain("許可が必要です。");
      expect(c.textContent).not.toContain("This agent needs your permission.");
    }
  });
});
