// The options of a question as buttons (ADR 0159 decision 2): the whole question is on the screen, a
// press sends exactly that and once, and what became of it takes the place of the buttons.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import type { Fact, MainView, Message, Question } from "./api.ts";

const calls: { url: string; body: unknown }[] = [];
let main: () => MainView;
let answer: () => Response | Promise<Response>;
const json = (v: unknown, status = 200) => new Response(JSON.stringify(v), { status, headers: { "Content-Type": "application/json" } });
vi.stubGlobal(
  "fetch",
  vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input);
    calls.push({ url, body: init?.body ? JSON.parse(String(init.body)) : undefined });
    if (url.includes("api/assistant/main")) return json(main());
    if (url.includes("api/assistant/answer")) return answer();
    return json({});
  }),
);
Element.prototype.scrollIntoView = () => {};

const { AssistantMain } = await import("./AssistantMain.tsx");
const { useAnswered } = await import("./Answer.tsx");
const { ToastProvider } = await import("../../ui/ToastProvider.tsx");
const { useWorkspaceStore } = await import("../../core/store/workspace.ts");
const { useSessionsStore } = await import("../sessions/store.ts");
const { setLocale } = await import("../../lib/i18n/index.ts");

const at = "2026-12-29T00:00:00Z";
const fact = (over: Partial<Fact> = {}): Fact => ({
  key: "session:s1", version: "1", kind: "session", reasons: ["question"], title: "Fix the store", sessions: [{ name: "s1", display: "Fix the store" }],
  since: at, observedAt: at, seen: "now", ...over,
});
const question = (over: Partial<Question> = {}): Question => ({
  key: "session:s1", version: "1",
  ask: { session: "s1", created: "c1", askId: "a1", header: "Store", question: "Which **store**?\n<b>One</b> only.", choices: [{ label: "SQLite", description: "One file" }, { label: "Postgres" }] },
  ...over,
});
const summary = (id: string): Message => ({ id, kind: "summary", at, day: "2026-12-29", facts: [fact()], more: 0 });
const view = (over: Partial<MainView> = {}): MainView => ({
  workspace: "read", collectedAt: at, facts: [fact()], sources: [{ name: "sessions", read: true, observedAt: at }],
  messages: [summary("m1")], readTo: "m1", offers: [], threads: [], questions: [question()], given: [], ...over,
});

let root: Root;
let host: HTMLDivElement;
const settle = async () => {
  for (let i = 0; i < 5; i++) await act(async () => await new Promise((r) => setTimeout(r, 0)));
};
const mount = async (v: MainView) => {
  main = () => v;
  await act(async () => root.render(<ToastProvider><AssistantMain /></ToastProvider>));
  await settle();
};
const buttons = (text: string) => [...host.querySelectorAll("button")].filter((b) => b.textContent?.trim() === text);
const press = async (text: string) => {
  await act(async () => buttons(text)[0].click());
  await settle();
};
const answers = () => calls.filter((c) => c.url.includes("assistant/answer"));

beforeEach(() => {
  setLocale("en");
  localStorage.clear();
  calls.length = 0;
  useAnswered.setState({}, true);
  answer = () => json({ session: "s1", state: "sent" });
  useWorkspaceStore.setState({ state: "running" });
  useSessionsStore.setState({ sessions: [], loaded: false });
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
});
afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  setLocale("ja");
});

describe("the answer buttons", () => {
  it("show the whole question as plain text and send what they showed", async () => {
    await mount(view());
    expect(host.querySelector(".asstmain-prompt")!.textContent).toBe("Which **store**?\n<b>One</b> only.");
    expect(host.querySelector(".asstmain-choices")!.textContent).toContain("One file");
    expect(buttons("Postgres")[0].getAttribute("aria-label")).toBe('Answer "Postgres": Fix the store');
    expect(document.getElementById(buttons("Postgres")[0].getAttribute("aria-describedby")!)!.textContent).toContain("Which **store**?");
    expect(buttons("Open session")).toHaveLength(1);
    expect(buttons("Open session")[0].className).not.toContain("primary");
    answer = () => {
      main = () => view({ questions: [], given: [{ key: "session:s1", version: "1", label: "Postgres", state: "sent" }] });
      return json({ session: "s1", state: "sent" });
    };
    await press("Postgres");
    expect(answers().map((c) => c.body)).toEqual([{ ask: question().ask, choice: 1, label: "Postgres" }]);
    expect(buttons("SQLite")).toHaveLength(0);
    expect(host.textContent).toContain('"Postgres" was sent to the session.');
    expect(buttons("Open session")).toHaveLength(1);
  });

  it("send one request for two presses in a row", async () => {
    let done = (_: Response) => {};
    answer = () => new Promise<Response>((r) => (done = r));
    await mount(view());
    await act(async () => {
      buttons("SQLite")[0].click();
      buttons("Postgres")[0].click();
    });
    expect(answers()).toHaveLength(1);
    expect(buttons("Postgres")[0].getAttribute("aria-disabled")).toBe("true");
    expect(host.querySelector('.asstmain-start [role="status"]')!.textContent).toContain("Sending");
    await act(async () => done(json({ session: "s1", state: "sent" })));
    await settle();
  });

  it("keep an answer the view could not tell of yet", async () => {
    await mount(view());
    answer = () => {
      main = () => ({ error: "x" }) as never;
      return json({ session: "s1", state: "unknown" });
    };
    await press("SQLite");
    expect(host.textContent).toContain('It is not known whether the answer "SQLite" was given.');
    expect(buttons("SQLite")).toHaveLength(0);
  });

  it("say that nothing was sent when the question changed, and show the present one", async () => {
    await mount(view());
    answer = () => {
      const now = question({ version: "2" });
      now.ask = { ...now.ask, askId: "a2", question: "And now?", choices: [{ label: "Yes" }] };
      main = () => view({ facts: [fact({ version: "2" })], questions: [now] });
      return json({ error: { code: "assistant_answer_stale", message: "x" } }, 409);
    };
    await press("SQLite");
    expect(document.body.textContent).toContain("no answer was sent");
    expect(buttons("SQLite")).toHaveLength(0);
    expect(buttons("Yes")).toHaveLength(1);
  });

  it("do not claim either way without a reply, and can be pressed again", async () => {
    await mount(view());
    answer = () => Promise.reject(new TypeError("offline"));
    await press("SQLite");
    expect(document.body.textContent).toContain("it is not known whether the answer arrived");
    expect(buttons("SQLite")[0].getAttribute("aria-disabled")).toBeNull();
  });

  it("are not there for a question of another occurrence, nor from an older Agent", async () => {
    await mount(view({ questions: [question({ version: "0" })] }));
    expect(host.querySelector(".asstmain-choices")).toBeNull();
    await mount(view({ questions: undefined, given: undefined }));
    expect(host.querySelector(".asstmain-choices")).toBeNull();
    expect(buttons("Open session")[0].className).toContain("primary");
  });

  it("stand at the newest message alone, a thread's line too, and in To do", async () => {
    const line: Message = { id: "m2", kind: "thread", at, facts: null, thread: { id: "t1", event: "waits", session: "s0", item: "acme/web#7", reason: "question", waits: "1" } };
    const t = { id: "t1", key: "pr", version: "1", item: "acme/web#7", state: "running", session: "s1", created: "c1" }; // moved since the line
    await mount(view({ messages: [summary("m1"), line], threads: [t] }));
    expect(buttons("SQLite")).toHaveLength(1);
    expect(host.querySelector('[data-msg="m2"]')!.contains(buttons("SQLite")[0])).toBe(true);
    await act(async () => host.querySelectorAll<HTMLElement>('[role="tab"]')[1].click());
    expect(buttons("SQLite")).toHaveLength(1);
    await press("SQLite");
    expect(answers()).toHaveLength(1);
  });

  it("do not stand at a thread whose session went, or that has no line for this wait", async () => {
    const line: Message = { id: "m2", kind: "thread", at, facts: null, thread: { id: "t1", event: "waits", session: "s1", item: "acme/web#7", reason: "question", waits: "1" } };
    const t = { id: "t1", key: "pr", version: "1", item: "acme/web#7", state: "running", session: "s1", created: "c1" };
    const other: Message = { ...line, thread: { ...line.thread!, waits: "0" } };
    for (const [m, threads] of [[line, [{ ...t, gone: true }]], [line, [{ ...t, created: "c0" }]], [other, [t]], [line, []]] as const) {
      await mount(view({ messages: [m], threads: [...threads] }));
      expect(host.querySelector('[data-msg="m2"]')).not.toBeNull();
      expect(buttons("SQLite")).toHaveLength(0);
    }
  });
});
