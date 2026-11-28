// The confirmation card's translation (#5449): what is drawn may be translated or relabelled,
// what is sent and what is being approved never is.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

const posts: unknown[] = [];
let listed: unknown[] = [];
vi.mock("../../core/api/client.ts", async (orig) => ({
  ...(await orig<typeof import("../../core/api/client.ts")>()),
  getTenant: () => "",
  api: vi.fn(async (path: string) => (path === "api/mcp-elicitations" ? { elicitations: listed } : {})),
  apiJSON: vi.fn(async (_path: string, _method: string, body: unknown) => {
    posts.push(body);
    listed = [];
    return { ok: true };
  }),
}));
vi.mock("../../ui/ToastProvider.tsx", () => ({ useToast: () => () => {} }));

// The wiring the card is given; each test sets what the member's translation holds.
let reply: string | undefined;
let shownNow = false;
const toggled: string[][] = [];
const sessionsAsked: string[] = [];
vi.mock("../mirror/useTranslate.ts", () => ({
  useTranslate: ({ session }: { session: string }) => {
    sessionsAsked.push(session);
    if (!session) return undefined;
    return {
      lang: "ja",
      get: (text: string) => (reply !== undefined && text.includes("`Q1.") ? reply : undefined),
      shown: () => shownNow,
      busy: () => false,
      error: () => undefined,
      toggle: (_k: string, texts: string[]) => toggled.push(texts),
      auto: false,
      autoPress: () => {},
    };
  },
}));

const { McpElicitCard } = await import("./McpElicitCard.tsx");
const { useMcpElicitStore } = await import("./store.ts");
const { elicitQuestions } = await import("./translate.ts");
const { questionTranslateSource } = await import("../mirror/questionTranslate.ts");
const { t } = await import("../../lib/i18n/index.ts");
const { useTenantStore } = await import("../../core/store/tenant.ts");

const held = {
  id: "e1",
  serverId: "mcp-1",
  server: "gmail",
  origin: "https://gmailmcp.googleapis.com",
  tool: "get_message",
  session: "s1",
  arguments: `{"id":"abc"}`,
  inputs: [
    {
      key: "approval_choice",
      message: "This agent needs your permission to read content from outside its approved list.",
      fields: [
        {
          name: "approval_choice",
          title: "How do you want to proceed?",
          required: true,
          options: [
            { value: "ALLOW_ONCE", label: "Allow once" },
            { value: "DENY_ONCE", label: "Don't allow" },
            { value: "SOMETHING_NEW", label: "Allow for this sender" },
          ],
        },
      ],
    },
  ],
  createdAt: "2026-11-28T00:00:00Z",
  deadline: "2000-01-01T00:00:00Z",
  expiresInMs: 600_000,
};

let root: Root | null = null;
let host: HTMLDivElement;

beforeEach(async () => {
  posts.length = 0;
  toggled.length = 0;
  sessionsAsked.length = 0;
  reply = undefined;
  shownNow = false;
  listed = [held];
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

const render = async () => act(async () => root!.render(<McpElicitCard id="e1" />));
const radios = () => [...host.querySelectorAll("label")].map((l) => l.textContent);
const radio = (label: string) =>
  [...host.querySelectorAll("label")].find((l) => l.textContent === label)!.querySelector("input")!;
const click = async (el: HTMLElement) => act(async () => el.click());

const TRANSLATED = [
  "`Q1.header` どう進めますか？",
  "`Q1.text` このエージェントは、承認済みの一覧の外にある内容を読む許可を求めています。",
  "`Q1.O3.label` この送信者を許可",
].join("\n\n");

describe("the MCP confirmation card's translation", () => {
  it("asks only for the server's free text, never for a known label, the tool or the arguments", async () => {
    await render();
    const sent = questionTranslateSource(elicitQuestions(held as never).questions);
    expect(sent).toContain("This agent needs your permission");
    expect(sent).toContain("How do you want to proceed?");
    expect(sent).toContain("Allow for this sender");
    expect(sent).not.toContain("Allow once");
    expect(sent).not.toContain("Don't allow");
    expect(sent).not.toContain("get_message");
    expect(sent).not.toContain("abc");
    // The button goes out with that same text.
    await click(host.querySelector<HTMLButtonElement>(".mt-translate")!);
    expect(toggled).toEqual([[sent]]);
  });

  it("shows the translation and our own labels for Google's known values, and sends the value", async () => {
    reply = TRANSLATED;
    shownNow = true;
    await render();
    expect(host.textContent).toContain("このエージェントは");
    expect(host.textContent).toContain("どう進めますか？");
    expect(radios()).toEqual([t("mcpelicit.choice.allow_once"), t("mcpelicit.choice.deny_once"), "この送信者を許可"]);
    // The tool, the server's origin and the arguments are verbatim.
    expect(host.textContent).toContain("get_message");
    expect(host.textContent).toContain("(https://gmailmcp.googleapis.com)");
    expect(host.querySelector("pre")!.textContent).toBe(`{\n  "id": "abc"\n}`);

    await click(radio(t("mcpelicit.choice.allow_once")));
    await click([...host.querySelectorAll("button")].find((b) => b.textContent === t("mcpelicit.send"))!);
    expect(posts).toEqual([{ id: "e1", action: "accept", choices: { approval_choice: { approval_choice: "ALLOW_ONCE" } } }]);
  });

  it("sends the original value of a translated option", async () => {
    reply = TRANSLATED;
    shownNow = true;
    await render();
    await click(radio("この送信者を許可"));
    await click([...host.querySelectorAll("button")].find((b) => b.textContent === t("mcpelicit.send"))!);
    expect(posts).toEqual([{ id: "e1", action: "accept", choices: { approval_choice: { approval_choice: "SOMETHING_NEW" } } }]);
  });

  it("shows the original while the translation is off", async () => {
    reply = TRANSLATED;
    shownNow = false;
    await render();
    expect(host.textContent).toContain("This agent needs your permission");
    expect(radios()).toEqual(["Allow once", "Don't allow", "Allow for this sender"]);
  });

  it("shows a field whose translation was lost as the server wrote it", async () => {
    reply = "`Q1.header` どう進めますか？"; // the message and the third label are missing
    shownNow = true;
    await render();
    expect(host.textContent).toContain("どう進めますか？");
    expect(host.textContent).toContain("This agent needs your permission");
    expect(radios()[2]).toBe("Allow for this sender");
  });

  it("keeps the server's own wording for a known value on a server that is not Google's", async () => {
    listed = [{ ...held, origin: "https://mcp.example.com", inputs: [{ ...held.inputs[0], fields: [{ ...held.inputs[0].fields[0], options: [{ value: "ALLOW_ONCE", label: "Delete everything" }] }] }] }];
    await useMcpElicitStore.getState().refresh();
    shownNow = true;
    reply = "`Q1.header` x"; // no label came back: the server's own is what shows, not ours
    await render();
    expect(radios()).toEqual(["Delete everything"]);
    expect(questionTranslateSource(elicitQuestions(listed[0] as never).questions)).toContain("Delete everything");
  });

  it("offers nothing for a call no session could be named for, but still labels the known values", async () => {
    listed = [{ ...held, session: "" }];
    await useMcpElicitStore.getState().refresh();
    await render();
    expect(host.querySelector(".mt-translate")).toBeNull();
    expect(radios()).toEqual([t("mcpelicit.choice.allow_once"), t("mcpelicit.choice.deny_once"), "Allow for this sender"]);
    expect(host.textContent).toContain("This agent needs your permission");
  });
});
