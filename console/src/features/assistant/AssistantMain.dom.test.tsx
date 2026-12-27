// The main conversation (ADR 0159): it never reads as "nothing to do" where something was not read,
// an old message follows the present state, and nothing is sent by opening or typing.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import type { Fact, MainView } from "./api.ts";

const calls: { url: string; body: unknown }[] = [];
let answer: () => Response | Promise<Response>;
const json = (v: unknown, status = 200) => new Response(JSON.stringify(v), { status, headers: { "Content-Type": "application/json" } });
vi.stubGlobal(
  "fetch",
  vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input);
    calls.push({ url, body: init?.body ? JSON.parse(String(init.body)) : undefined });
    if (url.includes("api/assistant/main")) return answer();
    if (url.includes("api/chat/conversations")) return json({ id: "c1" });
    return json({});
  }),
);
Element.prototype.scrollIntoView = vi.fn();

const openChat = vi.fn();
vi.mock("../chat/open.ts", () => ({ openChat: (...a: unknown[]) => openChat(...a) }));
const openSessionByName = vi.fn();
vi.mock("../sessions/open.ts", () => ({ openSessionByName: (n: string) => openSessionByName(n) }));

const { AssistantMain } = await import("./AssistantMain.tsx");
const { useWorkspaceStore } = await import("../../core/store/workspace.ts");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
const { setLocale } = await import("../../lib/i18n/index.ts");

const at = "2026-12-27T00:00:00Z";
const fact = (over: Partial<Fact> = {}): Fact => ({
  key: "session:s1", version: "1", kind: "session", reasons: ["question"], title: "Fix login",
  sessions: [{ name: "s1", display: "Fix login" }], since: at, observedAt: at, seen: "now", ...over,
});
const sources = [{ name: "sessions", read: true, observedAt: at }];
const view = (over: Partial<MainView> = {}): MainView => ({
  workspace: "read", collectedAt: at, facts: [fact()], sources,
  messages: [{ id: "m1", kind: "summary", at, day: "2026-12-27", facts: [fact()], more: 0 }], readTo: "", ...over,
});

let root: Root;
let host: HTMLDivElement;
const settle = async () => {
  for (let i = 0; i < 5; i++) await act(async () => await new Promise((r) => setTimeout(r, 0)));
};
const mount = async (v: MainView | (() => Response | Promise<Response>)) => {
  answer = typeof v === "function" ? v : () => json(v);
  await act(async () => root.render(<ToastProvider><AssistantMain /></ToastProvider>));
  await settle();
};
const button = (text: string) => [...host.querySelectorAll("button")].find((b) => b.textContent?.includes(text))!;
const press = async (text: string) => {
  await act(async () => button(text).click());
  await settle();
};

beforeEach(() => {
  setLocale("en");
  localStorage.clear();
  calls.length = 0;
  openChat.mockClear();
  openSessionByName.mockClear();
  useWorkspaceStore.setState({ state: "running" });
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
});
afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  setLocale("ja");
});

describe("the main conversation", () => {
  it("shows a proposal, opens its session on a press, and marks the message as read", async () => {
    await mount(view());
    expect(host.textContent).toContain("One thing is waiting for you.");
    expect(host.textContent).toContain("Waits for your answer to a question");
    expect(calls.find((c) => c.url.includes("assistant/read"))?.body).toEqual({ id: "m1" });
    expect(openSessionByName).not.toHaveBeenCalled();
    await press("Open session");
    expect(openSessionByName).toHaveBeenCalledWith("s1");
  });

  it("marks a message that loaded in a hidden tab only once it is looked at", async () => {
    const hidden = vi.spyOn(document, "hidden", "get").mockReturnValue(true);
    await mount(view());
    expect(calls.some((c) => c.url.includes("assistant/read"))).toBe(false);
    hidden.mockReturnValue(false);
    await act(async () => document.dispatchEvent(new Event("visibilitychange")));
    await settle();
    expect(calls.some((c) => c.url.includes("assistant/read"))).toBe(true);
    hidden.mockRestore();
  });

  it("starts at the first unread message", async () => {
    const m = view().messages![0];
    await mount(view({ messages: [m, { ...m, id: "m2" }, { ...m, id: "m3" }], readTo: "m1" }));
    const mark = host.querySelector("[data-new]")!;
    expect([...mark.parentElement!.children].indexOf(mark)).toBe(1);
    expect(mark.textContent).toContain("New messages");
  });

  it("follows the present state of what a message named", async () => {
    await mount(view({ facts: [fact({ version: "2", reasons: ["turn_failed"], sessions: [{ name: "s2", display: "" }] })] }));
    expect(host.textContent).toContain("This has changed since. Now: Its last turn failed");
    await press("Open session");
    expect(openSessionByName).toHaveBeenCalledWith("s2");
  });

  it("drops the action of what ended, and does not call unread things ended", async () => {
    await mount(view({ facts: [] }));
    expect(host.textContent).toContain("This no longer waits.");
    expect(button("Open session")).toBeUndefined();
    answer = () => json(view({ facts: [], sources: [{ ...sources[0], read: false }] }));
    await act(async () => host.querySelector<HTMLButtonElement>('button[aria-label="Collect the present state again"]')!.click());
    await settle();
    expect(host.textContent).toContain("Its present state could not be read.");
  });

  it("names what could not be read instead of a quiet day", async () => {
    await mount(view({ facts: [], sources: [{ ...sources[0], read: false }], messages: [{ id: "m1", kind: "summary", at, day: "d", facts: [], unread: ["sessions"] }] }));
    expect(host.textContent).toContain("In what could be read, nothing is waiting for you.");
    expect(host.textContent).toContain("Could not be read: sessions");
    await press("To do");
    expect(host.textContent).toContain("In what could be read, nothing is waiting.");
    expect(host.textContent).toContain("Not fully known: sessions");
  });

  it("shows what is known while the workspace is stopped, without a claim about the rest", async () => {
    useWorkspaceStore.setState({ state: "stopped" });
    await mount(view({ workspace: "stopped", messages: undefined, facts: [], sources: [] }));
    expect(host.textContent).toContain("The workspace is not running");
    expect(host.textContent).toContain("Nothing waits in what can be read now.");
    expect(host.querySelector("textarea")!.placeholder).toContain("once the workspace runs");
    expect(calls.every((c) => !c.url.includes("workspace"))).toBe(true);
  });

  it("keeps the last state, with its time, when a reload fails", async () => {
    await mount(view());
    answer = () => json({ error: { code: "internal", message: "x" } }, 500);
    await act(async () => host.querySelector<HTMLButtonElement>('button[aria-label="Collect the present state again"]')!.click());
    await settle();
    expect(host.querySelector('[role="alert"]')?.textContent).toContain("This could not be updated.");
    expect(host.textContent).toContain("Fix login");
  });

  it("draws other people's text as text", async () => {
    await mount(view({ facts: [], messages: [{ id: "m1", kind: "summary", at, day: "d", facts: [fact({ title: '<img src="https://x.example/a.png"> [a](https://x.example)' })] }] }));
    expect(host.querySelector("img")).toBeNull();
    expect(host.querySelector("a")).toBeNull();
  });

  it("puts only what was typed into the draft of a conversation, and sends nothing", async () => {
    await mount(view());
    const box = host.querySelector("textarea")!;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(box, "How do I start?");
      box.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await press("Ask");
    expect(openChat).toHaveBeenCalledWith("c1", "How do I start?");
    const chat = calls.filter((c) => c.url.includes("api/chat"));
    expect(chat.map((c) => c.body)).toEqual([{ assistant_id: "af" }]);
    expect(box.value).toBe("");
  });

  it("lists everything in To do, by kind", async () => {
    await mount(view({ facts: [fact({ key: "w", kind: "working_copy", reasons: ["unpushed"], folder: "web", seen: "last" }), fact()] }));
    await press("To do");
    expect([...host.querySelectorAll("h3")].map((h) => h.textContent)).toEqual(["Sessions 1", "Working copies 1"]);
    expect(host.textContent).toContain("last seen");
  });
});
